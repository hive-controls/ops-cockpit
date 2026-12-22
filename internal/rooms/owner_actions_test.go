package rooms

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

type ownerReq = cockpitapi.RoomOwnerRequest

func flag(b bool) *bool { return &b }

func (e *env) ownerOK(action string, req ownerReq) cockpitapi.RoomOwnerResponse {
	e.t.Helper()
	w := e.owner(action, req)
	mustStatus(e.t, w, http.StatusOK)
	return decode[cockpitapi.RoomOwnerResponse](e.t, w)
}

func (e *env) ownerRefused(action string, req ownerReq, status int) {
	e.t.Helper()
	before := e.dump()
	refused(e.t, e.owner(action, req), status)
	if e.dump() != before {
		e.t.Errorf("%s refused with %d but stored something", action, status)
	}
}

// ownerRepeat does the action twice and checks the second answer is 200 and changes nothing.
func (e *env) ownerRepeat(action string, req ownerReq) {
	e.t.Helper()
	e.ownerOK(action, req)
	before := e.dump()
	e.ownerOK(action, req)
	if e.dump() != before {
		e.t.Errorf("a repeated %s changed something", action)
	}
}

func (e *env) roomStatus(room string) string {
	e.t.Helper()
	return e.detail(room).Room.Status
}

func TestOwnerRemoveMember(t *testing.T) {
	e := newEnv(t)
	p, q := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(p, q)
	e.say(room, "@"+p+" go")
	e.readAs(p, room) // running
	e.say(room, "@"+p+" and then")
	e.say(room, "@"+q+" you too") // queued
	e.ownerRepeat(cockpitapi.RoomOwnerRemoveMember, ownerReq{Room: room, Seat: p})
	e.ownerOK(cockpitapi.RoomOwnerRemoveMember, ownerReq{Room: room, Seat: q})
	if got := e.turnStatus(room, p); !slices.Equal(got, []string{"silent", "cancelled"}) {
		t.Fatalf("turns of the removed seat: %v (a running turn ends, here silent, a queued one is cancelled)", got)
	}
	if got := e.turnStatus(room, q); !slices.Equal(got, []string{"cancelled"}) {
		t.Fatalf("queued turn of q: %v", got)
	}
	refused(t, e.postAs(p, room, "still here?"), http.StatusForbidden)
	refused(t, e.post(e.tokA, cockpitapi.RouteRoomsJoin, target(room, p)), http.StatusForbidden)
	if _, ok := memberOf(e.detail(room), p); ok {
		t.Fatal("a removed seat is listed as a member")
	}
	// Only the owner can add it back; a seat that left by itself is marked removed too.
	e.ownerOK(cockpitapi.RoomOwnerAddMember, ownerReq{Room: room, Seat: p})
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsLeave, target(room, p)), 200)
	e.ownerOK(cockpitapi.RoomOwnerRemoveMember, ownerReq{Room: room, Seat: p})
	refused(t, e.post(e.tokA, cockpitapi.RouteRoomsJoin, target(room, p)), http.StatusForbidden)
	// Refusals.
	other := e.seat(cockpitapi.WakeKindPoll)
	e.ownerRefused(cockpitapi.RoomOwnerRemoveMember, ownerReq{Room: room, Seat: other}, 404)
	e.ownerRefused(cockpitapi.RoomOwnerRemoveMember, ownerReq{Room: room, Seat: "nobody"}, 404)
	e.ownerRefused(cockpitapi.RoomOwnerRemoveMember, ownerReq{Room: "nope", Seat: p}, 404)
	e.ownerRefused(cockpitapi.RoomOwnerRemoveMember, ownerReq{Room: room}, 400)
}

func TestOwnerForceTurn(t *testing.T) {
	e := newEnv(t)
	t3Seat, poll := e.seat(cockpitapi.WakeKindT3), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(t3Seat, poll)
	e.ownerOK(cockpitapi.RoomOwnerSetBudget, ownerReq{Room: room, Budget: new(int)}) // a budget of 0 spends nothing it has
	e.wakes.take()
	r := e.ownerOK(cockpitapi.RoomOwnerForceTurn, ownerReq{Room: room, Seat: t3Seat})
	if r.TurnID == 0 || r.Room != room {
		t.Fatalf("%+v", r)
	}
	if got := e.wakes.take(); !slices.Contains(got, "rooms:"+room) || !slices.Contains(got, "relay:") {
		t.Fatalf("events %v", got)
	}
	if d := e.detail(room); *d.TurnsUsed != 0 || d.Turns[0].Trigger != cockpitapi.TurnTriggerOwner {
		t.Fatalf("a forced turn spent budget or is not the owner's: used %d, %+v", *d.TurnsUsed, d.Turns)
	}
	if _, ok := handed(e.claim("e1"), room, t3Seat); !ok {
		t.Fatal("the relay was not given the forced turn")
	}
	// The poll seat's forced turn waits for its read.
	e.ownerOK(cockpitapi.RoomOwnerForceTurn, ownerReq{Room: room, Seat: poll})
	e.ownerRefused(cockpitapi.RoomOwnerForceTurn, ownerReq{Room: room, Seat: poll}, 409) // it has one
	e.ownerRefused(cockpitapi.RoomOwnerForceTurn, ownerReq{Room: room, Seat: t3Seat}, 409)
	// Refusals leave nothing, not even a transcript line.
	other := e.seat(cockpitapi.WakeKindPoll)
	e.ownerRefused(cockpitapi.RoomOwnerForceTurn, ownerReq{Room: room, Seat: other}, 409) // not in the room
	e.ownerRefused(cockpitapi.RoomOwnerForceTurn, ownerReq{Room: room, Seat: "nobody"}, 404)
	e.ownerRefused(cockpitapi.RoomOwnerForceTurn, ownerReq{Room: "nope", Seat: poll}, 404)
	muted := e.seat(cockpitapi.WakeKindPoll)
	e.ownerOK(cockpitapi.RoomOwnerAddMember, ownerReq{Room: room, Seat: muted})
	e.ownerOK(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: muted, On: flag(true)})
	e.ownerRefused(cockpitapi.RoomOwnerForceTurn, ownerReq{Room: room, Seat: muted}, 409)
	e.sql(`UPDATE rooms_seats SET wake_address = '', session_id = '' WHERE handle = ?`, muted)
	e.ownerOK(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: muted, On: flag(false)})
	e.ownerRefused(cockpitapi.RoomOwnerForceTurn, ownerReq{Room: room, Seat: muted}, 409) // no session
	e.ownerOK(cockpitapi.RoomOwnerPause, ownerReq{Room: room, On: flag(true)})
	e.ownerRefused(cockpitapi.RoomOwnerForceTurn, ownerReq{Room: room, Seat: other}, 409)
	// A running turn is a turn too.
	e2 := newEnv(t)
	s := e2.seat(cockpitapi.WakeKindPoll)
	r2 := e2.room(s)
	e2.say(r2, "@"+s+" go")
	e2.readAs(s, r2)
	e2.ownerRefused(cockpitapi.RoomOwnerForceTurn, ownerReq{Room: r2, Seat: s}, 409)
}

// TestAForcedTurnIsNotSkippedForWantOfUnreadMessages: a turn the owner forced starts
// when the seat's relay claims it (t3) or the seat reads (poll) even with nothing unread.
func TestAForcedTurnIsNotSkippedForWantOfUnreadMessages(t *testing.T) {
	e := newEnv(t)
	t3Seat, poll := e.seat(cockpitapi.WakeKindT3), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(t3Seat, poll)
	e.ownerOK(cockpitapi.RoomOwnerForceTurn, ownerReq{Room: room, Seat: t3Seat})
	e.ownerOK(cockpitapi.RoomOwnerForceTurn, ownerReq{Room: room, Seat: poll})
	tu, ok := handed(e.claim("e1"), room, t3Seat)
	if !ok {
		t.Fatal("the relay was not given a forced turn with nothing unread")
	}
	// The relay is told the owner forced it, and the wake text does not offer to pass.
	if tu.Trigger != cockpitapi.TurnTriggerOwner || strings.Contains(tu.Prompt, "pass") || !strings.Contains(tu.Prompt, "owner asked") {
		t.Fatalf("a forced turn is handed out as %+v", tu)
	}
	if st, _ := e.last(room, t3Seat); st != cockpitapi.TurnRunning {
		t.Fatalf("t3: %s", st)
	}
	r := e.readAs(poll, room)
	if len(r.Messages) != 0 || r.TurnTrigger != cockpitapi.TurnTriggerOwner {
		t.Fatalf("%+v", r)
	}
	if st, _ := e.last(room, poll); st != cockpitapi.TurnRunning {
		t.Fatalf("poll: %s", st)
	}
}

// TestAMentionTurnReportsItsTriggerToo: a turn a mention started is handed out as such
// (a t3 claim) and reported by the read that starts it (a poll seat); a read that starts
// no turn reports none; the wake text of a mention offers to pass.
func TestAMentionTurnReportsItsTriggerToo(t *testing.T) {
	e := newEnv(t)
	t3Seat, poll := e.seat(cockpitapi.WakeKindT3), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(t3Seat, poll)
	if r := e.readAs(poll, room); r.TurnTrigger != "" {
		t.Fatalf("a read that started no turn reported %q", r.TurnTrigger)
	}
	e.say(room, "@"+t3Seat+" @"+poll+" go")
	tu, ok := handed(e.claim("e1"), room, t3Seat)
	if !ok || tu.Trigger != cockpitapi.TurnTriggerMention || !strings.Contains(tu.Prompt, "otherwise pass") {
		t.Fatalf("a mention turn is handed out as %+v", tu)
	}
	if r := e.readAs(poll, room); r.TurnTrigger != cockpitapi.TurnTriggerMention {
		t.Fatalf("the read reported %q", r.TurnTrigger)
	}
	if r := e.readAs(poll, room); r.TurnTrigger != "" {
		t.Fatalf("a second read, with no turn waiting, reported %q", r.TurnTrigger)
	}
}

func TestOwnerPause(t *testing.T) {
	e := newEnv(t)
	p, q := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(p, q)
	e.say(room, "@"+p+" go")
	e.readAs(p, room) // running: pausing lets it go on
	e.say(room, "@"+q+" queued")
	e.wakes.take()
	e.ownerRepeat(cockpitapi.RoomOwnerPause, ownerReq{Room: room, On: flag(true)})
	if got := e.roomStatus(room); got != cockpitapi.RoomStatusPaused {
		t.Fatalf("status %q", got)
	}
	if got := e.turnStatus(room, q); !slices.Equal(got, []string{"cancelled"}) {
		t.Fatalf("a queued turn of a paused room: %v", got)
	}
	if got := e.turnStatus(room, p); !slices.Equal(got, []string{"running"}) {
		t.Fatalf("the running turn of a paused room: %v", got)
	}
	// A paused room records and starts nothing; resuming starts nothing either.
	e.say(room, "@"+q+" nobody wakes")
	if got := e.turnStatus(room, q); !slices.Equal(got, []string{"cancelled"}) {
		t.Fatalf("%v", got)
	}
	e.ownerRepeat(cockpitapi.RoomOwnerPause, ownerReq{Room: room, On: flag(false)})
	if got := e.turnStatus(room, q); !slices.Equal(got, []string{"cancelled"}) || e.roomStatus(room) != cockpitapi.RoomStatusOpen {
		t.Fatalf("after resuming: %v %q", got, e.roomStatus(room))
	}
	e.ownerRefused(cockpitapi.RoomOwnerPause, ownerReq{Room: room}, 400)
	e.ownerRefused(cockpitapi.RoomOwnerPause, ownerReq{On: flag(true)}, 400)
	e.ownerRefused(cockpitapi.RoomOwnerPause, ownerReq{Room: "nope", On: flag(true)}, 404)
	e.ownerOK(cockpitapi.RoomOwnerClose, ownerReq{Room: room})
	e.ownerRefused(cockpitapi.RoomOwnerPause, ownerReq{Room: room, On: flag(true)}, 409)
	e.ownerRefused(cockpitapi.RoomOwnerPause, ownerReq{Room: room, On: flag(false)}, 409)
}

func TestOwnerClose(t *testing.T) {
	e := newEnv(t)
	p, q := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindT3)
	room := e.room(p, q)
	e.say(room, "@"+p+" go")
	e.readAs(p, room)
	e.say(room, "@"+q+" waiting")
	e.postOK(p, room, "an answer before the close")
	e.ownerRepeat(cockpitapi.RoomOwnerClose, ownerReq{Room: room})
	if got := e.roomStatus(room); got != cockpitapi.RoomStatusClosed {
		t.Fatalf("status %q", got)
	}
	if got := e.turnStatus(room, q); !slices.Equal(got, []string{"cancelled"}) {
		t.Fatalf("queued: %v", got)
	}
	refused(t, e.postAs(p, room, "late"), http.StatusConflict)
	if n := len(e.transcript(room, "").Messages); n < 3 {
		t.Fatalf("a closed room's transcript has %d messages", n)
	}
	// A closed room takes nothing more, except what only clears what waits.
	for action, req := range map[string]ownerReq{
		cockpitapi.RoomOwnerAddMember:    {Room: room, Seat: p},
		cockpitapi.RoomOwnerRemoveMember: {Room: room, Seat: p},
		cockpitapi.RoomOwnerForceTurn:    {Room: room, Seat: p},
		cockpitapi.RoomOwnerMute:         {Room: room, Seat: p, On: flag(true)},
		cockpitapi.RoomOwnerSetBudget:    {Room: room, Budget: new(int)},
		cockpitapi.RoomOwnerSend:         {Room: room, Text: "x", ID: "late-1"},
	} {
		e.ownerRefused(action, req, 409)
	}
	// A running turn ends (silent when the seat posted nothing) when the room closes.
	e2 := newEnv(t)
	s := e2.seat(cockpitapi.WakeKindPoll)
	r2 := e2.room(s)
	e2.say(r2, "@"+s+" go")
	e2.readAs(s, r2)
	e2.ownerOK(cockpitapi.RoomOwnerClose, ownerReq{Room: r2})
	if got := e2.turnStatus(r2, s); !slices.Equal(got, []string{"silent"}) {
		t.Fatalf("running turn of a closed room: %v", got)
	}
}

func TestOwnerMute(t *testing.T) {
	e := newEnv(t)
	p, q := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(p, q)
	e.say(room, "@"+p+" go")
	e.ownerRepeat(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: p, On: flag(true)})
	if got := e.turnStatus(room, p); !slices.Equal(got, []string{"cancelled"}) {
		t.Fatalf("a muted seat's queued turn: %v", got)
	}
	refused(t, e.postAs(p, room, "muted"), http.StatusForbidden)
	if m, _ := memberOf(e.detail(room), p); m.State != cockpitapi.SeatStateMuted {
		t.Fatalf("state %q", m.State)
	}
	e.say(room, "@"+p+" nothing")
	if got := e.turnStatus(room, p); !slices.Equal(got, []string{"cancelled"}) {
		t.Fatalf("a muted seat got a turn: %v", got)
	}
	e.ownerRepeat(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: p, On: flag(false)})
	e.postOK(p, room, "unmuted")
	e.ownerRefused(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: p}, 400)
	e.ownerRefused(cockpitapi.RoomOwnerMute, ownerReq{Room: room, On: flag(true)}, 400)
	outsider := e.seat(cockpitapi.WakeKindPoll)
	e.ownerRefused(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: outsider, On: flag(true)}, 404)
	e.ownerRefused(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: "nobody", On: flag(true)}, 404)
	_ = q
}

func TestOwnerSetBudget(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a, b)
	two := 2
	e.ownerOK(cockpitapi.RoomOwnerSetBudget, ownerReq{Room: room, Budget: &two})
	e.say(room, "@"+a+" start")
	for i := 0; i < 3; i++ { // the second post's mention is refused: the budget of 2 is spent
		e.readAs(a, room)
		e.postOK(a, room, "@"+b+" please")
		e.readAs(b, room)
		e.postOK(b, room, "@"+a+" please")
	}
	d := e.detail(room)
	if *d.TurnBudget != 2 || *d.TurnsUsed != 2 || d.Room.State != cockpitapi.RoomStateWaiting {
		t.Fatalf("budget %d used %d state %q", *d.TurnBudget, *d.TurnsUsed, d.Room.State)
	}
	three := 3
	e.ownerRepeat(cockpitapi.RoomOwnerSetBudget, ownerReq{Room: room, Budget: &three})
	d = e.detail(room)
	if *d.TurnBudget != 3 || *d.TurnsUsed != 0 || d.Room.State == cockpitapi.RoomStateWaiting {
		t.Fatalf("after set_budget: budget %d used %d state %q (prompts %+v)", *d.TurnBudget, *d.TurnsUsed, d.Room.State, d.Prompts)
	}
	thirty := 30 // contract 1.7 raised the most to 30
	e.ownerRepeat(cockpitapi.RoomOwnerSetBudget, ownerReq{Room: room, Budget: &thirty})
	if d = e.detail(room); *d.TurnBudget != 30 {
		t.Fatalf("budget %d after set_budget 30", *d.TurnBudget)
	}
	for _, bad := range []int{-1, 31} {
		bad := bad
		e.ownerRefused(cockpitapi.RoomOwnerSetBudget, ownerReq{Room: room, Budget: &bad}, 400)
	}
	e.ownerRefused(cockpitapi.RoomOwnerSetBudget, ownerReq{Room: room}, 400)
	e.ownerRefused(cockpitapi.RoomOwnerSetBudget, ownerReq{Room: "nope", Budget: &two}, 404)
}

func TestOwnerDismiss(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindT3)
	room, other := e.room(a, b), e.room(b)
	ask := e.postOK(a, room, "@owner may I?").Seq
	e.say(room, "@"+b+" go")
	tid := idOf(t, e.claim("e1")[0])
	e.done(tid, false, "it broke")
	d := e.detail(room)
	if len(d.Prompts) != 2 || d.Room.State != cockpitapi.RoomStateWaiting {
		t.Fatalf("prompts %+v", d.Prompts)
	}
	// What the list says waits.
	list := decode[cockpitapi.RoomListResponse](t, e.get(e.creds.read, cockpitapi.RouteRooms))
	var summary cockpitapi.RoomSummary
	for _, r := range list.Rooms {
		if r.ID == room {
			summary = r
		}
	}
	if want := "@" + a + " asked you (#" + strconv.Itoa(ask) + ") and 1 more"; summary.WaitingReason != want {
		t.Fatalf("waiting_reason %q, want %q", summary.WaitingReason, want)
	}
	e.ownerRepeat(cockpitapi.RoomOwnerDismiss, ownerReq{Room: room, Seq: ask})
	e.ownerRepeat(cockpitapi.RoomOwnerDismiss, ownerReq{Room: room, TurnID: tid})
	if d := e.detail(room); len(d.Prompts) != 0 || d.Room.State == cockpitapi.RoomStateWaiting {
		t.Fatalf("after dismissing: %+v %q", d.Prompts, d.Room.State)
	}
	if m, _ := memberOf(e.detail(room), b); m.State == cockpitapi.SeatStateUnreachable {
		t.Fatalf("a dismissed failure still shows the seat unreachable")
	}
	// Refusals: exactly one of the two, the room's own, an ask that exists, a turn that failed.
	e.ownerRefused(cockpitapi.RoomOwnerDismiss, ownerReq{Room: room}, 400)
	e.ownerRefused(cockpitapi.RoomOwnerDismiss, ownerReq{Room: room, Seq: ask, TurnID: tid}, 400)
	e.ownerRefused(cockpitapi.RoomOwnerDismiss, ownerReq{Seq: ask}, 400)
	e.ownerRefused(cockpitapi.RoomOwnerDismiss, ownerReq{Room: room, Seq: 999}, 404)
	e.ownerRefused(cockpitapi.RoomOwnerDismiss, ownerReq{Room: room, TurnID: 999}, 404)
	e.ownerRefused(cockpitapi.RoomOwnerDismiss, ownerReq{Room: other, TurnID: tid}, 404) // another room's turn
	e.say(room, "@"+b+" again")
	live := int64(e.count(`SELECT MAX(id) FROM rooms_turns`))
	e.ownerRefused(cockpitapi.RoomOwnerDismiss, ownerReq{Room: room, TurnID: live}, 409) // not failed
	second := e.postOK(a, room, "@owner and now?").Seq
	e.say(room, "@"+a+" yes")
	e.ownerRefused(cockpitapi.RoomOwnerDismiss, ownerReq{Room: room, Seq: second}, 409) // answered
}

func TestOwnerDeleteSeat(t *testing.T) {
	e := newEnv(t)
	gone, keep := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindT3)
	a, b := e.room(gone, keep), e.room(gone)
	e.postOK(gone, a, "@owner a question")
	e.postOK(gone, a, "a remark that stays")
	e.say(a, "@"+gone+" wake")
	e.say(b, "@"+gone+" wake too")
	e.readAs(gone, a) // running in a
	e.ownerRefused(cockpitapi.RoomOwnerDeleteSeat, ownerReq{Seat: gone}, 409)
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsPass, target(a, gone)), 200)
	e.wakes.take()
	e.ownerOK(cockpitapi.RoomOwnerDeleteSeat, ownerReq{Seat: gone})
	if got := e.wakes.take(); !slices.Contains(got, "rooms:"+a) || !slices.Contains(got, "rooms:"+b) {
		t.Fatalf("events %v", got)
	}
	if e.count(`SELECT COUNT(*) FROM rooms_seats WHERE handle = ?`, gone) != 0 || e.count(`SELECT COUNT(*) FROM rooms_members WHERE handle = ?`, gone) != 0 {
		t.Fatal("the seat or its memberships remain")
	}
	if got := e.turnStatus(b, gone); !slices.Equal(got, []string{"cancelled"}) {
		t.Fatalf("a queued turn of a deleted seat: %v", got)
	}
	// History stays, as text; nothing waits on a seat that is gone.
	var texts []string
	for _, m := range e.transcript(a, "").Messages {
		if m.Author == gone {
			texts = append(texts, m.Text)
		}
	}
	if len(texts) != 2 {
		t.Fatalf("messages of the deleted seat: %q", texts)
	}
	if d := e.detail(a); len(d.Prompts) != 0 {
		t.Fatalf("prompts %+v wait on a deleted seat", d.Prompts)
	}
	// The repeat is 404 (the contract: no such seat); its session may take a new seat.
	e.ownerRefused(cockpitapi.RoomOwnerDeleteSeat, ownerReq{Seat: gone}, 404)
	e.ownerRefused(cockpitapi.RoomOwnerDeleteSeat, ownerReq{}, 400)
	e.ownerRefused(cockpitapi.RoomOwnerRemoveMember, ownerReq{Room: a, Seat: gone}, 404)
	e.ownerRefused(cockpitapi.RoomOwnerAddMember, ownerReq{Room: a, Seat: gone}, 404)
	// A failed turn of the seat does not keep a room waiting.
	e.say(a, "@"+keep+" go")
	e.done(idOf(t, e.claim("e1")[0]), false, "broken")
	if d := e.detail(a); d.Room.State != cockpitapi.RoomStateWaiting {
		t.Fatalf("state %q", d.Room.State)
	}
	e.ownerOK(cockpitapi.RoomOwnerDeleteSeat, ownerReq{Seat: keep})
	if d := e.detail(a); d.Room.State == cockpitapi.RoomStateWaiting {
		t.Fatalf("a room waits on a failure of a deleted seat: %+v", d.Prompts)
	}
}

func TestOwnerRequests(t *testing.T) {
	e := newEnv(t)
	a, b, c := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	listed := e.ownerOK(cockpitapi.RoomOwnerCreate, ownerReq{Name: "listed room", Listed: true}).Room
	ask := func(seat string, p cockpitapi.RequestRoomPayload) string {
		p.RoomTarget = target(p.Room, seat)
		w := e.act(cockpitapi.RouteRoomsRequest, p)
		mustStatus(t, w, 200)
		return decode[cockpitapi.RequestRoomResponse](t, w).Request.ID
	}
	join := ask(a, cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: cockpitapi.RoomTarget{Room: listed}})
	create := ask(b, cockpitapi.RequestRoomPayload{Kind: "create", Name: "made by request", Purpose: "p", Members: []string{c, a}})
	deny := ask(c, cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: cockpitapi.RoomTarget{Room: listed}})

	r := e.ownerOK(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: join})
	if r.Room != listed || r.Request == nil || r.Request.Status != "approved" || r.Request.ResultRoom != listed {
		t.Fatalf("%+v", r)
	}
	if _, ok := memberOf(e.detail(listed), a); !ok {
		t.Fatal("an approved join did not add the seat")
	}
	r = e.ownerOK(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: create})
	if r.Room != "made-by-request" || r.Request.Status != "approved" {
		t.Fatalf("%+v", r)
	}
	made := e.detail(r.Room)
	for _, s := range []string{a, b, c} {
		if _, ok := memberOf(made, s); !ok {
			t.Errorf("seat %s is not in the room made by an approved create", s)
		}
	}
	r = e.ownerOK(cockpitapi.RoomOwnerDenyRequest, ownerReq{Request: deny, Reason: "not now"})
	if r.Request.Status != "denied" || r.Request.Reason != "not now" {
		t.Fatalf("%+v", r)
	}
	if _, ok := memberOf(e.detail(listed), c); ok {
		t.Fatal("a denied join added the seat")
	}
	// A decided request is 409 whichever way it is decided again; unknown is 404, malformed 400.
	for _, id := range []string{join, create, deny} {
		e.ownerRefused(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: id}, 409)
		e.ownerRefused(cockpitapi.RoomOwnerDenyRequest, ownerReq{Request: id}, 409)
	}
	e.ownerRefused(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: "rq-999"}, 404)
	e.ownerRefused(cockpitapi.RoomOwnerDenyRequest, ownerReq{Request: "rq-999"}, 404)
	for _, bad := range []string{"", "999", "rq-", "rq-x", "RQ-1", "rq-1 "} {
		e.ownerRefused(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: bad}, 400)
	}
	e.ownerRefused(cockpitapi.RoomOwnerDenyRequest, ownerReq{Request: "rq-1", Reason: strings.Repeat("r", cockpitapi.RoomMaxNoteBytes+1)}, 413)

	// A join to a room that closed meanwhile stays pending (409); an old request is expired.
	d := e.seat(cockpitapi.WakeKindPoll)
	late := ask(d, cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: cockpitapi.RoomTarget{Room: listed}})
	e.ownerOK(cockpitapi.RoomOwnerClose, ownerReq{Room: listed})
	e.ownerRefused(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: late}, 409)
	if got := e.count(`SELECT COUNT(*) FROM rooms_requests WHERE status = 'pending'`); got != 1 {
		t.Fatalf("%d pending requests", got)
	}
	e.clock.Advance(25 * time.Hour)
	e.ownerRefused(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: late}, 409)
	// A create whose name is taken stays pending, and the owner may deny it.
	f := e.seat(cockpitapi.WakeKindPoll)
	same := ask(f, cockpitapi.RequestRoomPayload{Kind: "create", Name: "Made By Request"})
	e.ownerRefused(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: same}, 409)
	e.ownerOK(cockpitapi.RoomOwnerDenyRequest, ownerReq{Request: same})
	// A seat that is deleted has its pending requests denied.
	g := e.seat(cockpitapi.WakeKindPoll)
	open := e.ownerOK(cockpitapi.RoomOwnerCreate, ownerReq{Name: "another listed", Listed: true}).Room
	orphan := ask(g, cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: cockpitapi.RoomTarget{Room: open}})
	e.ownerOK(cockpitapi.RoomOwnerDeleteSeat, ownerReq{Seat: g})
	e.ownerRefused(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: orphan}, 409)
}

// TestEveryOwnerActionIsAdminOrHuman: no action answers a caller that is neither, and
// none stores anything for one.
func TestEveryOwnerActionIsAdminOrHuman(t *testing.T) {
	e := newEnv(t)
	seat := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(seat)
	cookie := e.humanCookie()
	before := e.dump()
	one := 1
	body := ownerReq{Room: room, Seat: seat, On: flag(true), Budget: &one, ID: "x", Text: "x", Name: "a name", Request: "rq-1", Seq: 1}
	for action := range ownerActions {
		path := cockpitapi.RouteRoomsOwner + "/" + action
		for name, c := range map[string]struct {
			call call
			want int
		}{
			"no credential":      {call{}, 401},
			"a wrong credential": {call{bearer: randSecret(t)}, 401},
			"the read tier":      {call{bearer: e.creds.read}, 403},
			"a machine token":    {call{bearer: e.tokA}, 403},
			"the shared machine": {call{bearer: e.creds.mach}, 403},
			"a human, no Origin": {call{cookie: cookie}, 403},
			"a human, foreign":   {call{cookie: cookie, origin: "https://elsewhere.example"}, 403},
		} {
			c.call.method, c.call.path, c.call.body = "POST", path, body
			if w := e.do(c.call); w.Code != c.want {
				t.Errorf("%s as %s: %d, want %d", action, name, w.Code, c.want)
			} else {
				errorBody(t, w)
			}
		}
	}
	if e.dump() != before {
		t.Fatal("a refused owner action stored something")
	}
	// The admin tier and a human with the Origin reach every action (whatever it answers, it is
	// not 401, 403 or 404 for the action itself).
	for action := range ownerActions {
		path := cockpitapi.RouteRoomsOwner + "/" + action
		for name, c := range map[string]call{"admin": {bearer: e.creds.admin}, "human": {cookie: cookie, origin: testOrigin}} {
			c.method, c.path, c.body = "POST", path, ownerReq{}
			if w := e.do(c); w.Code == 401 || w.Code == 403 || w.Code == 405 {
				t.Errorf("%s as %s: %d", action, name, w.Code)
			}
		}
	}
	refused(t, e.post(e.creds.admin, cockpitapi.RouteRoomsOwner+"/no-such-action", "{}"), http.StatusNotFound)
}

// ---- concurrency ----------------------------------------------------------------------------

func race(fns ...func()) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, f := range fns {
		wg.Add(1)
		go func() { defer wg.Done(); <-start; f() }()
	}
	close(start)
	wg.Wait()
}

// TestCloseAgainstAPost: whichever wins, a post is stored or refused whole, and a closed room
// holds no running turn and no queued one.
func TestCloseAgainstAPost(t *testing.T) {
	for i := 0; i < 8; i++ {
		e := newEnv(t)
		p := e.seat(cockpitapi.WakeKindPoll)
		room := e.room(p)
		e.say(room, "@"+p+" go")
		e.readAs(p, room)
		var code int
		race(
			func() { code = e.postAs(p, room, "an answer").Code },
			func() { e.owner(cockpitapi.RoomOwnerClose, ownerReq{Room: room}) },
		)
		if code != 200 && code != http.StatusConflict {
			t.Fatalf("the post answered %d", code)
		}
		stored := len(e.transcript(room, "").Messages) // the owner's message, the line, and the post when it won
		if (code == 200) != (stored == 3) {
			t.Fatalf("post answered %d but the transcript has %d messages", code, stored)
		}
		if n := e.count(`SELECT COUNT(*) FROM rooms_turns WHERE status IN ('queued', 'running')`); n != 0 {
			t.Fatalf("a closed room holds %d live turns", n)
		}
		if got := e.roomStatus(room); got != cockpitapi.RoomStatusClosed {
			t.Fatalf("status %q", got)
		}
	}
}

// TestDeleteSeatAgainstAClaim: either the claim hands the turn out and the delete is 409, or the
// seat is deleted and the claim hands out nothing; never a turn running for a seat that is gone.
func TestDeleteSeatAgainstAClaim(t *testing.T) {
	for i := 0; i < 8; i++ {
		e := newEnv(t)
		seat := e.seat(cockpitapi.WakeKindT3)
		room := e.room(seat)
		e.say(room, "@"+seat+" go")
		var claimed, deleted int
		race(
			func() { claimed = len(e.claimAs(e.tokA, "machine-a", "e1").Body.Bytes()) },
			func() { deleted = e.owner(cockpitapi.RoomOwnerDeleteSeat, ownerReq{Seat: seat}).Code },
		)
		_ = claimed
		running := e.count(`SELECT COUNT(*) FROM rooms_turns WHERE status = 'running'`)
		gone := e.count(`SELECT COUNT(*) FROM rooms_seats WHERE handle = ?`, seat) == 0
		switch {
		case deleted == 200 && gone && running == 0:
		case deleted == http.StatusConflict && !gone && running == 1:
		default:
			t.Fatalf("delete answered %d, seat gone %v, running turns %d", deleted, gone, running)
		}
		if e.count(`SELECT COUNT(*) FROM rooms_turns WHERE status = 'queued'`) != 0 {
			t.Fatal("a queued turn is left")
		}
	}
}

// TestConfirmRequestTwiceAtOnce: one confirms, the other is 409; the seat is a member once.
func TestConfirmRequestTwiceAtOnce(t *testing.T) {
	for i := 0; i < 8; i++ {
		e := newEnv(t)
		a := e.seat(cockpitapi.WakeKindPoll)
		room := e.ownerOK(cockpitapi.RoomOwnerCreate, ownerReq{Name: "joinable", Listed: true}).Room
		w := e.act(cockpitapi.RouteRoomsRequest, cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: target(room, a)})
		mustStatus(t, w, 200)
		id := decode[cockpitapi.RequestRoomResponse](t, w).Request.ID
		codes := make([]int, 2)
		var wg []func()
		for k := range codes {
			wg = append(wg, func() { codes[k] = e.owner(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: id}).Code })
		}
		race(wg...)
		slices.Sort(codes)
		if codes[0] != 200 || codes[1] != 409 {
			t.Fatalf("answers %v, want one 200 and one 409", codes)
		}
		if n := e.count(`SELECT COUNT(*) FROM rooms_members WHERE room_id = ? AND handle = ?`, room, a); n != 1 {
			t.Fatalf("%d membership rows", n)
		}
	}
}

// TestPauseAgainstAHeldWait: a wait held while the room is paused is not woken by a mention
// (no turn is queued) and is, once the room is resumed and the seat mentioned again.
func TestPauseAgainstAHeldWait(t *testing.T) {
	if testing.Short() {
		t.Skip("a paused room does not wake a held wait, which is held for its timeout (about 6 s): not in -short")
	}
	e := newEnv(t, withWait(5*time.Second, time.Minute))
	seat := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(seat)
	e.ownerOK(cockpitapi.RoomOwnerPause, ownerReq{Room: room, On: flag(true)})
	held := make(chan []string, 1)
	go func() { held <- waitIn(t, e, e.tokA, seat, 5) }()
	time.Sleep(200 * time.Millisecond)
	e.say(room, "@"+seat+" nobody wakes in a paused room")
	select {
	case got := <-held:
		if len(got) != 0 {
			t.Fatalf("a wait in a paused room was woken with %v", got)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("the wait did not end")
	}
	e.ownerOK(cockpitapi.RoomOwnerPause, ownerReq{Room: room, On: flag(false)})
	go func() { held <- waitIn(t, e, e.tokA, seat, 5) }()
	time.Sleep(200 * time.Millisecond)
	e.say(room, "@"+seat+" now")
	select {
	case got := <-held:
		if !slices.Equal(got, []string{room}) {
			t.Fatalf("woken with %v", got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("a wait in a resumed room was not woken")
	}
	// And a pause that arrives while a turn waits takes it away from a wait that is asked next.
	e.ownerOK(cockpitapi.RoomOwnerPause, ownerReq{Room: room, On: flag(true)})
	var w *httptest.ResponseRecorder = e.waitAs(e.tokA, seat, 1)
	if got := waitingOf(t, w); len(got) != 0 {
		t.Fatalf("a cancelled turn is reported: %v", got)
	}
}
