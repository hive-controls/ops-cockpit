package rooms

import (
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestHotQueriesUseTheirIndexes holds each query a request makes on every call to
// the plan SQLite chooses (not to the clock): it must name the index made for it,
// and it must not scan the rooms_turns or rooms_messages table. A rewrite of a
// query, or of an index, that makes a request read the whole table fails here.
func TestHotQueriesUseTheirIndexes(t *testing.T) {
	e := newEnv(t)
	const unread = ` WHERE room_id = ? AND seq > ? AND author_kind <> 'system' AND author_handle <> ?`
	// The arguments of the queries with named ones.
	named := map[string][]any{"asks to a room's lead": append(leadArgs(e.clock.Now()), sql.Named("room", "x"))}
	for name, c := range map[string]struct {
		sql, index string
		args       int
	}{
		"live turns of every room":      {qLiveAll, "rooms_turns_live_", 0},
		"live turns of a room":          {qLiveByRoom, "rooms_turns_live_room", 1},
		"live turns of a seat in room":  {qLiveByRoomOf, "rooms_turns_live_room", 2},
		"live turns of a seat":          {qLiveBySeat, "rooms_turns_live_seat", 1},
		"the turns a detail shows":      {qShownByRoom, "rooms_turns_ended", 3},
		"live turns of a machine":       {qLiveByMachine, "rooms_turns_live_machine", 1},
		"failed turns of every room":    {qFailedAll, "rooms_turns_failed", 0},
		"failed turns of a room":        {qFailedByRoom, "rooms_turns_failed", 1},
		"newest ended turns of a room":  {qEndedByRoom, "rooms_turns_ended", 2},
		"a turn by id":                  {qTurnByID, "INTEGER PRIMARY KEY", 1},
		"a seat's unread page":          {`SELECT ` + msgCols + ` FROM rooms_messages` + unread + ` ORDER BY seq DESC LIMIT ?`, "sqlite_autoindex_rooms_messages", 4},
		"the count of the rest unread":  {`SELECT COUNT(*) FROM rooms_messages` + unread + ` AND seq < ?`, "rooms_messages_unread", 4},
		"the open asks of every room":   {`SELECT room_id, seq, handle FROM rooms_asks WHERE state = 'open' ORDER BY room_id, seq`, "rooms_asks_open", 0},
		"the messages after a cursor":   {`SELECT ` + msgCols + ` FROM rooms_messages WHERE room_id = ? AND seq > ? ORDER BY seq LIMIT ?`, "sqlite_autoindex_rooms_messages", 3},
		"a room's members by seat":      {`SELECT ` + memberCols + ` FROM rooms_members WHERE room_id = ? AND handle = ?`, "sqlite_autoindex_rooms_members", 2},
		"a seat's rooms (membership)":   {`SELECT room_id FROM rooms_members WHERE handle = ? AND left_at IS NULL`, "", 1},
		"turns of a seat in one room":   {`SELECT id FROM rooms_turns WHERE room_id = ? AND handle = ? AND id > ?`, "rooms_turns_room", 3},
		"a seat's one running turn":     {`SELECT id FROM rooms_turns WHERE handle = ? AND status = 'running'`, "rooms_turns_one_running", 1},
		"a room's one queued turn":      {`SELECT id FROM rooms_turns WHERE room_id = ? AND handle = ? AND status = 'queued'`, "rooms_turns_one_queued", 2},
		"the pending requests of seats": {`SELECT n FROM rooms_requests WHERE handle = ? ORDER BY n`, "rooms_requests_handle", 1},
		"pending invites that expired":  {settleInviteSQL[0], "rooms_invites_pending_age", 1},
		"open invites that expired":     {settleInviteSQL[1], "rooms_invites_open_age", 1},
		"starts with no result in time": {settleInviteSQL[2], "rooms_invites_starting_age", 2},
		"asks to a room's lead":         {settleAsksSQL, "rooms_asks_to", 0},
		"asks with an open forward":     {`SELECT a.seq FROM rooms_asks a WHERE a.room_id = ? AND a.state = 'open' AND ` + forwarded, "rooms_asks_forward", 1},
		"pending requests that expired": {expireRequestsSQL, "rooms_requests_pending_age", 2},
	} {
		args := make([]any, c.args)
		for i := range args {
			args[i] = "x"
			if c.args == 4 && i == 1 || c.args == 3 && i == 2 {
				args[i] = 1
			}
		}
		if a, ok := named[name]; ok {
			args = a
		}
		rows, err := e.db.Query(`EXPLAIN QUERY PLAN `+c.sql, args...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		all := strings.Join(plan, " | ")
		if c.index != "" && !strings.Contains(all, c.index) {
			t.Errorf("%s: the plan does not use %s: %s", name, c.index, all)
		}
		for _, d := range plan {
			if (strings.HasPrefix(d, "SCAN ") || strings.HasPrefix(d, "SCAN TABLE ")) && !strings.Contains(d, "USING") &&
				(strings.Contains(d, "rooms_turns") || strings.Contains(d, "rooms_messages") || strings.HasPrefix(d, "SCAN t") || strings.HasPrefix(d, "SCAN l")) {
				t.Errorf("%s: the plan scans a whole table: %s", name, all)
			}
		}
	}
}

// TestARunningTurnExpiresWhereverItIs: a seat's running turn that lapsed in one
// room is stored as failed before the seat's turn in another room is counted, so
// it does not keep that room's turn queued. Both rooms are published.
func TestARunningTurnExpiresWhereverItIs(t *testing.T) {
	e := newEnv(t)
	p, q := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	a, b := e.room(p, q), e.room(p, q)
	e.say(a, "@"+p+" start")
	e.readAs(p, a)
	if got := e.turnStatus(a, p); !slices.Equal(got, []string{"running"}) {
		t.Fatalf("room a: %v", got)
	}
	e.clock.Advance(21 * time.Minute)
	e.say(b, "@"+p+" now here")
	e.wakes.take()
	e.readAs(p, b)
	if got := e.turnStatus(b, p); !slices.Equal(got, []string{"running"}) {
		t.Fatalf("the turn in room b did not start while the lapsed one of room a was stored: %v", got)
	}
	if got := e.turnStatus(a, p); !slices.Equal(got, []string{"failed"}) {
		t.Fatalf("room a: the lapsed turn %v", got)
	}
	published := e.wakes.take()
	for _, room := range []string{a, b} {
		if !slices.Contains(published, cockpitapi.StreamEventRooms+":"+room) {
			t.Errorf("room %s was not published: %v", room, published)
		}
	}
}

// TestAQueuedTurnOfAnIdleSeatIsCancelled is the server rule that a seat that has
// not checked in for 24 hours has its queued turn cancelled: for a poll seat by its
// own checks, for a t3 seat by its machine's relay claims. The turn that lapsed is
// cancelled by the next write that touches the room, and a GET reports it so.
func TestAQueuedTurnOfAnIdleSeatIsCancelled(t *testing.T) {
	e := newEnv(t)
	pollSeat, t3Seat, other := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindT3), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(pollSeat, t3Seat, other)
	e.say(room, "@"+pollSeat+" @"+t3Seat+" please look")
	e.clock.Advance(23*time.Hour + 59*time.Minute)
	if got := e.turnStatus(room, pollSeat); !slices.Equal(got, []string{"queued"}) {
		t.Fatalf("a turn queued 23h59m ago: %v", got)
	}
	e.clock.Advance(2 * time.Minute)
	for _, s := range []string{pollSeat, t3Seat} {
		tu := turnsOf(e.detail(room), s)[0]
		if tu.Status != cockpitapi.TurnCancelled || tu.Reason != "the seat did not check in for 24 hours" {
			t.Fatalf("%s: the idle turn reads %+v", s, tu)
		}
	}
	if got := e.count(`SELECT COUNT(*) FROM rooms_turns WHERE status = 'queued'`); got != 2 {
		t.Fatalf("a GET stored the cancellation (%d queued)", got)
	}
	e.postOK(other, room, "any write")
	if got := e.count(`SELECT COUNT(*) FROM rooms_turns WHERE status = 'cancelled'`); got != 2 {
		t.Fatalf("the next write stored %d cancellations, want 2", got)
	}
	// The seat is free: a new mention queues a new turn.
	e.say(room, "@"+pollSeat+" again")
	if got := e.turnStatus(room, pollSeat); !slices.Equal(got, []string{"cancelled", "queued"}) {
		t.Fatalf("after a new mention: %v", got)
	}

	// A poll seat that checks in keeps its turn; so does a t3 seat whose machine claimed.
	e.clock.Advance(20 * time.Hour)
	e.readAs(pollSeat, room)
	e.sql(`INSERT INTO rooms_relays (machine_id, epoch, last_claim_at) VALUES ('machine-a', 'e1', ?)
		ON CONFLICT (machine_id) DO UPDATE SET last_claim_at = excluded.last_claim_at`, stamp(e.clock.Now()))
	e.say(room, "@"+t3Seat+" again")
	e.clock.Advance(23 * time.Hour)
	if got := e.turnStatus(room, t3Seat); got[len(got)-1] != "queued" {
		t.Fatalf("a t3 seat whose machine claimed 23h ago lost its turn: %v", got)
	}
	e.clock.Advance(2 * time.Hour)
	if got := e.turnStatus(room, t3Seat); got[len(got)-1] != "cancelled" {
		t.Fatalf("a t3 seat whose machine has not claimed for 25h kept its turn: %v", got)
	}
}

// TestUnknownMentionsGetOneCappedNote: the names that are no seat of the room are
// noted in the reply, at most maxUnknownNotes of them and one note for the rest,
// and they cost one membership query, not one per name.
func TestUnknownMentionsGetOneCappedNote(t *testing.T) {
	e := newEnv(t)
	a := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	var text strings.Builder
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&text, "@ghost%02d ", i)
	}
	res := e.postOK(a, room, text.String())
	if len(res.Notes) != maxUnknownNotes+1 || res.Notes[0] != "no seat @ghost00 in this room" || !strings.HasPrefix(res.Notes[maxUnknownNotes], "and 22 more names") {
		t.Fatalf("notes %q", res.Notes)
	}
}

// TestHandlesAndAliasesAreOneNamespace: an alias equal to another seat's handle is
// 409 (a mention of that name would be ambiguous), the holder of a handle may take
// it over with its own alias, and a free alias is kept.
func TestHandlesAndAliasesAreOneNamespace(t *testing.T) {
	e := newEnv(t)
	first := e.takeReq(cockpitapi.WakeKindPoll)
	first.Handle = "scout-one"
	mustStatus(t, e.take(e.tokA, first), 200)
	clash := e.takeReq(cockpitapi.WakeKindPoll)
	clash.Alias = "scout-one"
	refused(t, e.take(e.tokA, clash), http.StatusConflict)
	clash.Alias, clash.Handle = "", "scout-two"
	mustStatus(t, e.take(e.tokA, clash), 200)
	// A seat may name as its alias its own handle, and an alias another seat does
	// not hold as a handle.
	first.Alias = "scout-one"
	mustStatus(t, e.take(e.tokA, first), 200)
	// Another seat may not take a handle that is a seat's alias.
	third := e.takeReq(cockpitapi.WakeKindPoll)
	third.Handle = "scout-one"
	refused(t, e.take(e.tokA, third), http.StatusConflict)
}

// TestOwnerAddMemberStoresTheLapse: an add_member stores the lapse of the room's
// turns before it changes the room, like every other write into a room.
func TestOwnerAddMemberStoresTheLapse(t *testing.T) {
	e := newEnv(t)
	p, q := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(p)
	e.say(room, "@"+p+" go")
	e.readAs(p, room)
	e.clock.Advance(21 * time.Minute)
	mustStatus(t, e.owner(cockpitapi.RoomOwnerAddMember, cockpitapi.RoomOwnerRequest{Room: room, Seat: q}), 200)
	if got := e.count(`SELECT COUNT(*) FROM rooms_turns WHERE status = 'failed'`); got != 1 {
		t.Fatalf("add_member did not store the lapse (%d failed)", got)
	}
}

// TestRecentEndedTurnsAreTheNewestToHaveEnded: the detail shows the
// cockpitapi.RoomRecentTurns turns that ended most recently, by end time (not by
// id), besides every turn that has not ended.
func TestRecentEndedTurnsAreTheNewestToHaveEnded(t *testing.T) {
	e := newEnv(t)
	a := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	base := e.clock.Now()
	for i := 1; i <= cockpitapi.RoomRecentTurns+1; i++ {
		// Turn 1 ended last; the rest ended in id order before it.
		ended := base.Add(time.Duration(i) * time.Minute)
		if i == 1 {
			ended = base.Add(time.Hour)
		}
		e.sql(`INSERT INTO rooms_turns (room_id, handle, machine_id, trigger, status, requested_at, ended_at) VALUES (?, ?, 'machine-a', 'mention', 'silent', ?, ?)`,
			room, a, stamp(base), stamp(ended))
	}
	var ids []int64
	for _, tu := range e.detail(room).Turns {
		ids = append(ids, tu.ID)
	}
	if len(ids) != cockpitapi.RoomRecentTurns || !slices.Contains(ids, 1) || slices.Contains(ids, 2) {
		t.Fatalf("turns shown %v: turn 1 ended last and turn 2 first", ids)
	}
}

// TestAPeekPagesForwardLikeTheMessagesRoute: a peek (since_seq) returns the messages
// after the cursor oldest first, in pages, and moves no cursor.
func TestAPeekPagesForwardLikeTheMessagesRoute(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a, b)
	for i := 1; i <= 40; i++ {
		e.postOK(b, room, fmt.Sprintf("line %d", i))
	}
	before := e.count(`SELECT last_read_seq FROM rooms_members WHERE room_id = ? AND handle = ?`, room, a)
	zero := 0
	w := e.post(e.tokA, cockpitapi.RouteRoomsRead, cockpitapi.ReadRoomRequest{RoomTarget: target(room, a), SinceSeq: &zero})
	mustStatus(t, w, 200)
	res := decode[cockpitapi.ReadRoomResponse](t, w)
	if len(res.Messages) == 0 || res.Messages[0].Seq != 1 || res.Skipped != 0 || res.Messages[len(res.Messages)-1].Seq != len(res.Messages) {
		t.Fatalf("a peek from 0 returned %d messages from seq %d, skipped %d", len(res.Messages), res.Messages[0].Seq, res.Skipped)
	}
	if after := e.count(`SELECT last_read_seq FROM rooms_members WHERE room_id = ? AND handle = ?`, room, a); after != before {
		t.Fatalf("a peek moved the cursor from %d to %d", before, after)
	}
}
