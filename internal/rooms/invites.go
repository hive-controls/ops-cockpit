package rooms

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Invites, the room lead and daemon starts (contract 1.7, capability
// rooms.invites; ADR-0010 in ops-kit). The rules are the contract's
// (cockpitapi rooms_invites.go); this file is how the lane keeps them.
//
// The code. An invite's code is its id, a dot and the first 16 bytes of
// HMAC-SHA256(key, id) in base32: the key is the lane's own, derived from the
// session key for this one purpose (feature.Keys), so the code is the same
// each time it is shown and is never stored. Accept splits the code, loads the
// invite by its id and compares the whole code in constant time; an unknown
// id and a wrong code are the same 404. A database restored without its
// session key gets a new key: every open invite's code stops working (the
// owner makes the invite again). The id is random, so a code from another
// database never names an invite of this one.
//
// Lazy rules, as for requests and turns: an open invite expires 24 hours after
// it opened, a pending one with its request (24 hours), and a start handed
// out 20 minutes ago with no result reads as failed. A read reports it
// (effectiveInvite); the next write that touches invites stores it
// (settleInvites).

const (
	inviteLifetime = 24 * time.Hour
	startTimeout   = 20 * time.Minute
	reasonNoStart  = "the daemon reported no result within 20 minutes"
	codePurpose    = "rooms invite code"
	maxCodeBytes   = 64
)

var (
	inviteIDRE = regexp.MustCompile(`^iv-[a-z2-7]{16}$`)
	safeIDRE   = regexp.MustCompile(`^[A-Za-z0-9._:@+~-]{1,128}$`)
	codeText   = base32.StdEncoding.WithPadding(base32.NoPadding)
)

// safeName is the kit's safe-id rule (formats.SafeID) for the name fields of an
// invite: a machine, a repo, a provider, a model.
func safeName(s string) bool { return safeIDRE.MatchString(s) && s != "." && s != ".." }

// newInviteID is a fresh random invite id (80 bits).
func newInviteID() string {
	b := make([]byte, 10)
	_, _ = rand.Read(b) // crypto/rand.Read never fails (Go 1.24+)
	return "iv-" + strings.ToLower(codeText.EncodeToString(b))
}

// code is the code of the invite id.
func (s *service) code(id string) string {
	mac := hmac.New(sha256.New, s.codeKey)
	mac.Write([]byte(id))
	return id + "." + strings.ToLower(codeText.EncodeToString(mac.Sum(nil)[:16]))
}

// inviteOfCode is the invite id a code names, when the code is that id's code.
func (s *service) inviteOfCode(code string) (string, bool) {
	id, _, ok := strings.Cut(code, ".")
	if !ok || len(code) > maxCodeBytes || !inviteIDRE.MatchString(id) {
		return "", false
	}
	return id, subtle.ConstantTimeCompare([]byte(code), []byte(s.code(id))) == 1
}

// noInvite is the one answer to a code that opens nothing: unknown, wrong,
// used, expired or revoked are alike, so a guess learns nothing. It never
// repeats the code.
func noInvite() *refusal {
	return notFound("open invite with that code", "ask whoever invited this session for the line again: a code works once, on its own machine, for 24 hours")
}

// ---- rows -------------------------------------------------------------------

type inviteRow struct {
	ID                                string
	N                                 int64
	Room                              string
	RequestN                          int64
	AskedBy, Handle, Brief, Machine   string
	Repo, Provider, Model             string
	AutoStart                         bool
	Status, OpenedAt, SessionKey      string
	Start, HandedAt, Reason, ThreadID string
	Reported                          bool // the daemon reported the start's result
	CreatedAt                         string
}

const inviteCols = `id, n, room_id, request_n, asked_by, handle, brief, machine_id, repo, provider, model, auto_start, status,
	COALESCE(opened_at, ''), session_key, start, COALESCE(handed_at, ''), reason, thread_id, start_reported, created_at`

func scanInvite(r scanner) (inviteRow, error) {
	var x inviteRow
	err := r.Scan(&x.ID, &x.N, &x.Room, &x.RequestN, &x.AskedBy, &x.Handle, &x.Brief, &x.Machine, &x.Repo, &x.Provider, &x.Model,
		&x.AutoStart, &x.Status, &x.OpenedAt, &x.SessionKey, &x.Start, &x.HandedAt, &x.Reason, &x.ThreadID, &x.Reported, &x.CreatedAt)
	return x, err
}

func loadInvites(ctx context.Context, q queryer, where string, args ...any) ([]inviteRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+inviteCols+` FROM rooms_invites WHERE `+where+` ORDER BY n`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []inviteRow
	for rows.Next() {
		x, err := scanInvite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// loadInvite reads one invite; an unknown id is a 404 refusal.
func loadInvite(ctx context.Context, q queryer, id string) (inviteRow, error) {
	x, err := scanInvite(q.QueryRowContext(ctx, `SELECT `+inviteCols+` FROM rooms_invites WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return x, notFound("invite", "the room's detail lists its invites")
	}
	return x, err
}

func (x inviteRow) spec() cockpitapi.InviteSpec {
	return cockpitapi.InviteSpec{AutoStart: x.AutoStart, Brief: x.Brief, MachineID: x.Machine, Model: x.Model, Provider: x.Provider,
		Repo: x.Repo, Seat: x.Handle}
}

// effectiveInvite is the invite as a reader sees it at now (the lazy rules).
func effectiveInvite(x inviteRow, now time.Time) inviteRow {
	switch {
	case x.Status == cockpitapi.InvitePending && now.Sub(parseStamp(x.CreatedAt)) > requestLifetime,
		x.Status == cockpitapi.InviteOpen && now.Sub(parseStamp(x.OpenedAt)) > inviteLifetime:
		x.Status = cockpitapi.InviteExpired
	}
	if x.Start == cockpitapi.StartStarting && now.Sub(parseStamp(x.HandedAt)) > startTimeout {
		x.Start, x.Reason = cockpitapi.StartFailed, reasonNoStart
	}
	return x
}

// settleInvites stores the lazy rules: expired requests, and the invites that
// expired or whose start had no result in time. Each statement finds its rows by
// a partial index (migration 0002). Only the routes of invites call it; the hot
// paths (a take, a claim) read an invite's liveness with liveInvite instead.
func settleInvites(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if err := expireRequests(ctx, tx, now); err != nil {
		return err
	}
	for i, args := range [][]any{{stamp(now.Add(-requestLifetime))}, {stamp(now.Add(-inviteLifetime))}, {reasonNoStart, stamp(now.Add(-startTimeout))}} {
		if _, err := tx.ExecContext(ctx, settleInviteSQL[i], args...); err != nil {
			return err
		}
	}
	return nil
}

// settleInviteSQL are settleInvites' statements, each bounded by its index.
var settleInviteSQL = [3]string{
	`UPDATE rooms_invites SET status = 'expired' WHERE status = 'pending' AND created_at < ?`,
	`UPDATE rooms_invites SET status = 'expired' WHERE status = 'open' AND opened_at < ?`,
	`UPDATE rooms_invites SET start = 'failed', reason = ? WHERE start = 'starting' AND handed_at < ?`,
}

// liveInvite is the SQL condition (with its two cutoffs, liveArgs) of an invite
// that has not ended at now, whether or not a write has stored its expiry.
const liveInvite = `((status = 'pending' AND created_at >= ?) OR (status = 'open' AND opened_at >= ?))`

func liveArgs(now time.Time) []any {
	return []any{stamp(now.Add(-requestLifetime)), stamp(now.Add(-inviteLifetime))}
}

// marks is n bound-variable marks for an IN list: "?, ?, ?".
func marks(n int) string { return "?" + strings.Repeat(", ?", n-1) }

// view is the wire form of an invite, without its code: the code is added only
// where the contract shows it, by the handler that holds the key.
func view(x inviteRow, now time.Time) cockpitapi.RoomInvite {
	x = effectiveInvite(x, now)
	v := cockpitapi.RoomInvite{ID: x.ID, Room: x.Room, Status: x.Status, AskedBy: x.AskedBy, Start: x.Start, Reason: x.Reason,
		ThreadID: x.ThreadID, InviteSpec: x.spec()}
	if x.Status == cockpitapi.InviteOpen {
		v.ExpiresAt = stamp(parseStamp(x.OpenedAt).Add(inviteLifetime))
	}
	return v
}

// withCodes adds the code of each open invite: only for the answers the
// contract allows (the asking seat, the owner). forSeat leaves it out of a
// daemon start until the start has failed, so that the seat that asked does not
// start a second session beside the daemon's.
func (s *service) withCodes(invites []cockpitapi.RoomInvite, forSeat bool) {
	for i, in := range invites {
		if in.Status == cockpitapi.InviteOpen && (!forSeat || !in.AutoStart || in.Start == cockpitapi.StartFailed) {
			invites[i].Code = s.code(in.ID)
		}
	}
}

// ---- making invites ---------------------------------------------------------------

// checkSpecs is the part of the invite rule that needs no database (400, 413).
// machineRequired is true for the owner's invite action.
func checkSpecs(specs []cockpitapi.InviteSpec, machineRequired bool) *refusal {
	seen := map[string]bool{}
	for _, sp := range specs {
		switch {
		case !validHandle(sp.Seat):
			return bad("an invite's seat must be 2 to 40 of a-z 0-9 - (starting with a letter or digit)")
		case cockpitapi.ReservedHandle(sp.Seat):
			return bad("@%s is a reserved word, not a seat", sp.Seat)
		case seen[sp.Seat]:
			return bad("two invites name @%s", sp.Seat)
		}
		seen[sp.Seat] = true
		if ref := checkNote("brief", sp.Brief, cockpitapi.RoomMaxNoteBytes, false); ref != nil {
			return ref
		}
		for _, f := range []struct{ name, v string }{{"machine_id", sp.MachineID}, {"repo", sp.Repo}, {"provider", sp.Provider}, {"model", sp.Model}} {
			if f.v != "" && !safeName(f.v) {
				return bad("an invite's %s must be 1 to 128 of A-Z a-z 0-9 . _ : @ + ~ - (a name, not a path)", f.name)
			}
		}
		switch {
		case machineRequired && sp.MachineID == "":
			return bad("machine_id is required: the machine the invited session runs on")
		case !sp.AutoStart && (sp.Provider != "" || sp.Model != ""):
			return bad("provider and model go only with auto_start")
		case (sp.Provider == "") != (sp.Model == ""):
			return bad("send provider and model together, or neither (the daemon's default)")
		case sp.AutoStart && sp.Repo == "":
			return bad("auto_start needs repo: the daemon starts the session in a repo its machine lists")
		}
	}
	return nil
}

// startsAllowed is what the machine's latest claim said about daemon starts.
func startsAllowed(ctx context.Context, q queryer, machine string) (allowed bool, repos []string, err error) {
	var raw string
	err = q.QueryRowContext(ctx, `SELECT start_sessions, start_repos FROM rooms_relays WHERE machine_id = ?`, machine).Scan(&allowed, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(raw), &repos)
	}
	return allowed, repos, err
}

// addInvites checks what needs the database and stores the invites, pending:
// a handle a seat or a live invite holds is 409, and so is a daemon start the
// machine does not allow. room is "" for the invites of a create request.
func addInvites(ctx context.Context, tx *sql.Tx, now time.Time, specs []cockpitapi.InviteSpec, room string, requestN int64, askedBy string) ([]inviteRow, error) {
	if err := settleInvites(ctx, tx, now); err != nil {
		return nil, err
	}
	var out []inviteRow
	for _, sp := range specs {
		var held int
		if err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM rooms_seats WHERE handle = ?1 OR alias = ?1)
			+ (SELECT COUNT(*) FROM rooms_invites WHERE handle = ?1 AND status IN ('pending', 'open'))`, sp.Seat).Scan(&held); err != nil {
			return nil, err
		}
		if held > 0 {
			return nil, conflict("@"+sp.Seat+" is taken by a seat or by another invite", "choose another handle")
		}
		if sp.AutoStart {
			allowed, repos, err := startsAllowed(ctx, tx, sp.MachineID)
			switch {
			case err != nil:
				return nil, err
			case !allowed:
				return nil, conflict("machine "+sp.MachineID+" does not allow daemon starts",
					"turn on daemon starts in that machine's opskit profile, or leave auto_start off and start the session by hand")
			case !slices.Contains(repos, sp.Repo):
				return nil, conflict("machine "+sp.MachineID+" does not list repo "+sp.Repo+" for daemon starts",
					"name a repo that machine's daemon lists, or leave auto_start off")
			}
		}
		x := inviteRow{ID: newInviteID(), Room: room, RequestN: requestN, AskedBy: askedBy, Handle: sp.Seat, Brief: sp.Brief,
			Machine: sp.MachineID, Repo: sp.Repo, Provider: sp.Provider, Model: sp.Model, AutoStart: sp.AutoStart,
			Status: cockpitapi.InvitePending, CreatedAt: stamp(now)}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(n), 0) + 1 FROM rooms_invites`).Scan(&x.N); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO rooms_invites (id, n, room_id, request_n, asked_by, handle, brief, machine_id, repo,
			provider, model, auto_start, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, x.ID, x.N, x.Room, x.RequestN, x.AskedBy,
			x.Handle, x.Brief, x.Machine, x.Repo, x.Provider, x.Model, x.AutoStart, x.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, nil
}

// openInvites opens the pending invites that where selects (one request's, or
// those just made) in room: a daemon start waits for its machine's claim, and
// when one of them is a daemon start the relay is woken.
func openInvites(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, room, where string, args ...any) error {
	var starts int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms_invites WHERE status = 'pending' AND auto_start = 1 AND `+where, args...).Scan(&starts); err != nil {
		return err
	}
	fx.relay = fx.relay || starts > 0
	res, err := tx.ExecContext(ctx, `UPDATE rooms_invites SET status = 'open', room_id = ?, opened_at = ?,
		start = CASE auto_start WHEN 1 THEN 'waiting' ELSE '' END WHERE status = 'pending' AND `+where, append([]any{room, stamp(now)}, args...)...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		fx.room(room)
	}
	return nil
}

// requestInvites are the invites of the requests where selects (a condition on
// rooms_requests), by request number, as the request proposed them.
func requestInvites(ctx context.Context, q queryer, where string, args ...any) (map[int64][]cockpitapi.InviteSpec, error) {
	out := map[int64][]cockpitapi.InviteSpec{}
	rows, err := loadInvites(ctx, q, `request_n IN (SELECT n FROM rooms_requests WHERE `+where+`)`, args...)
	if err != nil {
		return nil, err
	}
	for _, x := range rows {
		out[x.RequestN] = append(out[x.RequestN], x.spec())
	}
	return out, nil
}

// byPerson reports whether the caller of the request is a person signed in to
// the Cockpit (a human session; a cookie write without the server's Origin was
// already refused). A daemon start counts only from one.
func byPerson(ctx context.Context) bool {
	p, _ := httpapi.PrincipalFrom(ctx)
	return p.Kind == auth.KindHuman
}

func personOnly() *refusal {
	return forbidden("a daemon start is approved only by a person signed in to the Cockpit",
		"approve it in the browser; a bearer token on the owner's machine can be read by its agents")
}

// ---- owner actions ------------------------------------------------------------------

func checkInvite(in *cockpitapi.RoomOwnerRequest) *refusal {
	switch {
	case in.Room == "":
		return bad("room is required")
	case len(in.Invites) < 1 || len(in.Invites) > cockpitapi.RoomMaxProposedMembers:
		return bad("send 1 to %d invites", cockpitapi.RoomMaxProposedMembers)
	}
	return checkSpecs(in.Invites, true)
}

func needInvite(in *cockpitapi.RoomOwnerRequest) *refusal {
	if in.Invite == "" || len(in.Invite) > maxCodeBytes {
		return bad("invite is required: an invite's id")
	}
	return nil
}

// applyInvite is the action invite: the invites open at once, with no request.
// One with auto_start counts only from a person signed in.
func applyInvite(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	room, err := roomFor(ctx, tx, now, fx, in.Room, true)
	if err != nil {
		return err
	}
	for _, sp := range in.Invites {
		if sp.AutoStart && !byPerson(ctx) {
			return personOnly()
		}
	}
	made, err := addInvites(ctx, tx, now, in.Invites, room.ID, 0, "")
	if err != nil {
		return err
	}
	ids := make([]any, len(made))
	for i, x := range made {
		ids[i] = x.ID
	}
	if err := openInvites(ctx, tx, now, fx, room.ID, `id IN (`+marks(len(ids))+`)`, ids...); err != nil {
		return err
	}
	resp.Room = room.ID
	for _, x := range made {
		x, err := loadInvite(ctx, tx, x.ID)
		if err != nil {
			return err
		}
		resp.Invites = append(resp.Invites, view(x, now))
	}
	return nil
}

// applyShowInvite is the action show_invite: the invite, with its code while
// it is open.
func applyShowInvite(ctx context.Context, tx *sql.Tx, now time.Time, _ *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	if err := settleInvites(ctx, tx, now); err != nil {
		return err
	}
	x, err := loadInvite(ctx, tx, in.Invite)
	if err != nil {
		return err
	}
	resp.Room, resp.Invites = x.Room, []cockpitapi.RoomInvite{view(x, now)}
	return nil
}

// applyRevokeInvite is the action revoke_invite: a pending or open invite is
// revoked (its code stops working and its handle is free); a revoked one is in
// effect; an accepted or expired one is 409.
func applyRevokeInvite(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	if err := settleInvites(ctx, tx, now); err != nil {
		return err
	}
	x, err := loadInvite(ctx, tx, in.Invite)
	if err != nil {
		return err
	}
	resp.Room = x.Room
	switch x.Status {
	case cockpitapi.InviteRevoked:
		return nil
	case cockpitapi.InvitePending, cockpitapi.InviteOpen:
	default:
		return conflict("the invite was "+x.Status+" already", "")
	}
	if x.Room != "" {
		fx.room(x.Room)
	} else {
		fx.seatOnly = true
	}
	_, err = tx.ExecContext(ctx, `UPDATE rooms_invites SET status = 'revoked' WHERE id = ?`, x.ID)
	return err
}

// revokeRoomInvites revokes the pending and open invites of a closed room.
func revokeRoomInvites(ctx context.Context, tx *sql.Tx, room string) error {
	_, err := tx.ExecContext(ctx, `UPDATE rooms_invites SET status = 'revoked' WHERE room_id = ? AND status IN ('pending', 'open')`, room)
	return err
}

// revokeRequestInvites revokes the pending invites of the requests where selects
// (a denied request, or a deleted seat's pending ones).
func revokeRequestInvites(ctx context.Context, tx *sql.Tx, where string, args ...any) error {
	_, err := tx.ExecContext(ctx, `UPDATE rooms_invites SET status = 'revoked' WHERE status = 'pending'
		AND request_n IN (SELECT n FROM rooms_requests WHERE `+where+`)`, args...)
	return err
}

// applySetLead is the action set_lead: a member becomes the room's lead, or no
// seat clears it (the owner leads). A seat that does not exist is 404, one
// that is not a member 409.
func applySetLead(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	room, err := roomFor(ctx, tx, now, fx, in.Room, true)
	if err != nil {
		return err
	}
	resp.Room = room.ID
	if in.Seat != "" {
		if _, err := seatOf(ctx, tx, in.Seat); err != nil {
			return err
		}
		if mem, ok, err := loadMember(ctx, tx, room.ID, in.Seat); err != nil {
			return err
		} else if !ok || !mem.active() {
			return conflict("@"+in.Seat+" is not a member of the room", "add it first")
		}
	}
	return setLead(ctx, tx, now, fx, room, in.Seat)
}

// setLead makes lead the room's lead ("" for none). The open asks to a seat that
// stops being the lead become asks to the owner (settleAsks).
func setLead(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, room roomRow, lead string) error {
	if room.Lead == lead {
		return nil
	}
	fx.room(room.ID)
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_rooms SET lead = ? WHERE id = ?`, lead, room.ID); err != nil {
		return err
	}
	return settleAsks(ctx, tx, now, room.ID)
}

// dropLead ends seat's lead of the room when it leads it (it left or was
// removed).
func dropLead(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, roomID, seat string) error {
	room, err := loadRoom(ctx, tx, roomID)
	if err != nil || room.Lead != seat {
		return err
	}
	return setLead(ctx, tx, now, fx, room, "")
}

// ---- the lead in a post ------------------------------------------------------------

// ownerCaused reports whether the seat has a turn in the room that has not ended
// and that the owner caused: an owner's trigger, or a message of the owner as
// its trigger. An ask posted during one goes to the owner even in a room with a
// lead.
func ownerCaused(ctx context.Context, tx *sql.Tx, room, seat string) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM rooms_turns t WHERE t.room_id = ? AND t.handle = ? AND t.status IN ('queued', 'running')
		AND (t.trigger = 'owner' OR EXISTS (SELECT 1 FROM rooms_messages m WHERE m.room_id = t.room_id AND m.seq = t.trigger_seq AND m.author_kind = 'owner')))`,
		room, seat).Scan(&n)
	return n == 1, err
}

// forwardable is 409 unless seq is an open ask to the lead in the room with no
// open forward (one question is one prompt of the owner). A member's open ask that
// is the owner's says so: it needs nothing from the lead.
func forwardable(ctx context.Context, tx *sql.Tx, room, lead string, seq int) error {
	var to, asker string
	var fwd int
	err := tx.QueryRowContext(ctx, `SELECT ask_to, handle, forward FROM rooms_asks WHERE room_id = ? AND seq = ? AND state = 'open'`,
		room, seq).Scan(&to, &asker, &fwd)
	switch {
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return err
	case err == nil && to == "" && fwd == 0 && asker != lead:
		return conflict("#"+strconv.Itoa(seq)+" went to the owner, not to you", "it needs nothing from you: the owner answers it")
	case err != nil || to != lead:
		return conflict("#"+strconv.Itoa(seq)+" is not an open ask to you", "forward an ask a member sent you that is still open")
	}
	err = tx.QueryRowContext(ctx, `SELECT seq FROM rooms_asks WHERE room_id = ? AND forward = ? AND state = 'open'`, room, seq).Scan(&fwd)
	switch {
	case err == nil:
		return conflict("#"+strconv.Itoa(seq)+" is forwarded already, in #"+strconv.Itoa(fwd), "the owner answers #"+strconv.Itoa(fwd))
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	return nil
}

// endedAsk is an ask endAsks ended.
type endedAsk struct {
	seq     int
	handle  string
	forward int
}

// endAsks ends the open asks seqs of a room as state (answered or dismissed),
// and with each the ask it forwards and the asks that forward it: an ask and
// its forwards end together, by any route. It returns every ask it ended.
func endAsks(ctx context.Context, tx *sql.Tx, room string, seqs []int, state string) ([]endedAsk, error) {
	var out []endedAsk
	for len(seqs) > 0 {
		q := seqs[0]
		seqs = seqs[1:]
		var e endedAsk
		err := tx.QueryRowContext(ctx, `SELECT seq, handle, forward FROM rooms_asks WHERE room_id = ? AND seq = ? AND state = 'open'`,
			room, q).Scan(&e.seq, &e.handle, &e.forward)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		} else if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE rooms_asks SET state = ? WHERE room_id = ? AND seq = ?`, state, room, q); err != nil {
			return nil, err
		}
		out = append(out, e)
		if e.forward != 0 {
			seqs = append(seqs, e.forward)
		}
		more, err := askSeqs(ctx, tx, `room_id = ? AND forward = ? AND state = 'open'`, room, e.seq)
		if err != nil {
			return nil, err
		}
		seqs = append(seqs, more...)
	}
	return out, nil
}

// askSeqs lists the seqs of the asks where selects.
func askSeqs(ctx context.Context, tx *sql.Tx, where string, args ...any) ([]int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.seq FROM rooms_asks a WHERE `+where+` ORDER BY a.seq`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var q int
		if err := rows.Scan(&q); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// forwardedAskers are the seats whose asks ended because a forward of them
// ended: the owner's answer to a forward reaches them too.
func forwardedAskers(ended []endedAsk) []string {
	var out []string
	for _, f := range ended {
		for _, q := range ended {
			if f.forward != 0 && q.seq == f.forward && !slices.Contains(out, q.handle) {
				out = append(out, q.handle)
			}
		}
	}
	return out
}

// leadCanAnswer reports whether the room's lead can take an ask now (contract
// 1.7, rule B). It cannot when its seat in the room reads muted, unreachable (its
// latest turn there failed and was not dismissed) or empty (no session), when it
// is silent by the rule a take of its handle uses (no contact for 24 hours and no
// turn queued or running), or when a mention could not give it a turn (the room
// paused, the budget spent with no turn of the lead queued): the same decision
// queueTurn makes, so a true here is a turn queued or joined there, and a false
// leaves no budget block behind. Nor can it when its turn queued in the room is
// older than turnExpiry: the ask would join it and be the owner's at once (rule A).
func leadCanAnswer(ctx context.Context, tx *sql.Tx, now time.Time, room roomRow) (bool, error) {
	seat, ok, err := loadSeat(ctx, tx, room.Lead)
	if err != nil || !ok {
		return false, err
	}
	mem, ok, err := loadMember(ctx, tx, room.ID, room.Lead)
	if err != nil || !ok || !mem.active() || mem.Muted || !seat.hasSession() {
		return false, err
	}
	turns, err := loadTurns(ctx, tx, qLiveBySeat, room.Lead)
	if err != nil {
		return false, err
	}
	liveAny, liveHere := false, false
	for _, t := range turns {
		if st := effective(t, now).Status; st == cockpitapi.TurnQueued || st == cockpitapi.TurnRunning {
			liveAny, liveHere = true, liveHere || t.Room == room.ID
		}
	}
	if !liveAny && now.Sub(parseStamp(seat.LastSeen)) >= silentSeat {
		return false, nil
	}
	if !liveHere {
		var failed int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT status = 'failed' AND dismissed = 0 FROM rooms_turns WHERE room_id = ? AND handle = ?
			ORDER BY id DESC LIMIT 1), 0)`, room.ID, room.Lead).Scan(&failed); err != nil || failed == 1 {
			return false, err
		}
	}
	var queued int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms_turns WHERE room_id = ? AND handle = ? AND status = 'queued'`,
		room.ID, room.Lead).Scan(&queued); err != nil {
		return false, err
	}
	if queued > 0 {
		// An ask joins the lead's queued turn, and that turn is the one rule A looks at:
		// queued longer than turnExpiry ago, the ask would be the owner's at once.
		var stale int
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM rooms_turns WHERE room_id = ? AND handle = ? AND status = 'queued'
			AND requested_at < ?)`, room.ID, room.Lead, queueCut(now)).Scan(&stale); err != nil || stale == 1 {
			return false, err
		}
	}
	out, _ := decideMention(mentionFacts{RoomStatus: room.Status, Active: mem.active(), Muted: mem.Muted, HasSession: seat.hasSession(),
		Queued: queued > 0, TurnsUsed: room.Used, TurnBudget: room.Budget})
	return out == mentionQueue || out == mentionFold, nil
}

// Bounds of ReadRoomResponse.Asks.
const (
	maxLeadAsks     = 20
	maxLeadAskBytes = 200
)

// leadAsks are the open asks to seat as the room's lead, oldest first, at most
// maxLeadAsks, each with the first maxLeadAskBytes of its message: every read of
// the lead carries them while they are open, whether or not their message is in
// that read. An ask the lead forwarded is the owner's now, and so is one that no
// longer waits with the lead (withLead, as a read sees it at now). nil for any
// other seat and when there are none.
func leadAsks(ctx context.Context, q queryer, now time.Time, room roomRow, seat string) ([]cockpitapi.RoomPinLine, error) {
	if room.Lead == "" || room.Lead != seat {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT a.seq, a.handle, m.created_at, m.body FROM rooms_asks a
		JOIN rooms_messages m ON m.room_id = a.room_id AND m.seq = a.seq
		WHERE a.room_id = @room AND a.ask_to = @seat AND a.state = 'open' AND NOT `+forwarded+` AND `+withLead+` ORDER BY a.seq LIMIT @limit`,
		append(leadArgs(now), sql.Named("room", room.ID), sql.Named("seat", seat), sql.Named("limit", maxLeadAsks))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cockpitapi.RoomPinLine
	for rows.Next() {
		var p cockpitapi.RoomPinLine
		if err := rows.Scan(&p.Seq, &p.Author, &p.At, &p.Text); err != nil {
			return nil, err
		}
		p.ID, p.Text = int64(p.Seq), clip(p.Text, maxLeadAskBytes)
		out = append(out, p)
	}
	return out, rows.Err()
}

// forwarded is the SQL condition of an ask a (an alias of rooms_asks) that has an
// open forward: it is not a prompt itself, whatever happens to the lead (rule C).
const forwarded = `EXISTS (SELECT 1 FROM rooms_asks f WHERE f.room_id = a.room_id AND f.forward = a.seq AND f.forward <> 0 AND f.state = 'open')`

// withLead is rule A, the one place it is written (contract 1.7 rule 3): an open
// ask a (an alias of rooms_asks) with ask_to set waits with the lead while ask_to
// is the room's lead, the lead is not muted in the room, and a turn in the room
// is running (it has not lapsed: started at most turnExpiry ago, rules.go) or was
// queued less than turnExpiry ago (requested_at). turnExpiry is 20 minutes, the
// limit of a running turn. Otherwise the ask is the owner's, and stays so: a
// queued turn keeps its own life, but an older one, or one the lead starts late,
// does not take the ask back (settleAsks runs before a turn starts or is queued).
// Its arguments are leadArgs(now).
const withLead = `(a.ask_to = (SELECT r.lead FROM rooms_rooms r WHERE r.id = a.room_id)
	AND NOT EXISTS (SELECT 1 FROM rooms_members m WHERE m.room_id = a.room_id AND m.handle = a.ask_to AND m.muted = 1)
	AND EXISTS (SELECT 1 FROM rooms_turns t WHERE t.room_id = a.room_id AND t.status IN ('queued', 'running')
		AND (t.status = 'running' AND COALESCE(NULLIF(t.started_at, ''), t.requested_at) >= @run_cut
			OR t.status = 'queued' AND t.requested_at >= @queue_cut)))`

// leadArgs are the arguments of withLead at now: the oldest start of a running
// turn and the oldest request of a queued turn that keep an ask with the lead
// (leadCuts).
func leadArgs(now time.Time) []any {
	run, queue := leadCuts(now)
	return []any{sql.Named("run_cut", run), sql.Named("queue_cut", queue)}
}

// leadCuts are the bounds of withLead at now, as stored times (whole seconds): a
// running turn holds while now - started_at <= turnExpiry, the first whole second
// at or after now - turnExpiry; a queued one while now - requested_at <
// turnExpiry, the first whole second after it.
func leadCuts(now time.Time) (run, queue string) {
	cut := now.Add(-turnExpiry)
	next := cut.Truncate(time.Second).Add(time.Second)
	if next.Add(-time.Second).Equal(cut) {
		return stamp(cut), stamp(next)
	}
	return stamp(next), stamp(next)
}

// queueCut is the oldest request of a queued turn that holds an ask at now.
func queueCut(now time.Time) string {
	_, queue := leadCuts(now)
	return queue
}

// settleAsks stores rule A (withLead) at now for the open asks to a lead in the
// room: an ask that no longer waits with the lead becomes the owner's, and stays
// so. An ask with an open forward stays as it is (rule C). It is called wherever
// that can change, and before anything could make an ask the lead's again: a
// turn ends or starts (moveTurn), a turn is queued (queueTurn), the lead changes
// (setLead), a seat is muted or deleted, the lead posts (leadAnswers).
func settleAsks(ctx context.Context, tx *sql.Tx, now time.Time, room string) error {
	_, err := tx.ExecContext(ctx, settleAsksSQL, append(leadArgs(now), sql.Named("room", room))...)
	return err
}

const settleAsksSQL = `UPDATE rooms_asks AS a SET ask_to = '' WHERE a.room_id = @room AND a.state = 'open' AND a.ask_to <> ''
	AND NOT ` + forwarded + ` AND NOT ` + withLead

// ---- seat routes: accept and the seat's invites --------------------------------------

// handleAccept is POST /v1/rooms/seats/accept: a session redeems an invite's code
// and takes its seat, as a member of the invite's room, in the order the contract
// gives (cockpitapi.AcceptInviteRequest).
func (s *service) handleAccept(w http.ResponseWriter, r *http.Request) {
	var in cockpitapi.AcceptInviteRequest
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
	key, wake, ref := checkTake(cockpitapi.TakeSeatRequest{MachineID: in.MachineID, Repo: in.Repo, Runtime: in.Runtime,
		SessionID: in.SessionID, WakeAddress: in.WakeAddress, WakeKind: in.WakeKind})
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	id, known := s.inviteOfCode(in.Code)
	var out cockpitapi.AcceptInviteResponse
	now := s.now()
	if !s.write(w, r, "accept", func(ctx context.Context, tx *sql.Tx, fx *effects) error {
		if err := settleInvites(ctx, tx, now); err != nil {
			return err
		}
		if !known {
			return noInvite()
		}
		x, err := loadInvite(ctx, tx, id)
		var nf *refusal
		if errors.As(err, &nf) {
			return noInvite()
		} else if err != nil {
			return err
		}
		if x.Status == cockpitapi.InviteAccepted && x.SessionKey == key && x.Machine == machine {
			return accepted(ctx, tx, now, x, &out) // the same session again: the same answer
		}
		if x.Status != cockpitapi.InviteOpen {
			return noInvite()
		}
		if x.Machine != machine {
			return forbidden("this invite is for machine "+x.Machine, "accept it from a session on that machine")
		}
		var holds string
		err = tx.QueryRowContext(ctx, `SELECT handle FROM rooms_seats WHERE machine_id = ? AND session_key = ?`, machine, key).Scan(&holds)
		switch {
		case err == nil:
			return conflict("this session already holds the seat @"+holds,
				"ask the owner or the room's lead to add @"+holds+" to the room instead")
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		room, err := roomFor(ctx, tx, now, fx, x.Room, true)
		if err != nil {
			return err
		}
		if err := roomHasSpace(ctx, tx, room.ID); err != nil {
			return err
		}
		var seats, held int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(handle = ?1 OR alias = ?1), 0) FROM rooms_seats`, x.Handle).Scan(&seats, &held); err != nil {
			return err
		}
		switch {
		case held > 0:
			return conflict("@"+x.Handle+" is taken by a seat", "the owner can revoke this invite and make another")
		case seats >= maxSeats:
			return conflict("the server holds its limit of seats", "ask the operator to delete seats nobody uses")
		}
		address := in.WakeAddress
		if wake == cockpitapi.WakeKindPoll {
			address = ""
		}
		if err := insertSeat(ctx, tx, seatRow{Handle: x.Handle, MachineID: machine, SessionKey: key, WakeKind: wake, WakeAddress: address,
			SessionID: in.SessionID, Repo: in.Repo, Runtime: in.Runtime, LastSeen: stamp(now), CreatedAt: stamp(now)}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO rooms_members (room_id, handle, joined_at) VALUES (?, ?, ?)`, room.ID, x.Handle, stamp(now)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE rooms_invites SET status = 'accepted', session_key = ? WHERE id = ?`, key, x.ID); err != nil {
			return err
		}
		x.Status, x.SessionKey = cockpitapi.InviteAccepted, key
		fx.room(room.ID)
		fx.seatOnly = true
		return accepted(ctx, tx, now, x, &out)
	}) {
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// accepted fills the answer of an accept: the seat, its room (with its purpose
// and lead) and the invite, without its code. The session that accepted must
// still hold the seat (rule G): a seat deleted since, or taken by another session
// since, leaves nothing to answer: 404, as for any code that opens nothing.
func accepted(ctx context.Context, tx *sql.Tx, now time.Time, x inviteRow, out *cockpitapi.AcceptInviteResponse) error {
	seat, ok, err := loadSeat(ctx, tx, x.Handle)
	if err != nil {
		return err
	}
	if !ok || seat.SessionKey != x.SessionKey || seat.MachineID != x.Machine {
		return noInvite()
	}
	room, err := loadRoom(ctx, tx, x.Room)
	if err != nil {
		return err
	}
	set, err := loadRoomSet(ctx, tx, now, room.ID)
	if err != nil {
		return err
	}
	members, err := membersOf(ctx, tx)
	if err != nil {
		return err
	}
	out.Seat, out.Room, out.Invite = seatInfo(seat), summary(room, members[room.ID], set), view(x, now)
	return nil
}

// invitesOp is POST /v1/rooms/seats/invites: the invites the seat asked for that
// are pending or open, with the codes of the open ones (only this seat sees
// them; a daemon start's only once it failed). Deleting a seat revokes the
// invites it asked for, so a later seat with its handle sees none of them.
func (s *service) invitesOp() seatOp[cockpitapi.RoomTarget, cockpitapi.InviteListResponse] {
	return seatOp[cockpitapi.RoomTarget, cockpitapi.InviteListResponse]{
		name: "invites",
		target: func(in *cockpitapi.RoomTarget) cockpitapi.RoomTarget {
			return cockpitapi.RoomTarget{Seat: in.Seat, Identity: in.Identity, SessionID: in.SessionID}
		},
		apply: func(ctx context.Context, tx *sql.Tx, now time.Time, sc scene, in *cockpitapi.RoomTarget, resp *cockpitapi.InviteListResponse, _ *effects) error {
			if err := settleInvites(ctx, tx, now); err != nil {
				return err
			}
			where, args := `asked_by = ? AND status IN ('pending', 'open')`, []any{sc.seat.Handle}
			if in.Room != "" {
				where, args = where+` AND room_id = ?`, append(args, in.Room)
			}
			rows, err := loadInvites(ctx, tx, where, args...)
			if err != nil {
				return err
			}
			resp.Invites = make([]cockpitapi.RoomInvite, 0, len(rows))
			for _, x := range rows {
				resp.Invites = append(resp.Invites, view(x, now))
			}
			s.withCodes(resp.Invites, true)
			return nil
		},
	}
}

// ---- daemon starts ----------------------------------------------------------------------

// handOut gives a claim that allows starts the starts of its machine that wait
// for a repo it lists, once: each moves to starting in the claim's own write, so
// a claim whose answer was lost does not get it again (it reads failed after
// startTimeout). An invite that expired, stored or not, gets no start. The codes
// are added by the handler, which holds the key.
func handOut(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, machine string, repos []string, out *[]cockpitapi.RelayStart) error {
	waiting, err := loadInvites(ctx, tx, `machine_id = ? AND start = 'waiting' AND status = 'open' AND opened_at >= ?`,
		machine, stamp(now.Add(-inviteLifetime)))
	if err != nil {
		return err
	}
	for _, x := range waiting {
		if !slices.Contains(repos, x.Repo) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE rooms_invites SET start = 'starting', handed_at = ? WHERE id = ? AND start = 'waiting'`, stamp(now), x.ID); err != nil {
			return err
		}
		fx.room(x.Room)
		*out = append(*out, cockpitapi.RelayStart{Invite: x.ID, Room: x.Room, Seat: x.Handle, Repo: x.Repo, Provider: x.Provider, Model: x.Model})
	}
	return nil
}

// handleRelayStarted is POST /v1/rooms/relay/started: the daemon's result of a
// start. 403 for another machine's invite, 404 for an invite this server does
// not hold or whose start it never handed out. The first result for a start
// that was handed out is recorded while the invite is open or accepted (rule
// F), also after the server read the start as failed by itself (no result in 20
// minutes, a restart): start_reported tells the two apart, never the reason's
// text. Anything else (a repeat, a revoked or expired invite) is 2xx and
// changes nothing. A failed start leaves the invite open.
func (s *service) handleRelayStarted(w http.ResponseWriter, r *http.Request) {
	var in cockpitapi.RelayStartResult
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
	now := s.now()
	if !s.write(w, r, "relay started", func(ctx context.Context, tx *sql.Tx, fx *effects) error {
		if !inviteIDRE.MatchString(in.Invite) {
			return notFound("start", "")
		}
		if err := settleInvites(ctx, tx, now); err != nil {
			return err
		}
		x, err := loadInvite(ctx, tx, in.Invite)
		var nf *refusal
		switch {
		case errors.As(err, &nf):
			return notFound("start", "")
		case err != nil:
			return err
		case x.Start == "" || x.Start == cockpitapi.StartWaiting:
			return notFound("start", "no start of this invite was handed out")
		case x.Machine != machine:
			return forbidden("this start belongs to another machine", "")
		case x.Reported || (x.Status != cockpitapi.InviteOpen && x.Status != cockpitapi.InviteAccepted):
			return nil
		}
		start, reason, thread := cockpitapi.StartStarted, "", clip(plainReason(in.ThreadID), maxSessionBytes)
		if !in.OK {
			start, reason = cockpitapi.StartFailed, clip(plainReason(in.Reason), maxReason)
			if reason == "" {
				reason = reasonNoResult
			}
		}
		fx.room(x.Room)
		_, err = tx.ExecContext(ctx, `UPDATE rooms_invites SET start = ?, reason = ?, thread_id = ?, start_reported = 1 WHERE id = ?`,
			start, reason, thread, x.ID)
		return err
	}) {
		return
	}
	writeJSON(w, http.StatusOK, cockpitapi.RoomActionResponse{Status: "recorded"})
}
