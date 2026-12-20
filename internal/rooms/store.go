package rooms

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// queryer is what a loader needs: a write transaction or the database's read
// handle both satisfy it, so a loader serves a write and a GET alike.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type scanner interface{ Scan(dest ...any) error }

// ---- rows ---------------------------------------------------------------

type roomRow struct {
	ID, Name, Purpose, Status string
	Listed                    bool
	Budget, Used              int
	BlockedSeat               string
	LastSeq                   int
	BriefText, BriefAuthor    string
	BriefSeq                  int
	BriefAt                   string
	CreatedAt, ClosedAt       string
	Lead                      string
	// Disc is the room's latest discussion (contract 1.8).
	Disc discRow
}

// discCols are a room's discussion columns (migration 0003); roomDiscCols the
// same of the room rd that the turn queries join.
const (
	discCols = `COALESCE(discussion_until, ''), COALESCE(discussion_away_at, ''), discussion_turns, discussion_ended,
	COALESCE(discussion_ended_at, '')`
	roomDiscCols = `COALESCE(rd.discussion_until, ''), COALESCE(rd.discussion_away_at, ''), COALESCE(rd.discussion_turns, 0),
	COALESCE(rd.discussion_ended, ''), COALESCE(rd.discussion_ended_at, '')`
)

func (d *discRow) dests() []any { return []any{&d.Until, &d.AwayAt, &d.Turns, &d.Ended, &d.EndedAt} }

const roomCols = `id, name, purpose, status, listed, turn_budget, turns_used, budget_blocked_seat, last_seq,
	brief_text, brief_author, brief_seq, COALESCE(brief_at, ''), created_at, COALESCE(closed_at, ''), lead, ` + discCols

func scanRoom(r scanner) (roomRow, error) {
	var x roomRow
	err := r.Scan(append([]any{&x.ID, &x.Name, &x.Purpose, &x.Status, &x.Listed, &x.Budget, &x.Used, &x.BlockedSeat, &x.LastSeq,
		&x.BriefText, &x.BriefAuthor, &x.BriefSeq, &x.BriefAt, &x.CreatedAt, &x.ClosedAt, &x.Lead}, x.Disc.dests()...)...)
	return x, err
}

// loadRoom reads one room; an unknown id is a 404 refusal.
func loadRoom(ctx context.Context, q queryer, id string) (roomRow, error) {
	x, err := scanRoom(q.QueryRowContext(ctx, `SELECT `+roomCols+` FROM rooms_rooms WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return roomRow{}, notFound("room", "list the rooms to find its id")
	}
	return x, err
}

type seatRow struct {
	Handle, MachineID, SessionKey, WakeKind, WakeAddress, SessionID string
	Repo, Runtime, Lane, Alias, BusyUntil                           string
	LastSeen, LastChecked, CreatedAt                                string
}

// seatColsAs lists the seat's columns, each qualified by the table alias a ("" for
// none); seatCols is the unqualified list.
func seatColsAs(a string) string {
	if a != "" {
		a += "."
	}
	return a + "handle, " + a + "machine_id, " + a + "session_key, " + a + "wake_kind, " + a + "wake_address, " + a + "session_id, " +
		a + "repo, " + a + "runtime, " + a + "lane, COALESCE(" + a + "alias, ''), COALESCE(" + a + "busy_until, ''), " +
		a + "last_seen, COALESCE(" + a + "last_checked_at, ''), " + a + "created_at"
}

var seatCols = seatColsAs("")

func (x *seatRow) dests() []any {
	return []any{&x.Handle, &x.MachineID, &x.SessionKey, &x.WakeKind, &x.WakeAddress, &x.SessionID, &x.Repo, &x.Runtime,
		&x.Lane, &x.Alias, &x.BusyUntil, &x.LastSeen, &x.LastChecked, &x.CreatedAt}
}

func scanSeat(r scanner) (seatRow, error) {
	var x seatRow
	err := r.Scan(x.dests()...)
	return x, err
}

// loadSeat reads one seat by handle; ok is false when there is none.
func loadSeat(ctx context.Context, q queryer, handle string) (seatRow, bool, error) {
	x, err := scanSeat(q.QueryRowContext(ctx, `SELECT `+seatCols+` FROM rooms_seats WHERE handle = ?`, handle))
	if errors.Is(err, sql.ErrNoRows) {
		return seatRow{}, false, nil
	}
	return x, err == nil, err
}

// hasSession reports whether the seat has a session to wake.
func (x seatRow) hasSession() bool { return x.WakeAddress != "" || x.SessionID != "" }

type memberRow struct {
	Room, Handle, JoinedAt string
	Muted, Left, Removed   bool
	LastRead               int
	Doing, DoingAt         string
}

const memberCols = `room_id, handle, joined_at, muted, left_at IS NOT NULL, removed_by_owner, last_read_seq, doing,
	COALESCE(doing_at, '')`

func scanMember(r scanner) (memberRow, error) {
	var x memberRow
	err := r.Scan(&x.Room, &x.Handle, &x.JoinedAt, &x.Muted, &x.Left, &x.Removed, &x.LastRead, &x.Doing, &x.DoingAt)
	return x, err
}

// loadMember reads a seat's membership of a room (current or past); ok is false
// when the seat never was a member.
func loadMember(ctx context.Context, q queryer, room, handle string) (memberRow, bool, error) {
	x, err := scanMember(q.QueryRowContext(ctx, `SELECT `+memberCols+` FROM rooms_members WHERE room_id = ? AND handle = ?`, room, handle))
	if errors.Is(err, sql.ErrNoRows) {
		return memberRow{}, false, nil
	}
	return x, err == nil, err
}

// active reports whether the member is in the room now.
func (m memberRow) active() bool { return !m.Left }

// turnRow is one turn. Seen is when its seat last checked in (a poll seat) or
// its machine last claimed (a t3 seat): what lapse reads for a queued turn. Disc
// is true for a plain discussion turn, and RoomDisc is its room's latest
// discussion, which lapse reads for one (contract 1.8).
type turnRow struct {
	ID                                     int64
	Room, Handle, Machine, Trigger, Status string
	Wake, Reason                           string
	TriggerSeq, StartSeq                   int
	Requested, Started, Ended, Seen        string
	Dismissed                              bool
	Disc                                   bool
	RoomDisc                               discRow
}

// The queries that read turns, each stating the condition of the partial index
// that serves it (rooms_turns_live_* for status IN ('queued', 'running'),
// rooms_turns_failed, rooms_turns_ended); TestHotQueriesUseTheirIndexes holds each
// to its plan.
const (
	turnCols = `SELECT t.id, t.room_id, t.handle, t.machine_id, t.trigger, t.status, t.reason, t.trigger_seq, t.start_seq,
	t.requested_at, COALESCE(t.started_at, ''), COALESCE(t.ended_at, ''), t.dismissed,
	COALESCE(` + turnSeen + `, ''), COALESCE(s.wake_kind, ''), t.discussion, ` + roomDiscCols + `
	FROM rooms_turns t`
	turnJoin = ` LEFT JOIN rooms_seats s ON s.handle = t.handle LEFT JOIN rooms_relays rl ON rl.machine_id = t.machine_id
	LEFT JOIN rooms_rooms rd ON rd.id = t.room_id `
	// turnSeen is when the seat of turn t last checked in (poll) or its machine last
	// claimed (t3), over turnJoin: the base of a queued turn's lapse (rules.go: lapse).
	turnSeen = `CASE s.wake_kind WHEN 'poll' THEN s.last_checked_at ELSE rl.last_claim_at END`
	// turnSelect is a query without a named index; the hot queries below name theirs
	// (INDEXED BY), because SQLite, without statistics, would otherwise pick the
	// index over every turn of the room for a query a partial index serves.
	turnSelect = turnCols + turnJoin
)

// laterNone keeps a turn that is its seat's latest in the room: a failure stops
// waiting on the owner once the seat has a later turn.
const laterNone = ` AND NOT EXISTS (SELECT 1 FROM rooms_turns l WHERE l.room_id = t.room_id AND l.handle = t.handle AND l.id > t.id)`

const (
	qLiveAll       = turnSelect + `WHERE t.status IN ('queued', 'running')`
	qLiveByRoom    = turnCols + ` INDEXED BY rooms_turns_live_room` + turnJoin + `WHERE t.room_id = ? AND t.status IN ('queued', 'running')`
	qLiveByRoomOf  = turnCols + ` INDEXED BY rooms_turns_live_room` + turnJoin + `WHERE t.room_id = ? AND t.handle = ? AND t.status IN ('queued', 'running')`
	qLiveByMachine = turnCols + ` INDEXED BY rooms_turns_live_machine` + turnJoin + `WHERE t.machine_id = ? AND t.status IN ('queued', 'running') ORDER BY t.id`
	qLiveBySeat    = turnCols + ` INDEXED BY rooms_turns_live_seat` + turnJoin + `WHERE t.handle = ? AND t.status IN ('queued', 'running')`
	qFailedAll     = turnCols + ` INDEXED BY rooms_turns_failed` + turnJoin + `WHERE t.status = 'failed' AND t.dismissed = 0` + laterNone
	qFailedByRoom  = turnCols + ` INDEXED BY rooms_turns_failed` + turnJoin + `WHERE t.room_id = ? AND t.status = 'failed' AND t.dismissed = 0` + laterNone
	qEndedByRoom   = turnCols + ` INDEXED BY rooms_turns_ended` + turnJoin + `WHERE t.room_id = ? AND t.ended_at IS NOT NULL ORDER BY t.ended_at DESC, t.id DESC LIMIT ?`
	// qShownByRoom is the turns a room's detail shows (its args: the room, the room,
	// how many ended ones): every live turn and the newest ended ones, one statement.
	qShownByRoom = turnSelect + `WHERE t.id IN (SELECT id FROM (
		SELECT id FROM rooms_turns INDEXED BY rooms_turns_live_room WHERE room_id = ? AND status IN ('queued', 'running')
		UNION ALL
		SELECT id FROM (SELECT id FROM rooms_turns INDEXED BY rooms_turns_ended WHERE room_id = ? AND ended_at IS NOT NULL ORDER BY ended_at DESC, id DESC LIMIT ?)))`
	qTurnByID = turnSelect + `WHERE t.id = ?`
)

func scanTurn(r scanner) (turnRow, error) {
	var x turnRow
	err := r.Scan(&x.ID, &x.Room, &x.Handle, &x.Machine, &x.Trigger, &x.Status, &x.Reason, &x.TriggerSeq, &x.StartSeq,
		&x.Requested, &x.Started, &x.Ended, &x.Dismissed, &x.Seen, &x.Wake, &x.Disc, &x.RoomDisc.Until, &x.RoomDisc.AwayAt,
		&x.RoomDisc.Turns, &x.RoomDisc.Ended, &x.RoomDisc.EndedAt)
	return x, err
}

// loadTurns runs one of the turn queries and reads every row.
func loadTurns(ctx context.Context, q queryer, query string, args ...any) ([]turnRow, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []turnRow
	for rows.Next() {
		t, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// loadTurn reads one turn; an unknown id is a 404 refusal.
func loadTurn(ctx context.Context, q queryer, id int64) (turnRow, error) {
	x, err := scanTurn(q.QueryRowContext(ctx, qTurnByID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return turnRow{}, notFound("turn", "")
	}
	return x, err
}

// ---- the store API of slices 3 and 4 --------------------------------------
//
// appendMessage, queueTurn and moveTurn are the only functions that insert a
// message or change a turn (expireTurns and cancelQueued call moveTurn). Each
// runs inside a write transaction the caller holds (store.Writes.Do), takes the
// time as a parameter, and reports the rooms it changed in effects, which the
// caller publishes after the commit. stepTurn (rules.go) is the one state
// machine: no SQL here encodes a transition of its own.

// newMessage is a message to append. Kind is cockpitapi.MessageKind*; Author is the
// seat handle, cockpitapi.OwnerMention for the owner, or "" for a system line.
type newMessage struct {
	Kind     string
	Author   string
	ClientID string // "" for none (a system line)
	Body     string
	Doing    string
	Mentions []string
	TurnID   int64 // 0 for none
}

// appendMessage stores a message as the room's next one and returns its seq. The
// seq is the room's last_seq plus one, taken inside the write transaction (the
// write gate and BEGIN IMMEDIATE make that the only writer), so seqs of a room
// are 1, 2, 3, ... with no gap and no reuse.
func appendMessage(ctx context.Context, tx *sql.Tx, now time.Time, room string, m newMessage) (int, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_rooms SET last_seq = last_seq + 1 WHERE id = ?`, room); err != nil {
		return 0, err
	}
	var seq int
	if err := tx.QueryRowContext(ctx, `SELECT last_seq FROM rooms_rooms WHERE id = ?`, room).Scan(&seq); err != nil {
		return 0, err
	}
	var client, turn any
	if m.ClientID != "" {
		client = m.ClientID
	}
	if m.TurnID != 0 {
		turn = m.TurnID
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO rooms_messages
		(room_id, seq, client_id, author_kind, author_handle, doing, mentions, turn_id, created_at, body)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		room, seq, client, m.Kind, m.Author, m.Doing, strings.Join(m.Mentions, ","), turn, stamp(now), m.Body)
	return seq, err
}

// systemLine appends a turn line (a system message) to a room.
func systemLine(ctx context.Context, tx *sql.Tx, now time.Time, room, body string, turnID int64) (int, error) {
	return appendMessage(ctx, tx, now, room, newMessage{Kind: cockpitapi.MessageKindSystem, Body: body, TurnID: turnID})
}

// queueIn is a request to start a turn of one seat in a room.
type queueIn struct {
	Room, Seat string
	// Trigger is cockpitapi.TurnTrigger*; TriggerSeq the message that caused it.
	Trigger    string
	TriggerSeq int
	// ByOwner is true when the owner caused it (it spends no budget).
	ByOwner bool
	// Quiet writes no transcript line for a queued or folded turn: the caller
	// writes one line for many turns (the owner's "@all").
	Quiet bool
	// Free is true for a seat-started turn that an active discussion makes free
	// (a seat's mention, the lead's turn for a seat's ask; contract 1.8): while
	// the discussion is active it spends no budget and counts in its turns.
	Free bool
	// Discussion is true for a discussion turn (discussionTurns): it is queued
	// only while the discussion is active, spends no budget, counts in its turns,
	// writes no line at all, and is stored as a plain discussion turn.
	Discussion bool
}

// queueResult is what queueTurn did. TurnID is set when a turn was queued. Seq is
// the seq of the transcript line it appended (0 for none). Note is the line's
// text for an outcome that has one. Wake is the seat's wake kind.
type queueResult struct {
	Outcome mentionOutcome
	TurnID  int64
	Seq     int
	Note    string
	Wake    string
}

// queueTurn applies decideMention for one seat of a room: it queues a turn (and
// spends the budget when a seat caused it), folds the mention into the queued turn,
// or refuses, and appends the transcript line that says so. A seat that never was
// a member, or does not exist, is a 404 refusal: the caller filters those.
func queueTurn(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in queueIn) (queueResult, error) {
	room, err := loadRoom(ctx, tx, in.Room)
	if err != nil {
		return queueResult{}, err
	}
	seat, ok, err := loadSeat(ctx, tx, in.Seat)
	if err != nil {
		return queueResult{}, err
	}
	mem, isMember, err := loadMember(ctx, tx, in.Room, in.Seat)
	if err != nil {
		return queueResult{}, err
	}
	if !ok || !isMember {
		return queueResult{}, notFound("member", "")
	}
	// The discussion is read as this write has left it, turn by turn: the turn
	// that reaches its ceiling ends it, and the later turns of the same write
	// follow the rules without one (contract 1.8).
	on := discussionOn(room.Disc, now)
	if in.Discussion && !on {
		return queueResult{Outcome: mentionNoDiscussion}, nil
	}
	free := on && (in.Discussion || in.Free)
	counted := free && !in.ByOwner
	var queued int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms_turns WHERE room_id = ? AND handle = ? AND status = 'queued'`,
		in.Room, in.Seat).Scan(&queued); err != nil {
		return queueResult{}, err
	}
	out, why := decideMention(mentionFacts{ByOwner: in.ByOwner, Free: free, RoomStatus: room.Status, Active: mem.active(), Muted: mem.Muted,
		HasSession: seat.hasSession(), Queued: queued > 0, TurnsUsed: room.Used, TurnBudget: room.Budget})
	res := queueResult{Outcome: out, Wake: seat.WakeKind}
	switch out {
	case mentionPaused:
		return res, nil
	case mentionQueue:
		// What reads show of the room's asks is stored first: a new turn does not
		// give the lead back an ask that became the owner's (rule A).
		if err := settleAsks(ctx, tx, now, in.Room); err != nil {
			return res, err
		}
		r, err := tx.ExecContext(ctx, `INSERT INTO rooms_turns (room_id, handle, machine_id, trigger, trigger_seq, requested_at, discussion)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, in.Room, in.Seat, seat.MachineID, in.Trigger, in.TriggerSeq, stamp(now), in.Discussion)
		if err != nil {
			return res, err
		}
		if res.TurnID, err = r.LastInsertId(); err != nil {
			return res, err
		}
		if !in.ByOwner && !free {
			if _, err := tx.ExecContext(ctx, `UPDATE rooms_rooms SET turns_used = turns_used + 1 WHERE id = ?`, in.Room); err != nil {
				return res, err
			}
		}
		if counted {
			if err := countDiscussionTurn(ctx, tx, now, fx, room); err != nil {
				return res, err
			}
		}
		res.Note = "Waking @" + in.Seat
	case mentionFold:
		// A mention that folds into a queued discussion turn makes it a mention
		// turn, which the end of the discussion does not cancel (contract 1.8).
		if !in.Discussion && in.Trigger == cockpitapi.TurnTriggerMention {
			if _, err := tx.ExecContext(ctx, `UPDATE rooms_turns SET discussion = 0 WHERE room_id = ? AND handle = ? AND status = 'queued' AND discussion = 1`,
				in.Room, in.Seat); err != nil {
				return res, err
			}
		}
		res.Note = "@" + in.Seat + " already has a turn waiting"
	case mentionIneligible:
		res.Note = "@" + in.Seat + " was not woken: " + why
	case mentionBudget:
		if _, err := tx.ExecContext(ctx, `UPDATE rooms_rooms SET budget_blocked_seat = ? WHERE id = ?`, in.Seat, in.Room); err != nil {
			return res, err
		}
		res.Note = "@" + in.Seat + " was not woken: " + why + "; the room waits on the owner"
	}
	if in.Quiet && (out == mentionQueue || out == mentionFold) || in.Discussion {
		return res, nil
	}
	res.Seq, err = systemLine(ctx, tx, now, in.Room, res.Note, res.TurnID)
	return res, err
}

// clip cuts s to at most n bytes at a character boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// moveTurn applies an event to a turn through stepTurn and stores the result: it
// is the only code that changes a turn's status. at is when the event happened (the
// time of a lapse, otherwise now). An event that does not apply, or a turn that
// already ended or moved, changes nothing and moved is false. Facts the caller
// cannot know are filled in here: whether the seat posted since the turn started
// (done ok). A queued turn starts only if its seat has no turn running: the seat's
// lapsed turns, in every room, are stored first (they are failed, whatever room
// the write is in), and a seat that is still running a turn elsewhere keeps the
// turn queued. The reason is kept to maxReason bytes.
func moveTurn(ctx context.Context, tx *sql.Tx, at time.Time, fx *effects, t turnRow, ev turnEvent, f turnFacts, reason string) (moved bool, err error) {
	if ev == evDoneOK {
		var posted int
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM rooms_messages WHERE room_id = ? AND seq > ? AND author_kind = 'seat' AND author_handle = ?)`,
			t.Room, t.StartSeq, t.Handle).Scan(&posted); err != nil {
			return false, err
		}
		f.Posted = posted == 1
	}
	to, ok := stepTurn(t.Status, ev, f)
	if !ok {
		return false, nil
	}
	var res sql.Result
	if to == cockpitapi.TurnRunning {
		if err := expireTurns(ctx, tx, at, fx, scope{handle: t.Handle}); err != nil {
			return false, err
		}
		var running int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms_turns WHERE handle = ? AND status = 'running'`, t.Handle).Scan(&running); err != nil || running > 0 {
			return false, err
		}
		// As before a turn is queued: a late start does not take an ask back (rule A).
		if err := settleAsks(ctx, tx, at, t.Room); err != nil {
			return false, err
		}
		res, err = tx.ExecContext(ctx, `UPDATE rooms_turns SET status = 'running', started_at = ?,
			start_seq = (SELECT last_seq FROM rooms_rooms WHERE id = ?) WHERE id = ? AND status = 'queued'`, stamp(at), t.Room, t.ID)
	} else {
		res, err = tx.ExecContext(ctx, `UPDATE rooms_turns SET status = ?, reason = ?, ended_at = ? WHERE id = ? AND status = ?`,
			to, clip(reason, maxReason), stamp(at), t.ID, t.Status)
	}
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	fx.room(t.Room)
	if to != cockpitapi.TurnRunning && to != cockpitapi.TurnQueued {
		// A turn ended: an ask to the lead does not wait in a room where no turn is
		// queued or running (contract 1.7, rule A).
		if err := settleAsks(ctx, tx, at, t.Room); err != nil {
			return false, err
		}
	}
	return true, nil
}

// dismissTurn marks a failed turn as no longer waiting on the owner. It changes no
// status: the status is moveTurn's alone.
func dismissTurn(ctx context.Context, tx *sql.Tx, id int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE rooms_turns SET dismissed = 1 WHERE id = ? AND status = 'failed'`, id)
	return err
}

// scope selects the turns a lazy expiry looks at: those of one room, of one seat
// in every room, or of one machine in every room.
type scope struct{ room, handle, machine string }

// expireTurns stores the lapse (rules.go: lapse) of the live turns in scope. Every
// write that touches a room's turns calls it for the room first, and every start
// of a turn for the seat (moveTurn).
func expireTurns(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, sc scope) error {
	query, arg := qLiveByRoom, sc.room
	switch {
	case sc.machine != "":
		query, arg = qLiveByMachine, sc.machine
	case sc.room == "":
		query, arg = qLiveBySeat, sc.handle
	}
	turns, err := loadTurns(ctx, tx, query, arg)
	if err != nil {
		return err
	}
	// A discussion that ended by its time or by the owner's absence is stored
	// first, with its line, before the write's own rules apply (contract 1.8):
	// for the room of a write into a room, and for every room the turns in scope
	// are in. Every write into a room passes here (or, a relay claim, through
	// settleDiscussions itself).
	if err := settleDiscussions(ctx, tx, now, fx, sc.room, turns); err != nil {
		return err
	}
	for _, t := range turns {
		if ev, reason, at, ok := lapse(t, now); ok {
			if _, err := moveTurn(ctx, tx, at, fx, t, ev, turnFacts{}, reason); err != nil {
				return err
			}
		}
	}
	return nil
}

// cancelQueued cancels the queued turns of a room: those of one seat, or of
// every seat when seat is "".
func cancelQueued(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, room, seat, reason string) error {
	turns, err := loadTurns(ctx, tx, qLiveByRoom, room)
	if err != nil {
		return err
	}
	for _, t := range turns {
		if seat == "" || t.Handle == seat {
			if _, err := moveTurn(ctx, tx, now, fx, t, evCancel, turnFacts{}, reason); err != nil {
				return err
			}
		}
	}
	return nil
}

// settleOwn applies a seat's own act (a post or a pass, ev) to the seat's live
// turns of the room.
func settleOwn(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, seat seatRow, room string, ev turnEvent) error {
	turns, err := loadTurns(ctx, tx, qLiveByRoomOf, room, seat.Handle)
	if err != nil {
		return err
	}
	for _, t := range turns {
		if _, err := moveTurn(ctx, tx, now, fx, t, ev, turnFacts{Wake: seat.WakeKind}, ""); err != nil {
			return err
		}
	}
	return nil
}
