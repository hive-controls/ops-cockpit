package rooms

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// reqRow is one stored request. N is its number; the id a client sees is "rq-<N>".
type reqRow struct {
	N                                                int64
	Handle, Kind, Room, Name, Purpose, Members, Note string
	Status, Reason, Result, CreatedAt, DecidedAt     string
}

const reqCols = `n, handle, kind, room_id, name, purpose, members, note, status, reason, result_room, created_at, COALESCE(decided_at, '')`

func scanReq(r scanner) (reqRow, error) {
	var x reqRow
	err := r.Scan(&x.N, &x.Handle, &x.Kind, &x.Room, &x.Name, &x.Purpose, &x.Members, &x.Note, &x.Status, &x.Reason,
		&x.Result, &x.CreatedAt, &x.DecidedAt)
	return x, err
}

func requestID(n int64) string { return "rq-" + strconv.FormatInt(n, 10) }

// summarize is the wire form of a request; roomName is the name of the room a
// join asks for ("" when unknown).
func summarize(x reqRow, roomName string) cockpitapi.RoomRequestSummary {
	s := cockpitapi.RoomRequestSummary{ID: requestID(x.N), Status: x.Status, Kind: x.Kind, Room: x.Room, RoomName: roomName,
		Name: x.Name, ResultRoom: x.Result, Reason: x.Reason, Seat: x.Handle, Note: x.Note, CreatedAt: x.CreatedAt}
	if x.Kind == cockpitapi.RequestKindCreate {
		// What the request proposes (contract 1.6), as it was stored; a row without them shows none.
		s.Purpose = x.Purpose
		if x.Members != "" {
			s.Members = strings.Split(x.Members, ",")
		}
	}
	return s
}

// effectiveRequest is the request as a reader sees it at now: a pending request
// older than requestLifetime reads as expired (the next write stores that).
func effectiveRequest(x reqRow, now time.Time) reqRow {
	if x.Status == cockpitapi.RequestStatusPending && now.Sub(parseStamp(x.CreatedAt)) > requestLifetime {
		x.Status = cockpitapi.RequestStatusExpired
	}
	return x
}

// expireRequests stores the expiry of the pending requests older than requestLifetime.
func expireRequests(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, expireRequestsSQL, stamp(now), stamp(now.Add(-requestLifetime)))
	return err
}

const expireRequestsSQL = `UPDATE rooms_requests SET status = 'expired', decided_at = ? WHERE status = 'pending' AND created_at < ?`

// findPending returns the seat's pending request that asks for the same thing as
// in: the same room for a join, the same name for a create.
func findPending(ctx context.Context, tx *sql.Tx, handle string, in cockpitapi.RequestRoomPayload) (reqRow, bool, error) {
	room, name := in.Room, ""
	if in.Kind == cockpitapi.RequestKindCreate {
		room, name = "", in.Name
	}
	x, err := scanReq(tx.QueryRowContext(ctx, `SELECT `+reqCols+` FROM rooms_requests
		WHERE handle = ? AND status = 'pending' AND kind = ? AND room_id = ? AND name = ? COLLATE NOCASE ORDER BY n LIMIT 1`,
		handle, in.Kind, room, name))
	if err == sql.ErrNoRows {
		return reqRow{}, false, nil
	}
	return x, err == nil, err
}

// requestOp is POST /v1/rooms/request: a seat asks the owner to let it join a
// listed room (kind join), to make a room with it and some others (kind create,
// which may also ask for invites), or, as a room's lead, for invites to the room
// (kind invite; contract 1.7). The owner decides it (the owner actions
// confirm_request and deny_request, below); a request nobody decided in 24 hours
// reads as expired. A seat has at most maxPendingAsks pending requests. A request
// never changes once made: a repeat of a pending one (the same seat, kind, and room
// or name) is answered with it (duplicate true) when it asks for the same invites,
// and is 409 naming it when it asks for others.
func requestOp() seatOp[cockpitapi.RequestRoomPayload, cockpitapi.RequestRoomResponse] {
	return seatOp[cockpitapi.RequestRoomPayload, cockpitapi.RequestRoomResponse]{
		name:    "request",
		target:  func(in *cockpitapi.RequestRoomPayload) cockpitapi.RoomTarget { return in.RoomTarget },
		watcher: func(r *cockpitapi.RequestRoomResponse, w *cockpitapi.WatcherInfo) { r.Watcher = w },
		check: func(in *cockpitapi.RequestRoomPayload) *refusal {
			switch in.Kind {
			case cockpitapi.RequestKindJoin, cockpitapi.RequestKindCreate, cockpitapi.RequestKindInvite:
			default:
				return bad("kind must be %q, %q or %q", cockpitapi.RequestKindJoin, cockpitapi.RequestKindCreate, cockpitapi.RequestKindInvite)
			}
			if ref := checkLine("name", in.Name, cockpitapi.RoomMaxNameBytes, in.Kind == cockpitapi.RequestKindCreate); ref != nil {
				return ref
			}
			if ref := checkNote("purpose", in.Purpose, cockpitapi.RoomMaxPurposeBytes, false); ref != nil {
				return ref
			}
			if ref := checkNote("note", in.Note, cockpitapi.RoomMaxNoteBytes, false); ref != nil {
				return ref
			}
			if len(in.Members) > cockpitapi.RoomMaxProposedMembers {
				return tooLarge("members", cockpitapi.RoomMaxProposedMembers, "seats")
			}
			for _, m := range in.Members {
				if !validHandle(m) {
					return bad("members are seat handles")
				}
			}
			switch in.Kind {
			case cockpitapi.RequestKindJoin:
				if in.Room == "" {
					return bad("room is required to ask to join")
				}
				if len(in.Invites) > 0 {
					return bad("a join request holds no invites")
				}
			case cockpitapi.RequestKindCreate:
				if len(in.Members)+len(in.Invites) > cockpitapi.RoomMaxProposedMembers {
					return bad("a create request proposes at most %d seats and invites together", cockpitapi.RoomMaxProposedMembers)
				}
			case cockpitapi.RequestKindInvite:
				if in.Room == "" {
					return bad("room is required to ask for invites")
				}
				if len(in.Invites) < 1 || len(in.Invites) > cockpitapi.RoomMaxProposedMembers {
					return bad("an invite request holds 1 to %d invites", cockpitapi.RoomMaxProposedMembers)
				}
			}
			return checkSpecs(in.Invites, false)
		},
		apply: func(ctx context.Context, tx *sql.Tx, now time.Time, sc scene, in *cockpitapi.RequestRoomPayload, resp *cockpitapi.RequestRoomResponse, fx *effects) error {
			if err := expireRequests(ctx, tx, now); err != nil {
				return err
			}
			members := slices.Compact(slices.Sorted(slices.Values(in.Members)))
			roomName := ""
			if in.Kind == cockpitapi.RequestKindJoin {
				room, err := loadRoom(ctx, tx, in.Room)
				if err != nil || !room.Listed {
					if err == nil {
						err = notFound("room", "list the joinable rooms to find one")
					}
					return err
				}
				if room.Status == cockpitapi.RoomStatusClosed {
					return conflict("the room is closed", "")
				}
				roomName = room.Name
				mem, ok, err := loadMember(ctx, tx, room.ID, sc.seat.Handle)
				if err != nil {
					return err
				}
				if ok && mem.active() {
					return conflict("this seat is already a member of the room", "")
				}
				if ok && mem.Removed {
					return forbidden("the owner removed this seat from the room", "only the owner can add it back")
				}
			} else if in.Kind == cockpitapi.RequestKindInvite {
				room, err := loadRoom(ctx, tx, in.Room)
				if err != nil {
					return err
				}
				if room.Status == cockpitapi.RoomStatusClosed {
					return conflict("the room is closed", "")
				}
				if room.Lead != sc.seat.Handle {
					return forbidden("only the room's lead may ask for invites", "the owner invites directly, or makes this seat the lead")
				}
				roomName = room.Name
			} else {
				for _, m := range members {
					if _, ok, err := loadSeat(ctx, tx, m); err != nil {
						return err
					} else if !ok {
						return notFound("seat @"+m, "propose seats that have taken a seat")
					}
				}
			}
			specs := slices.Clone(in.Invites)
			for i := range specs {
				if specs[i].MachineID == "" {
					specs[i].MachineID = sc.seat.MachineID
				}
			}
			if prev, ok, err := findPending(ctx, tx, sc.seat.Handle, *in); err != nil {
				return err
			} else if ok {
				had, err := requestInvites(ctx, tx, `n = ?`, prev.N)
				if err != nil {
					return err
				}
				if !sameSpecs(had[prev.N], specs) {
					return conflict("this seat asked for this already in "+requestID(prev.N)+", with other invites",
						"a request never changes: wait for the owner to decide "+requestID(prev.N))
				}
				resp.Request, resp.Duplicate = summarize(prev, roomName), true
				resp.Request.Invites = had[prev.N]
				return nil
			}
			var pending int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms_requests WHERE handle = ? AND status = 'pending'`, sc.seat.Handle).Scan(&pending); err != nil {
				return err
			}
			if pending >= maxPendingAsks {
				return conflict("this seat has its limit of pending requests", "wait for the owner to decide")
			}
			row := reqRow{Handle: sc.seat.Handle, Kind: in.Kind, Room: in.Room, Name: in.Name, Purpose: in.Purpose,
				Members: strings.Join(members, ","), Note: in.Note, Status: cockpitapi.RequestStatusPending, CreatedAt: stamp(now)}
			if in.Kind == cockpitapi.RequestKindCreate {
				row.Room = ""
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO rooms_requests (handle, kind, room_id, name, purpose, members, note, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, row.Handle, row.Kind, row.Room, row.Name, row.Purpose, row.Members, row.Note, row.CreatedAt)
			if err != nil {
				return err
			}
			if row.N, err = res.LastInsertId(); err != nil {
				return err
			}
			if len(specs) > 0 {
				invitesRoom := ""
				if in.Kind == cockpitapi.RequestKindInvite {
					invitesRoom = in.Room
				}
				if _, err := addInvites(ctx, tx, now, specs, invitesRoom, row.N, sc.seat.Handle); err != nil {
					return err
				}
			}
			resp.Request = summarize(row, roomName)
			resp.Request.Invites = specs
			fx.seatOnly = true
			return nil
		},
	}
}

// handleRequestConfirm is POST /v1/rooms/request/confirm: a machine confirming its own
// request. The owner approves a request in the Cockpit (confirm_request), so a seat is
// refused. This is the safe default for now, not a decision: whether a machine may ever
// confirm is for the maintainer to say.
func handleRequestConfirm(w http.ResponseWriter, _ *http.Request) {
	writeRefusal(w, forbidden("a seat cannot approve a request", "the owner approves it in the Cockpit"))
}

// ---- the owner decides a request ------------------------------------------------------

// pendingRequest loads the request an action decides: 404 for one that does not exist, 409
// unless it is pending (a request older than a day is expired and stored so first).
func pendingRequest(ctx context.Context, tx *sql.Tx, now time.Time, id string) (reqRow, error) {
	if err := expireRequests(ctx, tx, now); err != nil {
		return reqRow{}, err
	}
	n, _ := strconv.ParseInt(strings.TrimPrefix(id, "rq-"), 10, 64)
	x, err := scanReq(tx.QueryRowContext(ctx, `SELECT `+reqCols+` FROM rooms_requests WHERE n = ?`, n))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return x, notFound("request", "")
	case err != nil:
		return x, err
	case x.Status != cockpitapi.RequestStatusPending:
		return x, conflict("the request is "+x.Status+", not pending", "")
	}
	return x, nil
}

// decide stores the decision on a request and fills the reply (its invites as the
// request proposed them, never a code). Its room_name is read as the list reads it: the
// name of the request's room, "" for a create request.
func decide(ctx context.Context, tx *sql.Tx, now time.Time, x reqRow, status, reason, result string, resp *cockpitapi.RoomOwnerResponse) error {
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_requests SET status = ?, reason = ?, result_room = ?, decided_at = ? WHERE n = ?`,
		status, reason, result, stamp(now), x.N); err != nil {
		return err
	}
	x.Status, x.Reason, x.Result, x.DecidedAt = status, reason, result, stamp(now)
	var roomName string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT name FROM rooms_rooms WHERE id = ?), '')`, x.Room).Scan(&roomName); err != nil {
		return err
	}
	req := summarize(x, roomName)
	invites, err := requestInvites(ctx, tx, `n = ?`, x.N)
	req.Invites = invites[x.N]
	resp.Request, resp.Room = &req, result
	return err
}

// sameSpecs reports whether two requests ask for the same invites, in any order.
func sameSpecs(a, b []cockpitapi.InviteSpec) bool {
	bySeat := func(s []cockpitapi.InviteSpec) []cockpitapi.InviteSpec {
		c := slices.Clone(s)
		slices.SortFunc(c, func(x, y cockpitapi.InviteSpec) int { return strings.Compare(x.Seat, y.Seat) })
		return c
	}
	return slices.Equal(bySeat(a), bySeat(b))
}

// applyConfirmRequest is the action confirm_request: a join adds the seat as a member (the
// owner may add back a seat it removed), a create makes the room with the requester and the
// seats it proposed that still exist, with the requester as its lead, and an invite request
// adds nothing but its invites. A create or invite request opens exactly the invites it holds
// that are still pending; one that holds a daemon start counts only from a person signed in
// (403 from the admin tier). Every kind gives the seat that asked a turn in the room
// (wakeAsker) while it is a member there, so it learns of the approval. 409 unless the request
// is pending, and for a room that closed, a room that is full, a seat that is gone or a name
// that cannot be a room any more, in which case the request stays pending and nothing is
// stored.
func applyConfirmRequest(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	x, err := pendingRequest(ctx, tx, now, in.Request)
	if err != nil {
		return err
	}
	if _, ok, err := loadSeat(ctx, tx, x.Handle); err != nil {
		return err
	} else if !ok {
		return conflict("the seat no longer exists", "deny the request")
	}
	var starts int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM rooms_invites WHERE request_n = ? AND status = 'pending' AND auto_start = 1)`, x.N).Scan(&starts); err != nil {
		return err
	}
	if starts == 1 && !byPerson(ctx) {
		return personOnly()
	}
	var ref *refusal
	if x.Kind == cockpitapi.RequestKindInvite {
		room, err := roomFor(ctx, tx, now, fx, x.Room, true)
		if errors.As(err, &ref) && ref.status == http.StatusNotFound {
			return conflict("the room no longer exists", "deny the request")
		} else if err != nil {
			return err
		}
		if err := openInvites(ctx, tx, now, fx, room.ID, `request_n = ?`, x.N); err != nil {
			return err
		}
		if mem, ok, err := loadMember(ctx, tx, room.ID, x.Handle); err != nil {
			return err
		} else if ok && mem.active() {
			if err := wakeAsker(ctx, tx, now, fx, room.ID, x.Handle); err != nil {
				return err
			}
		}
		fx.room(room.ID)
		return decide(ctx, tx, now, x, cockpitapi.RequestStatusApproved, "", room.ID, resp)
	}
	if x.Kind == cockpitapi.RequestKindJoin {
		room, err := roomFor(ctx, tx, now, fx, x.Room, true)
		if errors.As(err, &ref) && ref.status == http.StatusNotFound {
			return conflict("the room no longer exists", "deny the request")
		} else if err != nil {
			return err
		}
		if _, err := admit(ctx, tx, now, fx, room.ID, x.Handle); err != nil {
			return err
		}
		if err := wakeAsker(ctx, tx, now, fx, room.ID, x.Handle); err != nil {
			return err
		}
		fx.room(room.ID)
		return decide(ctx, tx, now, x, cockpitapi.RequestStatusApproved, "", room.ID, resp)
	}
	members, skipped := []string{x.Handle}, []string(nil)
	for _, m := range strings.Split(x.Members, ",") {
		if m == "" || m == x.Handle {
			continue
		}
		if _, ok, err := loadSeat(ctx, tx, m); err != nil {
			return err
		} else if ok {
			members = append(members, m)
		} else {
			skipped = append(skipped, m)
		}
	}
	id, err := makeRoom(ctx, tx, now, fx, x.Name, x.Purpose, false, cockpitapi.RoomDefaultTurnBudget, slices.Compact(slices.Sorted(slices.Values(members))))
	if errors.As(err, &ref) && ref.status == http.StatusBadRequest {
		return conflict(ref.msg, "deny the request")
	} else if err != nil {
		return err
	}
	for _, m := range skipped {
		if _, err := systemLine(ctx, tx, now, id, "@"+m+" no longer exists, so it was not added", 0); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_rooms SET lead = ? WHERE id = ?`, x.Handle, id); err != nil {
		return err
	}
	if err := openInvites(ctx, tx, now, fx, id, `request_n = ?`, x.N); err != nil {
		return err
	}
	if err := wakeAsker(ctx, tx, now, fx, id, x.Handle); err != nil {
		return err
	}
	return decide(ctx, tx, now, x, cockpitapi.RequestStatusApproved, "", id, resp)
}

// wakeAsker gives the seat whose request was approved a turn in the room it joined or made,
// with the owner's trigger, so it starts even though nothing in the room is new to the seat.
// queueTurn decides it by the rules of an owner's mention (none in a paused room, none for a
// muted seat or one with no session, a turn already queued kept instead, no budget spent) and
// writes the line that says what it did; none of those outcomes fails the approval. The seat
// is a member of the room by then, so queueTurn's one refusal (not a member) cannot happen:
// only a database failure is returned.
func wakeAsker(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, room, seat string) error {
	q, err := queueTurn(ctx, tx, now, fx, queueIn{Room: room, Seat: seat, Trigger: cockpitapi.TurnTriggerOwner, ByOwner: true})
	if err != nil {
		return err
	}
	if q.Outcome == mentionQueue {
		fx.woke(seat, q.Wake == cockpitapi.WakeKindT3)
	}
	return nil
}

// applyDenyRequest is the action deny_request: its pending invites are revoked. 409 unless
// the request is pending.
func applyDenyRequest(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	x, err := pendingRequest(ctx, tx, now, in.Request)
	if err != nil {
		return err
	}
	if x.Room != "" {
		fx.room(x.Room)
	} else {
		fx.seatOnly = true
	}
	if err := revokeRequestInvites(ctx, tx, `n = ?`, x.N); err != nil {
		return err
	}
	if err := decide(ctx, tx, now, x, cockpitapi.RequestStatusDenied, in.Reason, "", resp); err != nil {
		return err
	}
	resp.Room = ""
	return nil
}
