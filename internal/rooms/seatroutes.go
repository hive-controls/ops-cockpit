package rooms

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// The seat routes. Each answers in this order: the credential (the router), the
// caller's right to act on the seat (403, 404 for no such seat), the room (404),
// the request's own validity (400, 413), the seat's standing in the room (403,
// 409), then the rule of the route. A request refused at any step stores nothing,
// because everything happens in one write that a refusal rolls back.

// scene is what a seat route inside a write starts from.
type scene struct {
	seat   seatRow
	room   roomRow // zero for a route that acts on no room
	mem    memberRow
	member bool // the seat is a current member of the room
}

// enter resolves the seat inside a write and records its contact (checked: it
// also counts as a look at its rooms). For a route that acts in a room it also
// loads the room (404), stores the lapse of the room's turns, and reads the seat's
// membership; membership is the caller's to require.
func enter(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, p auth.Principal, t cockpitapi.RoomTarget, inRoom, checked bool) (scene, error) {
	seat, err := seatFor(ctx, tx, p, t)
	if err != nil {
		return scene{}, err
	}
	sc := scene{seat: seat}
	if checked {
		// The seat's turns that lapsed before this check-in are stored first, as a
		// claim does: a seat that was away does not bring them back, and an ask a
		// read already showed as the owner's stays the owner's.
		if err := expireTurns(ctx, tx, now, fx, scope{handle: seat.Handle}); err != nil {
			return sc, err
		}
	}
	if err := touchSeat(ctx, tx, now, seat.Handle, checked); err != nil || !inRoom {
		return sc, err
	}
	if t.Room == "" {
		return sc, bad("room is required")
	}
	if sc.room, err = loadRoom(ctx, tx, t.Room); err != nil {
		return sc, err
	}
	if err := expireTurns(ctx, tx, now, fx, scope{room: t.Room}); err != nil {
		return sc, err
	}
	// The room as the lazy rules left it (a discussion's end, contract 1.8).
	if sc.room, err = loadRoom(ctx, tx, t.Room); err != nil {
		return sc, err
	}
	mem, ok, err := loadMember(ctx, tx, t.Room, seat.Handle)
	sc.mem, sc.member = mem, ok && mem.active()
	return sc, err
}

// requireMember is 403 unless the seat is a current member of the room.
func (sc scene) requireMember() error {
	if !sc.member {
		return forbidden("this seat is not a member of the room", "the owner adds a seat to a room; or ask with room_manage request")
	}
	return nil
}

// requireOpen is 409 when the room is closed: a closed room takes nothing more.
func (sc scene) requireOpen() error {
	if sc.room.Status == cockpitapi.RoomStatusClosed {
		return closedRoom()
	}
	return nil
}

// seatOp is a seat route: its declaration. seatRoute turns it into the handler, so
// that a route is what is particular to it and the shell (read the body, resolve
// the seat, the order of refusals above, the write, the watcher, the reply) exists
// once.
type seatOp[Req, Resp any] struct {
	name   string
	target func(*Req) cockpitapi.RoomTarget
	// room is true for a route that acts in the room its target names.
	room bool
	// checked is true for a route that counts as the seat looking at its rooms.
	checked bool
	// member and open require the seat to be a member of the room and the room not
	// to be closed, before apply runs.
	member, open bool
	// check is the validity of the request (400, 413), after the seat is known.
	check func(*Req) *refusal
	// apply is the rule of the route.
	apply func(ctx context.Context, tx *sql.Tx, now time.Time, sc scene, in *Req, resp *Resp, fx *effects) error
	// watcher sets the reply's watcher hint.
	watcher func(*Resp, *cockpitapi.WatcherInfo)
}

func seatRoute[Req, Resp any](s *service, o seatOp[Req, Resp]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in Req
		if !readJSON(w, r, &in) {
			return
		}
		var resp Resp
		now, p := s.now(), principal(r)
		if !s.write(w, r, o.name, func(ctx context.Context, tx *sql.Tx, fx *effects) error {
			var zero Resp
			resp = zero
			sc, err := enter(ctx, tx, now, fx, p, o.target(&in), o.room, o.checked)
			if err != nil {
				return err
			}
			if o.check != nil {
				if ref := o.check(&in); ref != nil {
					return ref
				}
			}
			if o.member {
				if err := sc.requireMember(); err != nil {
					return err
				}
			}
			if o.open {
				if err := sc.requireOpen(); err != nil {
					return err
				}
			}
			if err := o.apply(ctx, tx, now, sc, &in, &resp, fx); err != nil {
				return err
			}
			if o.watcher != nil {
				wi, err := watcherFor(ctx, tx, now, sc.seat)
				o.watcher(&resp, wi)
				return err
			}
			return nil
		}) {
			return
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

func actionWatcher(r *cockpitapi.RoomActionResponse, w *cockpitapi.WatcherInfo) { r.Watcher = w }

// refused writes the answer for err (a refusal as itself, anything else as a
// database failure) and returns false; it returns true for a nil err.
func (s *service) refused(w http.ResponseWriter, op string, err error) bool {
	if err == nil {
		return true
	}
	var ref *refusal
	if errors.As(err, &ref) {
		writeRefusal(w, ref)
		return false
	}
	httpapi.WriteDatabaseError(w, s.log, "rooms: "+op, err)
	return false
}

func roomTarget(room, seat string, id *cockpitapi.SeatIdentity, session string) cockpitapi.RoomTarget {
	return cockpitapi.RoomTarget{Room: room, Seat: seat, Identity: id, SessionID: session}
}

// ---- post -------------------------------------------------------------------

// postOp is POST /v1/rooms/post. It is idempotent on the request's id: the same
// id with the same text and doing from the same seat stores nothing and answers
// the original seq with duplicate true (no turn, no budget); the same id with
// other content is 409. Doing may be empty (the contract sends an unset one as
// ""); a non-empty doing replaces the seat's doing in the room.
//
// In a room with a lead (contract 1.7) a member's ask to the owner goes to the
// lead and starts (or joins) a turn of the lead, except during a turn the owner
// caused and when the lead cannot answer now (leadCanAnswer), or cannot be given
// a turn; the notes say where it went (routeAsk). The lead's post that mentions
// an asking seat answers its asks that are with this lead now (leadAnswers); with
// forward it passes one on to the owner and answers nothing (rule D).
//
// While the room's discussion is active (contract 1.8) the post's mention turns and
// the lead's turn for its ask spend no budget and count in the discussion's turns,
// and it gives the other members discussion turns; the order is the contract's:
// the mention turns, then the lead's turn, then the discussion turns, so that the
// turn that reaches the discussion's ceiling ends it and the later ones follow the
// rules without one. The ask is stored after the lead's turn, and it is the lead's
// only when the lead has that turn (queued or joined); otherwise it is the owner's
// and the note says so. Outside a discussion the lead's turn is queued first, as
// in contract 1.7.
func postOp() seatOp[cockpitapi.PostRoomRequest, cockpitapi.PostRoomResponse] {
	return seatOp[cockpitapi.PostRoomRequest, cockpitapi.PostRoomResponse]{
		name: "post", room: true,
		target: func(in *cockpitapi.PostRoomRequest) cockpitapi.RoomTarget { return in.RoomTarget },
		check: func(in *cockpitapi.PostRoomRequest) *refusal {
			if !validClientID(in.ID) {
				return bad("id is required: 1 to %d of A-Z a-z 0-9 . _ : @ + ~ -", maxClientIDBytes)
			}
			if in.Forward < 0 {
				return bad("forward is the seq of an ask")
			}
			if ref := checkBody("text", in.Text, cockpitapi.RoomMaxTextBytes, true); ref != nil {
				return ref
			}
			return checkLine("doing", in.Doing, cockpitapi.RoomMaxDoingBytes, false)
		},
		watcher: func(r *cockpitapi.PostRoomResponse, w *cockpitapi.WatcherInfo) { r.Watcher = w },
		apply: func(ctx context.Context, tx *sql.Tx, now time.Time, sc scene, in *cockpitapi.PostRoomRequest, resp *cockpitapi.PostRoomResponse, fx *effects) error {
			if prev, ok, err := findByClientID(ctx, tx, sc.room.ID, in.ID); err != nil {
				return err
			} else if ok {
				if !prev.sameSend(cockpitapi.MessageKindSeat, sc.seat.Handle, in.Text, in.Doing) {
					return conflict("a different message with this id is already stored", "send a changed message under a new id")
				}
				resp.Seq, resp.Duplicate = prev.Seq, true
				return nil
			}
			for _, step := range []error{sc.requireOpen(), sc.requireMember()} {
				if step != nil {
					return step
				}
			}
			if sc.mem.Muted {
				return forbidden("this seat is muted in the room", "the owner can unmute it")
			}
			lead, isLead := sc.room.Lead, sc.room.Lead != "" && sc.room.Lead == sc.seat.Handle
			if in.Forward != 0 {
				if !isLead {
					return forbidden("only the room's lead may forward an ask", "")
				}
				if err := forwardable(ctx, tx, sc.room.ID, lead, in.Forward); err != nil {
					return err
				}
			}
			plan, err := planMentions(ctx, tx, sc.room.ID, sc.seat.Handle, in.Text)
			if err != nil {
				return err
			}
			isAsk := slices.Contains(plan.Stored, cockpitapi.OwnerMention)
			if resp.Seq, err = appendMessage(ctx, tx, now, sc.room.ID, newMessage{Kind: cockpitapi.MessageKindSeat, Author: sc.seat.Handle,
				ClientID: in.ID, Body: in.Text, Doing: in.Doing, Mentions: plan.Stored}); err != nil {
				return err
			}
			if in.Doing != "" {
				if _, err := tx.ExecContext(ctx, `UPDATE rooms_members SET doing = ?, doing_at = ? WHERE room_id = ? AND handle = ?`,
					in.Doing, stamp(now), sc.room.ID, sc.seat.Handle); err != nil {
					return err
				}
			}
			if isLead && in.Forward == 0 { // a forward answers nothing (rule D)
				if err := leadAnswers(ctx, tx, now, sc.room.ID, lead, plan.Targets); err != nil {
					return err
				}
			}
			var notes []string
			storeAsk := func(askTo string) error {
				_, err := tx.ExecContext(ctx, `INSERT INTO rooms_asks (room_id, seq, handle, ask_to, forward) VALUES (?, ?, ?, ?, ?)`,
					sc.room.ID, resp.Seq, sc.seat.Handle, askTo, in.Forward)
				return err
			}
			// In a discussion the lead's turn waits until the mention turns are queued,
			// and an ask to the lead is stored after that turn: stored before, the
			// queueTurn of a mention turn would settle it (rule A) while the lead has no
			// turn yet, and take it from the lead.
			deferLead := discussionOn(sc.room.Disc, now)
			askTo := ""
			if isAsk || in.Forward != 0 {
				if isAsk && in.Forward == 0 && !isLead {
					if askTo, notes, err = routeAsk(ctx, tx, now, fx, sc, resp, &plan, deferLead); err != nil {
						return err
					}
				}
				if !deferLead || askTo == "" {
					if err := storeAsk(askTo); err != nil {
						return err
					}
				}
			}
			res, err := startTurns(ctx, tx, now, fx, sc.room.ID, plan, resp.Seq, false)
			if err != nil {
				return err
			}
			if deferLead && askTo != "" {
				// The mention turns may have ended the discussion (60 turns); the lead's
				// turn is then judged by the budget, and with none the ask is the owner's.
				with, err := queueLead(ctx, tx, now, fx, sc.room.ID, lead, resp)
				if err != nil {
					return err
				}
				if !with {
					askTo, notes = "", []string{leadCannot(lead)}
				}
				if err := storeAsk(askTo); err != nil {
					return err
				}
			}
			if err := discussionTurns(ctx, tx, now, fx, sc.room.ID, sc.seat.Handle, resp.Seq); err != nil {
				return err
			}
			// The post ends the seat's own turn last: the ask, and every turn the post
			// starts, are stored, so settleAsks sees them (rules A and C).
			if err := settleOwn(ctx, tx, now, fx, sc.seat, sc.room.ID, evSeatPost); err != nil {
				return err
			}
			for _, h := range res.Started {
				resp.Started = append(resp.Started, cockpitapi.SeatRef{Seat: h})
			}
			resp.Notes = append(notes, res.Notes...)
			fx.room(sc.room.ID)
			return nil
		},
	}
}

// routeAsk decides where a member's new ask goes (contract 1.7, rule B) and
// returns the lead's handle, or "" for the owner, with the notes for the poster.
// The ask goes to the owner in a room with no lead, in a turn the owner caused,
// and when the lead cannot be given a turn now (leadCanAnswer). Otherwise it goes
// to the lead, whose turn this queues (or, with later, the caller queues after the
// post's mention turns: queueLead), or joins the one queued; the lead leaves plan,
// so startTurns does not queue it again.
func routeAsk(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, sc scene, resp *cockpitapi.PostRoomResponse, plan *mentionPlan, later bool) (string, []string, error) {
	lead := sc.room.Lead
	if lead == "" {
		return "", nil, nil
	}
	if caused, err := ownerCaused(ctx, tx, sc.room.ID, sc.seat.Handle); err != nil || caused {
		return "", nil, err
	}
	if can, err := leadCanAnswer(ctx, tx, now, sc.room); err != nil || !can {
		return "", []string{leadCannot(lead)}, err
	}
	// leadCanAnswer made queueTurn's decision: this queues the lead's turn or joins the one queued.
	plan.Targets = slices.DeleteFunc(slices.Clone(plan.Targets), func(h string) bool { return h == lead })
	if !later {
		if _, err := queueLead(ctx, tx, now, fx, sc.room.ID, lead, resp); err != nil {
			return "", nil, err
		}
	}
	return lead, []string{askedLead(lead)}, nil
}

// askedLead is the note of an ask that went to the lead.
func askedLead(lead string) string {
	return "your ask went to @" + lead + ", the room's lead, who answers it or passes it on to the owner"
}

// leadCannot is the note of an ask that went to the owner because the lead cannot
// be given a turn.
func leadCannot(lead string) string {
	return "@" + lead + ", the room's lead, cannot answer now, so your ask went to the owner"
}

// queueLead queues the lead's turn for a seat's ask (or joins the one queued), and
// reports whether the lead has that turn (queued or folded). An active discussion
// makes it free (contract 1.8).
func queueLead(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, room, lead string, resp *cockpitapi.PostRoomResponse) (bool, error) {
	q, err := queueTurn(ctx, tx, now, fx, queueIn{Room: room, Seat: lead, Trigger: cockpitapi.TurnTriggerMention, TriggerSeq: resp.Seq, Free: true})
	if err != nil {
		return false, err
	}
	if q.Outcome == mentionQueue {
		resp.Started = append(resp.Started, cockpitapi.SeatRef{Seat: lead})
		fx.woke(lead, q.Wake == cockpitapi.WakeKindT3)
	}
	return q.Outcome == mentionQueue || q.Outcome == mentionFold, nil
}

// leadAnswers is the post of the room's lead mentioning seats: it answers their
// open asks that are with this lead now (rule A, stored first by settleAsks) and
// have no open forward. An ask that is the owner's, directly or since, ends only
// by the owner's answer or dismissal; a forward is never the lead's to answer.
func leadAnswers(ctx context.Context, tx *sql.Tx, now time.Time, room, lead string, seats []string) error {
	if len(seats) == 0 {
		return nil
	}
	if err := settleAsks(ctx, tx, now, room); err != nil {
		return err
	}
	args := []any{room, lead}
	for _, h := range seats {
		args = append(args, h)
	}
	seqs, err := askSeqs(ctx, tx, `a.room_id = ? AND a.state = 'open' AND a.ask_to = ? AND a.forward = 0 AND NOT `+forwarded+`
		AND a.handle IN (`+marks(len(seats))+`)`, args...)
	if err != nil {
		return err
	}
	_, err = endAsks(ctx, tx, room, seqs, cockpitapi.AskAnswered)
	return err
}

// ---- read -------------------------------------------------------------------

// unreadPage returns the newest `limit` messages of a room after a seq that are
// not the seat's own or system lines, oldest first, and how many more there were.
// The count is made only when the page is full, and over a covering index
// (rooms_messages_unread), so an own read of a long backlog stays cheap.
func unreadPage(ctx context.Context, q queryer, room string, after int, handle string, limit int) ([]msgRow, int, error) {
	const where = ` WHERE room_id = ? AND seq > ? AND author_kind <> 'system' AND author_handle <> ?`
	ms, err := loadMessages(ctx, q, `SELECT `+msgCols+` FROM rooms_messages`+where+` ORDER BY seq DESC LIMIT ?`, room, after, handle, limit)
	if err != nil {
		return nil, 0, err
	}
	skipped := 0
	if len(ms) == limit {
		err = q.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms_messages`+where+` AND seq < ?`, room, after, handle, ms[len(ms)-1].Seq).Scan(&skipped)
	}
	slices.Reverse(ms)
	return ms, skipped, err
}

// briefOf is a room's briefing as a reader sees it, nil when none was written.
func briefOf(x roomRow) *cockpitapi.RoomBrief {
	if x.BriefText == "" {
		return nil
	}
	return &cockpitapi.RoomBrief{Summary: x.BriefText, UpdatedAt: x.BriefAt, Author: x.BriefAuthor, Seq: x.BriefSeq, MessagesSince: x.LastSeq - x.BriefSeq}
}

// pinsOf lists a room's pins that are not struck.
func pinsOf(ctx context.Context, q queryer, room string) ([]cockpitapi.RoomPinLine, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, author, seq, text, created_at FROM rooms_pins WHERE room_id = ? AND struck = 0 ORDER BY id`, room)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cockpitapi.RoomPinLine
	for rows.Next() {
		var p cockpitapi.RoomPinLine
		if err := rows.Scan(&p.ID, &p.Author, &p.Seq, &p.Text, &p.At); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// readOp is POST /v1/rooms/read: a seat reads a room. With neither since_seq nor
// headers it is the seat's own read: it returns the briefing, the pins and the
// seat's unread messages from others (the newest cockpitapi.RoomReadMaxUnread,
// with the rest counted in skipped), the room's lead and, for the lead, its open
// asks (leadAsks; both in every read, a peek too), moves the seat's read cursor to the last
// message returned and, for a poll seat, starts its queued turn in the room (or
// skips it when nothing was unread). It is the only request that moves a cursor.
// With since_seq or headers it is a peek: it moves no cursor and starts no turn
// (it records the seat's contact and nothing else). A peek with since_seq pages
// forward as the transcript route does: the oldest RoomReadMaxUnread messages
// after it, whoever wrote them, skipped 0.
func readOp() seatOp[cockpitapi.ReadRoomRequest, cockpitapi.ReadRoomResponse] {
	return seatOp[cockpitapi.ReadRoomRequest, cockpitapi.ReadRoomResponse]{
		name: "read", room: true, checked: true, member: true,
		target:  func(in *cockpitapi.ReadRoomRequest) cockpitapi.RoomTarget { return in.RoomTarget },
		watcher: func(r *cockpitapi.ReadRoomResponse, w *cockpitapi.WatcherInfo) { r.Watcher = w },
		apply: func(ctx context.Context, tx *sql.Tx, now time.Time, sc scene, in *cockpitapi.ReadRoomRequest, resp *cockpitapi.ReadRoomResponse, fx *effects) error {
			peek := in.SinceSeq != nil || in.Headers
			var (
				msgs []msgRow
				err  error
			)
			if in.SinceSeq != nil {
				msgs, err = loadMessages(ctx, tx, `SELECT `+msgCols+` FROM rooms_messages WHERE room_id = ? AND seq > ? ORDER BY seq LIMIT ?`,
					sc.room.ID, max(0, *in.SinceSeq), cockpitapi.RoomReadMaxUnread)
			} else {
				msgs, resp.Skipped, err = unreadPage(ctx, tx, sc.room.ID, sc.mem.LastRead, sc.seat.Handle, cockpitapi.RoomReadMaxUnread)
			}
			if err != nil {
				return err
			}
			if resp.Messages, err = records(ctx, tx, now, sc.room.ID, msgs, in.Headers); err != nil {
				return err
			}
			resp.Brief, resp.Lead, resp.Discussion = briefOf(sc.room), sc.room.Lead, activeDiscussion(sc.room.Disc, now)
			if resp.Asks, err = leadAsks(ctx, tx, now, sc.room, sc.seat.Handle); err != nil {
				return err
			}
			if resp.Pins, err = pinsOf(ctx, tx, sc.room.ID); err != nil || peek {
				return err
			}
			if len(msgs) > 0 {
				if _, err := tx.ExecContext(ctx, `UPDATE rooms_members SET last_read_seq = ? WHERE room_id = ? AND handle = ?`,
					msgs[len(msgs)-1].Seq, sc.room.ID, sc.seat.Handle); err != nil {
					return err
				}
				fx.room(sc.room.ID)
			}
			resp.TurnTrigger, err = takeTurnByRead(ctx, tx, now, fx, sc, len(msgs) > 0)
			return err
		},
	}
}

// takeTurnByRead applies the seat's own read to its queued turn in the room: a poll
// seat's turn starts (or is skipped when nothing was unread; a turn the owner forced
// starts anyway). A seat that already has a turn running elsewhere keeps the turn
// queued, and a t3 seat's turn is left to its relay. The result is the trigger of the
// turn this read started, "" when it started none.
func takeTurnByRead(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, sc scene, unread bool) (started string, err error) {
	turns, err := loadTurns(ctx, tx, qLiveByRoomOf, sc.room.ID, sc.seat.Handle)
	if err != nil {
		return "", err
	}
	for _, t := range turns {
		moved, err := moveTurn(ctx, tx, now, fx, t, evSeatRead, turnFacts{Wake: sc.seat.WakeKind, Unread: unread || t.Trigger == cockpitapi.TurnTriggerOwner}, "nothing new to read")
		if err != nil {
			return "", err
		}
		if !moved {
			continue
		}
		if cur, err := loadTurn(ctx, tx, t.ID); err != nil {
			return "", err
		} else if cur.Status == cockpitapi.TurnRunning {
			started = t.Trigger
		}
	}
	return started, nil
}

// ---- pass, brief, busy ------------------------------------------------------

// passOp is POST /v1/rooms/pass: the seat ends its turn in the room without a
// post. A seat with no turn waiting or running there passes harmlessly.
func passOp() seatOp[cockpitapi.RoomTarget, cockpitapi.RoomActionResponse] {
	return seatOp[cockpitapi.RoomTarget, cockpitapi.RoomActionResponse]{
		name: "pass", room: true, member: true, watcher: actionWatcher,
		target: func(in *cockpitapi.RoomTarget) cockpitapi.RoomTarget { return *in },
		apply: func(ctx context.Context, tx *sql.Tx, now time.Time, sc scene, _ *cockpitapi.RoomTarget, resp *cockpitapi.RoomActionResponse, fx *effects) error {
			resp.Status = "passed"
			return settleOwn(ctx, tx, now, fx, sc.seat, sc.room.ID, evSeatPass)
		},
	}
}

// briefOp is POST /v1/rooms/brief: a member writes the room's briefing (at most
// cockpitapi.RoomMaxBriefBytes), which replaces the last one. A closed room keeps
// its latest briefing and takes no new one.
func briefOp() seatOp[cockpitapi.BriefRoomRequest, cockpitapi.RoomActionResponse] {
	return seatOp[cockpitapi.BriefRoomRequest, cockpitapi.RoomActionResponse]{
		name: "brief", room: true, member: true, open: true, watcher: actionWatcher,
		target: func(in *cockpitapi.BriefRoomRequest) cockpitapi.RoomTarget {
			return roomTarget(in.Room, in.Seat, in.Identity, in.SessionID)
		},
		check: func(in *cockpitapi.BriefRoomRequest) *refusal {
			return checkBody("text", in.Text, cockpitapi.RoomMaxBriefBytes, true)
		},
		apply: func(ctx context.Context, tx *sql.Tx, now time.Time, sc scene, in *cockpitapi.BriefRoomRequest, resp *cockpitapi.RoomActionResponse, fx *effects) error {
			resp.Status = "briefed"
			fx.room(sc.room.ID)
			_, err := tx.ExecContext(ctx, `UPDATE rooms_rooms SET brief_text = ?, brief_author = ?, brief_seq = last_seq, brief_at = ? WHERE id = ?`,
				in.Text, sc.seat.Handle, stamp(now), sc.room.ID)
			return err
		},
	}
}

// busyOp is POST /v1/rooms/busy: a seat marks itself busy for some minutes, or
// clears the mark. The mark is shown to the people watching; it changes no rule.
func busyOp() seatOp[cockpitapi.BusyRoomRequest, cockpitapi.RoomActionResponse] {
	return seatOp[cockpitapi.BusyRoomRequest, cockpitapi.RoomActionResponse]{
		name: "busy", watcher: actionWatcher,
		target: func(in *cockpitapi.BusyRoomRequest) cockpitapi.RoomTarget {
			return roomTarget("", in.Seat, in.Identity, in.SessionID)
		},
		check: func(in *cockpitapi.BusyRoomRequest) *refusal {
			switch {
			case in.Clear && in.Minutes > 0:
				return bad("send minutes or clear, not both")
			case !in.Clear && (in.Minutes < 1 || in.Minutes > maxBusyMinutes):
				return bad("minutes must be 1 to %d (or send clear)", maxBusyMinutes)
			}
			return nil
		},
		apply: func(ctx context.Context, tx *sql.Tx, now time.Time, sc scene, in *cockpitapi.BusyRoomRequest, resp *cockpitapi.RoomActionResponse, fx *effects) error {
			var until any
			resp.Status = "cleared"
			if !in.Clear {
				resp.Status, resp.BusyUntil = "busy", stamp(now.Add(time.Duration(in.Minutes)*time.Minute))
				until = resp.BusyUntil
			}
			fx.seatOnly = true
			if _, err := tx.ExecContext(ctx, `UPDATE rooms_seats SET busy_until = ? WHERE handle = ?`, until, sc.seat.Handle); err != nil {
				return err
			}
			return memberRooms(ctx, tx, sc.seat.Handle, fx)
		},
	}
}

// ---- pin, react -------------------------------------------------------------

// pinOp is POST /v1/rooms/pin: a member pins a note (at most
// cockpitapi.RoomMaxPinBytes, at most maxActivePins unstruck pins per room), or
// strikes a pin of the room by its id. A pin may point at a message by seq.
func pinOp() seatOp[cockpitapi.PinRoomRequest, cockpitapi.RoomActionResponse] {
	return seatOp[cockpitapi.PinRoomRequest, cockpitapi.RoomActionResponse]{
		name: "pin", room: true, member: true, open: true, watcher: actionWatcher,
		target: func(in *cockpitapi.PinRoomRequest) cockpitapi.RoomTarget {
			return roomTarget(in.Room, in.Seat, in.Identity, in.SessionID)
		},
		check: func(in *cockpitapi.PinRoomRequest) *refusal {
			switch {
			case in.Strike > 0 && in.Text != nil:
				return bad("send text to pin or strike to strike, not both")
			case in.Strike <= 0 && in.Text == nil:
				return bad("send text to pin, or strike with a pin's id")
			case in.Seq < 0:
				return bad("seq must be a message's seq")
			case in.Text != nil:
				return checkBody("text", *in.Text, cockpitapi.RoomMaxPinBytes, true)
			}
			return nil
		},
		apply: func(ctx context.Context, tx *sql.Tx, now time.Time, sc scene, in *cockpitapi.PinRoomRequest, resp *cockpitapi.RoomActionResponse, fx *effects) error {
			fx.room(sc.room.ID)
			if in.Strike > 0 {
				var known int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms_pins WHERE id = ? AND room_id = ?`, in.Strike, sc.room.ID).Scan(&known); err != nil {
					return err
				}
				if known == 0 {
					return notFound("pin", "the pins are in the room's read")
				}
				resp.Status = "struck"
				_, err := tx.ExecContext(ctx, `UPDATE rooms_pins SET struck = 1 WHERE id = ? AND room_id = ?`, in.Strike, sc.room.ID)
				return err
			}
			if in.Seq > sc.room.LastSeq {
				return notFound("message", "seq is a message of this room")
			}
			var active int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms_pins WHERE room_id = ? AND struck = 0`, sc.room.ID).Scan(&active); err != nil {
				return err
			}
			if active >= maxActivePins {
				return conflict("the room holds its limit of pins", "strike a pin first")
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO rooms_pins (room_id, author, seq, text, created_at) VALUES (?, ?, ?, ?, ?)`,
				sc.room.ID, sc.seat.Handle, in.Seq, *in.Text, stamp(now))
			if err != nil {
				return err
			}
			id, err := res.LastInsertId()
			resp.Status = "pinned"
			resp.Pin = cockpitapi.RoomPinLine{ID: id, Author: sc.seat.Handle, Seq: in.Seq, Text: *in.Text, At: stamp(now)}
			return err
		},
	}
}

// reactOp is POST /v1/rooms/react: a member reacts to a message with "+1" or "-1"
// (one reaction per seat and message; another replaces it, "none" removes it). A
// reaction wakes nobody and ends no turn. The reply carries the message's counts.
func reactOp() seatOp[cockpitapi.ReactRoomRequest, cockpitapi.RoomActionResponse] {
	values := map[string]string{"+1": "up", "-1": "down", "none": ""}
	return seatOp[cockpitapi.ReactRoomRequest, cockpitapi.RoomActionResponse]{
		name: "react", room: true, member: true, open: true, watcher: actionWatcher,
		target: func(in *cockpitapi.ReactRoomRequest) cockpitapi.RoomTarget {
			return roomTarget(in.Room, in.Seat, in.Identity, in.SessionID)
		},
		check: func(in *cockpitapi.ReactRoomRequest) *refusal {
			if _, ok := values[in.Reaction]; !ok {
				return bad(`reaction must be "+1", "-1" or "none"`)
			}
			return nil
		},
		apply: func(ctx context.Context, tx *sql.Tx, now time.Time, sc scene, in *cockpitapi.ReactRoomRequest, resp *cockpitapi.RoomActionResponse, fx *effects) error {
			if in.Seq < 1 || in.Seq > sc.room.LastSeq {
				return notFound("message", "seq is a message of this room")
			}
			var res sql.Result
			var err error
			if v := values[in.Reaction]; v == "" {
				res, err = tx.ExecContext(ctx, `DELETE FROM rooms_reactions WHERE room_id = ? AND seq = ? AND actor = ?`, sc.room.ID, in.Seq, sc.seat.Handle)
			} else {
				res, err = tx.ExecContext(ctx, `INSERT INTO rooms_reactions (room_id, seq, actor, value) VALUES (?, ?, ?, ?)
					ON CONFLICT (room_id, seq, actor) DO UPDATE SET value = excluded.value WHERE value <> excluded.value`,
					sc.room.ID, in.Seq, sc.seat.Handle, v)
			}
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				fx.room(sc.room.ID)
			}
			resp.Status = "reacted"
			return tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(value = 'up'), 0), COALESCE(SUM(value = 'down'), 0) FROM rooms_reactions
				WHERE room_id = ? AND seq = ?`, sc.room.ID, in.Seq).Scan(&resp.Up, &resp.Down)
		},
	}
}

// ---- join and leave -----------------------------------------------------------

// joinOp is POST /v1/rooms/join: a seat that left a room comes back. A seat joins
// only a room the owner put it in or approved it for, so a seat that never was a
// member, or that the owner removed, is 403 (the owner adds it, or approves its
// request). A seat that is a member answers 2xx.
func joinOp() seatOp[cockpitapi.RoomTarget, cockpitapi.RoomActionResponse] {
	return seatOp[cockpitapi.RoomTarget, cockpitapi.RoomActionResponse]{
		name: "join", room: true, watcher: actionWatcher,
		target: func(in *cockpitapi.RoomTarget) cockpitapi.RoomTarget { return *in },
		apply: func(ctx context.Context, tx *sql.Tx, now time.Time, sc scene, _ *cockpitapi.RoomTarget, resp *cockpitapi.RoomActionResponse, fx *effects) error {
			resp.Room, resp.Status = sc.room.ID, "joined"
			switch {
			case sc.member:
				resp.Status = "member"
				return nil
			case sc.mem.Room == "" && sc.room.Listed:
				return forbidden("this seat was not invited to the room", "ask the owner, or request to join a listed room: room_manage request")
			case sc.mem.Room == "":
				// The lead is not named: the 403 says no more about an unlisted room than that it exists.
				return forbidden("this seat was not invited to the room", "the room takes no join requests: its lead or the owner must invite this seat")
			case sc.mem.Removed:
				return forbidden("the owner removed this seat from the room", "only the owner can add it back")
			}
			if err := sc.requireOpen(); err != nil {
				return err
			}
			if err := roomHasSpace(ctx, tx, sc.room.ID); err != nil {
				return err
			}
			fx.room(sc.room.ID)
			_, err := tx.ExecContext(ctx, `UPDATE rooms_members SET left_at = NULL WHERE room_id = ? AND handle = ?`, sc.room.ID, sc.seat.Handle)
			return err
		},
	}
}

// roomHasSpace is 409 when the room holds cockpitapi.RoomMaxMembers members.
func roomHasSpace(ctx context.Context, tx *sql.Tx, room string) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms_members WHERE room_id = ? AND left_at IS NULL`, room).Scan(&n); err != nil {
		return err
	}
	if n >= cockpitapi.RoomMaxMembers {
		return conflict("the room holds its limit of members", "")
	}
	return nil
}

// leaveOp is POST /v1/rooms/leave: the seat leaves the room, and its queued turn
// there is cancelled. A lead that leaves is no longer the lead. It may rejoin
// (joinOp). A seat that already left answers 2xx; one that never was a member is
// 403.
func leaveOp() seatOp[cockpitapi.RoomTarget, cockpitapi.RoomActionResponse] {
	return seatOp[cockpitapi.RoomTarget, cockpitapi.RoomActionResponse]{
		name: "leave", room: true, watcher: actionWatcher,
		target: func(in *cockpitapi.RoomTarget) cockpitapi.RoomTarget { return *in },
		apply: func(ctx context.Context, tx *sql.Tx, now time.Time, sc scene, _ *cockpitapi.RoomTarget, resp *cockpitapi.RoomActionResponse, fx *effects) error {
			resp.Room, resp.Status = sc.room.ID, "left"
			if sc.mem.Room == "" {
				return forbidden("this seat is not a member of the room", "")
			}
			if !sc.member {
				return nil
			}
			fx.room(sc.room.ID)
			if _, err := tx.ExecContext(ctx, `UPDATE rooms_members SET left_at = ? WHERE room_id = ? AND handle = ?`, stamp(now), sc.room.ID, sc.seat.Handle); err != nil {
				return err
			}
			if err := cancelQueued(ctx, tx, now, fx, sc.room.ID, sc.seat.Handle, "the seat left the room"); err != nil {
				return err
			}
			if err := dropLead(ctx, tx, now, fx, sc.room.ID, sc.seat.Handle); err != nil {
				return err
			}
			// A seat that left cannot pass or post: its running turn ends, as replied or
			// silent by what it posted since it started.
			return settleOwn(ctx, tx, now, fx, sc.seat, sc.room.ID, evDoneOK)
		},
	}
}
