package rooms

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// The owner's "@all" and "@here" (contract 1.8, rooms.all).

func queuedSeats(d cockpitapi.RoomDetailResponse) []string {
	var out []string
	for _, t := range d.Turns {
		if t.Status == cockpitapi.TurnQueued {
			out = append(out, t.Seat)
		}
	}
	slices.Sort(out)
	return out
}

func (e *env) message(room string, seq int) cockpitapi.RoomMessageRecord {
	e.t.Helper()
	for _, m := range e.transcript(room, "").Messages {
		if m.Seq == seq {
			return m
		}
	}
	e.t.Fatalf("no message %d in %s", seq, room)
	return cockpitapi.RoomMessageRecord{}
}

// TestTheOwnersAllWakesEveryMemberThatCanAnswer: the owner's @all queues a
// mention turn for every member that has not left, is not muted and has a session
// (a t3 seat's relay is told), spends no budget, writes one line that counts the
// turns and names the members with no session, and stores the handles it reached
// as the mentions, never "all".
func TestTheOwnersAllWakesEveryMemberThatCanAnswer(t *testing.T) {
	e := newEnv(t)
	poll, t3 := e.seatNamed("alpha"), e.seat(cockpitapi.WakeKindT3)
	muted, empty, gone := e.seatNamed("gamma"), e.seatNamed("delta"), e.seatNamed("epsilon")
	room := e.room(poll, t3, muted, empty, gone)
	e.ownerOK(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: muted, On: ptr(true)})
	e.ownerOK(cockpitapi.RoomOwnerRemoveMember, ownerReq{Room: room, Seat: gone})
	e.sql(`UPDATE rooms_seats SET wake_address = '', session_id = '' WHERE handle = ?`, empty)
	used := *e.detail(room).TurnsUsed
	lines := len(e.systemBodies(room))
	e.wakes.take()

	seq := e.say(room, "@all please report")
	d := e.detail(room)
	want := []string{poll, t3}
	slices.Sort(want)
	if got := queuedSeats(d); !slices.Equal(got, want) {
		t.Fatalf("@all queued %v, want %v", got, want)
	}
	for _, tu := range d.Turns {
		if tu.Trigger != cockpitapi.TurnTriggerMention || tu.TriggerSeq != seq {
			t.Errorf("turn %+v, want a mention turn of message %d", tu, seq)
		}
	}
	if *d.TurnsUsed != used {
		t.Errorf("@all spent budget: turns_used %d, want %d", *d.TurnsUsed, used)
	}
	sys := e.systemBodies(room)[lines:]
	if len(sys) != 1 || !strings.Contains(sys[0], "2") || !strings.Contains(sys[0], "@"+empty) || strings.Contains(sys[0], muted) || strings.Contains(sys[0], gone) {
		t.Errorf("@all wrote %q, want one line counting 2 turns and naming @%s only", sys, empty)
	}
	m := e.message(room, seq)
	if slices.Contains(m.Mentions, cockpitapi.AllMention) || !slices.Contains(m.Mentions, poll) || !slices.Contains(m.Mentions, t3) || slices.Contains(m.Mentions, muted) {
		t.Errorf("the message's mentions are %v, want the members reached (%v) only", m.Mentions, want)
	}
	if got := e.wakes.take(); !slices.Contains(got, cockpitapi.StreamEventRelay+":") {
		t.Errorf("wakes %v, want the relay told of the t3 seat's turn", got)
	}

	// A turn already queued folds the mention in; @here means the same.
	lines = len(e.systemBodies(room))
	e.say(room, "@here again")
	if got := queuedSeats(e.detail(room)); !slices.Equal(got, want) {
		t.Errorf("@here queued %v, want the same %v (folded)", got, want)
	}
	if n := e.count(`SELECT COUNT(*) FROM rooms_turns WHERE room_id = ?`, room); n != 2 {
		t.Errorf("%d turns, want 2: a queued turn folds the mention in", n)
	}
	if sys := e.systemBodies(room)[lines:]; len(sys) != 1 || !strings.Contains(sys[0], "2 already had a turn waiting") {
		t.Errorf("@here over queued turns wrote %q, want one line that says they were waiting", sys)
	}
}

// TestTheAllLineNamesTheWordTheOwnerTyped: the one system line says "@here" when
// the owner wrote @here, and "@all" when the text has @all, alone or with @here.
func TestTheAllLineNamesTheWordTheOwnerTyped(t *testing.T) {
	e := newEnv(t)
	a, b := e.seatNamed("alpha"), e.seatNamed("beta")
	for _, c := range []struct{ text, prefix string }{
		{"@here please report", "@here from the owner: waking 2 seats"},
		{"@all please report", "@all from the owner: waking 2 seats"},
		{"@here and @all please report", "@all from the owner: waking 2 seats"},
		{"@all and @here please report", "@all from the owner: waking 2 seats"},
	} {
		room := e.room(a, b)
		lines := len(e.systemBodies(room))
		e.say(room, c.text)
		if sys := e.systemBodies(room)[lines:]; len(sys) != 1 || !strings.HasPrefix(sys[0], c.prefix) {
			t.Errorf("%q wrote %q, want one line starting %q", c.text, sys, c.prefix)
		}
	}
}

// TestTheOwnersAllIsNotBoundByMentionsOrPausedRooms: RoomMaxMentions does not
// apply (RoomMaxMembers bounds it), a paused room starts nothing and writes no
// line, and the message's other mentions add only the lines they make today.
func TestTheOwnersAllIsNotBoundByMentionsOrPausedRooms(t *testing.T) {
	e := newEnv(t)
	var seats []string
	for i := 0; i < cockpitapi.RoomMaxMentions+3; i++ {
		seats = append(seats, e.seat(cockpitapi.WakeKindPoll))
	}
	room := e.room(seats...)
	e.say(room, "@all everyone")
	if got := len(queuedSeats(e.detail(room))); got != len(seats) {
		t.Errorf("@all in a room of %d queued %d", len(seats), got)
	}

	paused := e.room(seats[:3]...)
	e.ownerOK(cockpitapi.RoomOwnerPause, ownerReq{Room: paused, On: ptr(true)})
	lines := len(e.systemBodies(paused))
	e.say(paused, "@all while paused")
	if got := queuedSeats(e.detail(paused)); len(got) != 0 {
		t.Errorf("@all in a paused room queued %v", got)
	}
	if n := len(e.systemBodies(paused)); n != lines {
		t.Errorf("@all in a paused room wrote %d line(s)", n-lines)
	}

	// "@all @a @c": a is reached by @all and adds nothing; muted c keeps its line.
	a, c := seats[0], seats[1]
	mixed := e.room(a, c)
	e.ownerOK(cockpitapi.RoomOwnerMute, ownerReq{Room: mixed, Seat: c, On: ptr(true)})
	lines = len(e.systemBodies(mixed))
	e.say(mixed, fmt.Sprintf("@all @%s @%s look", a, c))
	sys := e.systemBodies(mixed)[lines:]
	if len(sys) != 2 || !strings.Contains(sys[1], "@"+c+" was not woken") {
		t.Errorf("\"@all @a @muted\" wrote %q, want the @all line and the muted seat's line", sys)
	}
	if got := queuedSeats(e.detail(mixed)); !slices.Equal(got, []string{a}) {
		t.Errorf("queued %v, want %s once", got, a)
	}
}

// TestASeatsAllWakesNoOne: a seat's @all or @here starts no turn by it and is not
// refused; its other mentions work as before (and spend budget), and its reply
// carries one note that only the owner can use it.
func TestASeatsAllWakesNoOne(t *testing.T) {
	e := newEnv(t)
	a, b, c := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a, b, c)
	resp := e.postOK(a, room, "@all @here @"+b+" have a look")
	if got := queuedSeats(e.detail(room)); !slices.Equal(got, []string{b}) {
		t.Errorf("a seat's \"@all @b\" queued %v, want b only", got)
	}
	if len(resp.Notes) != 1 || resp.Notes[0] != allNote {
		t.Errorf("notes %q, want the one note about @all", resp.Notes)
	}
	if *e.detail(room).TurnsUsed != 1 {
		t.Errorf("turns_used %d, want 1 (b's turn only)", *e.detail(room).TurnsUsed)
	}
}

// TestOnlyTheOwnerTiersSendOrSetAnAlias: the machine and read tiers (and a
// machine-bound token) cannot send the owner's @all or set an alias: 403 and
// nothing stored. A seat's own @all is the seat route, which wakes no one (above).
func TestOnlyTheOwnerTiersSendOrSetAnAlias(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a, b)
	for _, tok := range []string{e.creds.read, e.creds.mach, e.tokA} {
		for action, req := range map[string]ownerReq{
			cockpitapi.RoomOwnerSend:     {Room: room, ID: e.uniq("x"), Text: "@all wake up"},
			cockpitapi.RoomOwnerSetAlias: {Seat: a, Alias: "shown"},
		} {
			before := e.dump()
			refused(t, e.post(tok, cockpitapi.RouteRoomsOwner+"/"+action, req), http.StatusForbidden)
			if e.dump() != before {
				t.Errorf("%s refused but stored something", action)
			}
		}
	}
	// A person signed in to the Cockpit is the owner.
	w := e.asPerson(cockpitapi.RoomOwnerSend, ownerReq{Room: room, ID: e.uniq("x"), Text: "@all from the browser"})
	mustStatus(t, w, http.StatusOK)
	if got := queuedSeats(e.detail(room)); len(got) != 2 {
		t.Errorf("a person's @all queued %v, want both seats", got)
	}
	mustStatus(t, e.asPerson(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: a, Alias: "shown"}), http.StatusOK)
}
