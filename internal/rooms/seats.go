package rooms

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// seatInfo is the plain form of a seat on the wire: the derived fields (state,
// doing, busy, wake kind) are filled only in a room's members (see get.go).
func seatInfo(x seatRow) cockpitapi.SeatInfo {
	return cockpitapi.SeatInfo{Handle: x.Handle, Alias: x.Alias, Repo: x.Repo, MachineID: x.MachineID, Runtime: x.Runtime, Lane: x.Lane}
}

// sessionKey is a seat's session key: the T3 thread id for a t3 seat, the session
// id for a poll seat, each under its own prefix so that the two cannot collide.
func sessionKey(wake, address, session string) string {
	if wake == cockpitapi.WakeKindT3 {
		return "t3:" + address
	}
	return "poll:" + session
}

// principal returns the request's principal (the router has verified it).
func principal(r *http.Request) auth.Principal {
	p, _ := httpapi.PrincipalFrom(r.Context())
	return p
}

// seatFor resolves the seat a seat route acts on and checks that the caller may
// act on it. The seat is the one named by Seat (404 when there is none) or, when
// none is named, the one the machine holds for SessionID. A machine token acts only
// on seats of its machine: 403 for another's (the machine is the token's own, or,
// for the shared machine token, the one the body names). The admin tier acts on any.
func seatFor(ctx context.Context, q queryer, p auth.Principal, t cockpitapi.RoomTarget) (seatRow, error) {
	claimed := ""
	if t.Identity != nil {
		claimed = t.Identity.MachineID
	}
	machine, ref := bindCaller(p, claimed)
	if ref != nil {
		return seatRow{}, ref
	}
	var (
		seat seatRow
		ok   bool
		err  error
	)
	switch {
	case t.Seat != "":
		if len(t.Seat) > 64 {
			return seatRow{}, notFound("seat", "take a seat first")
		}
		seat, ok, err = loadSeat(ctx, q, t.Seat)
	case machine != "" && t.SessionID != "":
		seat, err = scanSeat(q.QueryRowContext(ctx, `SELECT `+seatCols+` FROM rooms_seats
			WHERE machine_id = ? AND (session_id = ? OR session_key IN (?, ?)) ORDER BY created_at LIMIT 1`,
			machine, t.SessionID, "poll:"+t.SessionID, "t3:"+t.SessionID))
		ok = err == nil
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
	default:
		return seatRow{}, bad("name the seat, or the session and its machine")
	}
	if err != nil {
		return seatRow{}, err
	}
	if !ok {
		return seatRow{}, notFound("seat", "take a seat first (room_manage register)")
	}
	if p.Kind != auth.KindAdmin && seat.MachineID != machine {
		return seatRow{}, forbidden("forbidden", "a machine token acts only on the seats of its own machine")
	}
	return seat, nil
}

// touchSeat records the seat's contact; checked also records that it looked at
// its rooms (a read or a wait), which "not checking" is read from.
func touchSeat(ctx context.Context, tx *sql.Tx, now time.Time, handle string, checked bool) error {
	if checked {
		_, err := tx.ExecContext(ctx, `UPDATE rooms_seats SET last_seen = ?, last_checked_at = ? WHERE handle = ?`, stamp(now), stamp(now), handle)
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE rooms_seats SET last_seen = ? WHERE handle = ?`, stamp(now), handle)
	return err
}

// ---- take ---------------------------------------------------------------

// handleTake is POST /v1/rooms/seats/take.
func (s *service) handleTake(w http.ResponseWriter, r *http.Request) {
	var in cockpitapi.TakeSeatRequest
	if !readJSON(w, r, &in) {
		return
	}
	machine, ref := bindCaller(principal(r), in.MachineID)
	if ref == nil && machine == "" {
		ref = bad("machine_id is required")
	}
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	key, wake, ref := checkTake(in)
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	var out takeOut
	now := s.now()
	if !s.write(w, r, "take", func(ctx context.Context, tx *sql.Tx, fx *effects) error {
		var err error
		out, err = take(ctx, tx, now, fx, in, machine, wake, key)
		if err == nil && out.changed {
			fx.seatOnly = true
			err = memberRooms(ctx, tx, out.seat.Handle, fx)
		}
		return err
	}) {
		return
	}
	created := out.created
	writeJSON(w, http.StatusOK, cockpitapi.TakeSeatResponse{Seat: seatInfo(out.seat), Created: &created, Renamed: out.renamed})
}

// memberRooms records every room the seat is in as changed.
func memberRooms(ctx context.Context, tx *sql.Tx, handle string, fx *effects) error {
	rows, err := tx.QueryContext(ctx, `SELECT room_id FROM rooms_members WHERE handle = ? AND left_at IS NULL`, handle)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		fx.room(id)
	}
	return rows.Err()
}

// checkTake validates a take request and returns the session key and the wake
// kind (the kind the caller named, or t3 when it gave a thread id and poll when
// it did not).
func checkTake(in cockpitapi.TakeSeatRequest) (key, wake string, ref *refusal) {
	wake = in.WakeKind
	if wake == "" {
		wake = cockpitapi.WakeKindPoll
		if in.WakeAddress != "" {
			wake = cockpitapi.WakeKindT3
		}
	}
	switch wake {
	case cockpitapi.WakeKindT3:
		if in.WakeAddress == "" {
			return "", "", bad("wake_address (the T3 thread id) is required for wake_kind %q", wake)
		}
	case cockpitapi.WakeKindPoll:
		if in.SessionID == "" {
			return "", "", bad("session_id is required for wake_kind %q", wake)
		}
	default:
		return "", "", bad("wake_kind must be %q or %q", cockpitapi.WakeKindT3, cockpitapi.WakeKindPoll)
	}
	for _, f := range []struct {
		name, v string
		max     int
	}{
		{"session_id", in.SessionID, maxSessionBytes}, {"wake_address", in.WakeAddress, maxSessionBytes},
		{"repo", in.Repo, maxRepoBytes}, {"runtime", in.Runtime, maxRuntimeBytes}, {"lane", in.Lane, maxLaneBytes},
	} {
		if ref := checkLine(f.name, f.v, f.max, false); ref != nil {
			return "", "", ref
		}
	}
	for _, f := range []struct{ name, v string }{{"handle", in.Handle}, {"alias", in.Alias}} {
		if f.v != "" && (!validHandle(f.v) || cockpitapi.ReservedHandle(f.v)) {
			return "", "", bad("%s must be 2 to 40 of a-z 0-9 - (starting with a letter or digit) and not a reserved word", f.name)
		}
	}
	return sessionKey(wake, in.WakeAddress, in.SessionID), wake, nil
}

// takeOut is what take did.
type takeOut struct {
	seat    seatRow
	created bool   // a seat the session did not hold
	renamed string // the default handle that another session holds
	changed bool   // something a reader can see changed
}

// take gives a session its seat. The same key (machine, session) returns the same
// seat, with its attributes refreshed. A new key gets a new seat: the handle the
// caller names when it is free, or when its holder is on the same machine and has
// been silent for silentSeat with no turn waiting (the new session takes the handle
// over, with its memberships); a handle whose holder is live is 409. With no handle
// named, the default of the repo (and lane), or that with "-2", "-3", ... when
// another session holds it; renamed is then the default.
func take(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in cockpitapi.TakeSeatRequest, machine, wake, key string) (takeOut, error) {
	address, session := in.WakeAddress, in.SessionID
	if wake == cockpitapi.WakeKindPoll {
		address = ""
	}
	existing, err := scanSeat(tx.QueryRowContext(ctx, `SELECT `+seatCols+` FROM rooms_seats WHERE machine_id = ? AND session_key = ?`, machine, key))
	switch {
	case err == nil:
		return refreshSeat(ctx, tx, now, fx, existing, in, session)
	case !errors.Is(err, sql.ErrNoRows):
		return takeOut{}, err
	}

	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms_seats`).Scan(&n); err != nil {
		return takeOut{}, err
	}
	seat := seatRow{MachineID: machine, SessionKey: key, WakeKind: wake, WakeAddress: address, SessionID: session,
		Repo: in.Repo, Runtime: in.Runtime, Lane: in.Lane, Alias: in.Alias, LastSeen: stamp(now), CreatedAt: stamp(now)}
	out := takeOut{created: true, changed: true}
	full := conflict("the server holds its limit of seats", "ask the operator to delete seats nobody uses")

	if in.Handle != "" {
		holder, ok, err := loadSeat(ctx, tx, in.Handle)
		if err != nil {
			return takeOut{}, err
		}
		if !ok {
			if err := nameFree(ctx, tx, now, in.Handle, "", ""); err != nil {
				return takeOut{}, err
			}
			if err := takeAlias(ctx, tx, now, in.Alias, "", ""); err != nil {
				return takeOut{}, err
			}
			if n >= maxSeats {
				return takeOut{}, full
			}
			seat.Handle = in.Handle
			out.seat = seat
			return out, insertSeat(ctx, tx, seat)
		}
		if err := mayReplace(ctx, tx, now, fx, holder, machine); err != nil {
			return takeOut{}, err
		}
		if err := takeAlias(ctx, tx, now, in.Alias, holder.Alias, holder.Handle); err != nil {
			return takeOut{}, err
		}
		seat.Handle, seat.CreatedAt = holder.Handle, holder.CreatedAt
		out.seat = seat
		if _, err = tx.ExecContext(ctx, `UPDATE rooms_seats SET session_key = ?, wake_kind = ?, wake_address = ?, session_id = ?, repo = ?,
			runtime = ?, lane = ?, alias = ?, busy_until = NULL, last_seen = ?, last_checked_at = NULL WHERE handle = ?`,
			key, wake, address, session, in.Repo, in.Runtime, in.Lane, nullable(in.Alias), stamp(now), holder.Handle); err != nil {
			return out, err
		}
		if in.Alias != holder.Alias {
			err = aliasChanged(ctx, tx, now, fx, holder.Handle, in.Alias)
		}
		return out, err
	}

	if n >= maxSeats {
		return takeOut{}, full
	}
	if err := takeAlias(ctx, tx, now, in.Alias, "", ""); err != nil {
		return takeOut{}, err
	}
	base := defaultHandle(in.Repo, in.Lane)
	for i := 1; i <= 99; i++ {
		h := base
		if i > 1 {
			h = strings.TrimRight(clip(base, 40-len("-99")), "-") + "-" + strconv.Itoa(i)
		}
		if err := nameFree(ctx, tx, now, h, "", ""); err != nil {
			var ref *refusal
			if errors.As(err, &ref) {
				continue // held: the next candidate
			}
			return takeOut{}, err
		}
		seat.Handle = h
		out.seat = seat
		if i > 1 {
			out.renamed = base
		}
		return out, insertSeat(ctx, tx, seat)
	}
	return takeOut{}, conflict("no free handle for this repository", "name a handle")
}

// mayReplace is nil when a new session may take the handle of holder: the holder
// is on the same machine, has not been heard from for silentSeat and has no turn
// queued or running. Otherwise it is the 409 that says why.
func mayReplace(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, holder seatRow, machine string) error {
	hint := "choose another handle, or take the seat with no handle named"
	if holder.MachineID != machine {
		return conflict("that handle belongs to a seat of another machine", hint)
	}
	if t := parseStamp(holder.LastSeen); t.IsZero() || now.Sub(t) < silentSeat {
		return conflict("that handle belongs to a live seat", hint)
	}
	if err := expireTurns(ctx, tx, now, fx, scope{handle: holder.Handle}); err != nil {
		return err
	}
	var busy int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms_turns WHERE handle = ? AND status IN ('queued', 'running')`, holder.Handle).Scan(&busy); err != nil {
		return err
	}
	if busy > 0 {
		return conflict("that handle belongs to a seat with a turn waiting", hint)
	}
	return nil
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func insertSeat(ctx context.Context, tx *sql.Tx, x seatRow) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO rooms_seats (handle, machine_id, session_key, wake_kind, wake_address, session_id,
		repo, runtime, lane, alias, last_seen, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		x.Handle, x.MachineID, x.SessionKey, x.WakeKind, x.WakeAddress, x.SessionID, x.Repo, x.Runtime, x.Lane,
		nullable(x.Alias), x.LastSeen, x.CreatedAt)
	return err
}

// nameFree is 409 when a handle or an alias (either may be "") is already the
// handle or the alias of a seat other than `except`, or the handle of an invite that
// has not ended at now (contract 1.7; liveInvite, whether or not its expiry is stored):
// a handle and an alias share one namespace, so that an alias cannot pass for
// another seat. A handle the server makes up skips such names too.
func nameFree(ctx context.Context, tx *sql.Tx, now time.Time, handle, alias, except string) error {
	for _, name := range []string{handle, alias} {
		if name == "" {
			continue
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM rooms_seats WHERE (alias = ?1 OR handle = ?1) AND handle <> ?2)
			+ (SELECT COUNT(*) FROM rooms_invites WHERE handle = ?1 AND `+liveInvite+`)`, append([]any{name, except}, liveArgs(now)...)...).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return conflict("that handle or alias is taken", "choose another")
		}
	}
	return nil
}

// takeAlias is nil when a take may set alias on the seat whose alias is now
// current and whose handle is self ("" for a new seat): an empty alias, or the
// seat's current one, is not judged; any other follows checkAlias (contract 1.8:
// every take, a new one too).
func takeAlias(ctx context.Context, tx *sql.Tx, now time.Time, alias, current, self string) error {
	if alias == "" || alias == current {
		return nil
	}
	return checkAlias(ctx, tx, now, alias, self)
}

// refreshSeat is a take by the session that already holds a seat: the attributes
// the request carries are updated (an alias follows takeAlias, and a change of it
// writes its line in the seat's open rooms), the handle it names, if any, is
// ignored (a session has one seat, and a seat is not renamed), an empty alias keeps
// the current one, and the contact is recorded.
func refreshSeat(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, x seatRow, in cockpitapi.TakeSeatRequest, session string) (takeOut, error) {
	next := x
	if in.Repo != "" {
		next.Repo = in.Repo
	}
	if in.Runtime != "" {
		next.Runtime = in.Runtime
	}
	if in.Lane != "" {
		next.Lane = in.Lane
	}
	if session != "" {
		next.SessionID = session
	}
	if in.Alias != "" {
		if err := takeAlias(ctx, tx, now, in.Alias, x.Alias, x.Handle); err != nil {
			return takeOut{}, err
		}
		next.Alias = in.Alias
	}
	changed := next.Repo != x.Repo || next.Runtime != x.Runtime || next.Lane != x.Lane || next.Alias != x.Alias
	next.LastSeen = stamp(now)
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_seats SET repo = ?, runtime = ?, lane = ?, session_id = ?, alias = ?, last_seen = ? WHERE handle = ?`,
		next.Repo, next.Runtime, next.Lane, next.SessionID, nullable(next.Alias), next.LastSeen, x.Handle); err != nil {
		return takeOut{}, err
	}
	var err error
	if next.Alias != x.Alias {
		err = aliasChanged(ctx, tx, now, fx, x.Handle, next.Alias)
	}
	return takeOut{seat: next, changed: changed}, err
}

// defaultHandle is the handle the server proposes for a repository (and lane):
// the repository's last path segment (and the lane) in handle form, at least two
// characters, and not a reserved word.
func defaultHandle(repo, lane string) string {
	last := repo
	for i := len(repo) - 1; i >= 0; i-- {
		if repo[i] == '/' || repo[i] == '\\' {
			last = repo[i+1:]
			break
		}
	}
	h := slug(last)
	if l := slug(lane); l != "" {
		h = h + "-" + l
	}
	h = strings.TrimRight(clip(h, 36), "-") // room for "-99"
	if len(h) < 2 || cockpitapi.ReservedHandle(h) {
		h = "seat" + h
	}
	return h
}

// waitingRooms are the rooms in which the seat has a turn queued at now, the lapse
// of a turn included (a turn that lapsed is not waiting).
func waitingRooms(ctx context.Context, q queryer, now time.Time, handle string) ([]string, error) {
	turns, err := loadTurns(ctx, q, qLiveBySeat, handle)
	if err != nil {
		return nil, err
	}
	var rooms []string
	for _, t := range turns {
		if effective(t, now).Status == cockpitapi.TurnQueued {
			rooms = append(rooms, t.Room)
		}
	}
	return rooms, nil
}

// watcherFor is the watcher hint of a seat's replies: for a poll seat, the rooms
// that have a turn waiting for it (poll_state "woken"); nothing for a t3 seat (its
// daemon delivers) or when nothing waits.
func watcherFor(ctx context.Context, q queryer, now time.Time, seat seatRow) (*cockpitapi.WatcherInfo, error) {
	if seat.WakeKind != cockpitapi.WakeKindPoll {
		return nil, nil
	}
	waiting, err := waitingRooms(ctx, q, now, seat.Handle)
	if err != nil || len(waiting) == 0 {
		return nil, err
	}
	return &cockpitapi.WatcherInfo{PollState: "woken", Waiting: waiting}, nil
}
