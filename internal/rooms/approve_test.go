package rooms

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// askFor sends a request as the seat and returns its id.
func (e *env) askFor(seat string, p cockpitapi.RequestRoomPayload) string {
	e.t.Helper()
	p.RoomTarget = target(p.Room, seat)
	w := e.act(cockpitapi.RouteRoomsRequest, p)
	mustStatus(e.t, w, 200)
	return decode[cockpitapi.RequestRoomResponse](e.t, w).Request.ID
}

// heldUntilApproved holds a wait of the seat, approves the request while it is held, and
// returns the room the approval answered and what the wait was answered with.
func (e *env) heldUntilApproved(seat, request string) (room string, waiting []string) {
	e.t.Helper()
	got := make(chan []string, 1)
	go func() { got <- waitIn(e.t, e, e.tokA, seat, 30) }()
	time.Sleep(150 * time.Millisecond)
	room = e.ownerOK(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: request}).Room
	select {
	case waiting = <-got:
	case <-time.After(5 * time.Second):
		e.t.Fatal("a held wait did not end when the request was approved")
	}
	return room, waiting
}

// ownerTurnOf is the seat's one turn in the room, which must have the owner's trigger.
func ownerTurnOf(t *testing.T, d cockpitapi.RoomDetailResponse, seat string) cockpitapi.RoomTurn {
	t.Helper()
	ts := turnsOf(d, seat)
	if len(ts) != 1 || ts[0].Trigger != cockpitapi.TurnTriggerOwner {
		t.Fatalf("turns of %s: %+v, want one with trigger %q", seat, ts, cockpitapi.TurnTriggerOwner)
	}
	return ts[0]
}

// TestApprovingARequestWakesTheSeatThatAsked: an approved join or create gives the seat that
// asked a turn with the owner's trigger in the room, spending no budget, so a poll seat's held
// wait ends with the room and its read starts the turn although nothing is new; a t3 seat's
// relay claim hands the turn out. A denied request queues nothing.
func TestApprovingARequestWakesTheSeatThatAsked(t *testing.T) {
	e := newEnv(t, withWait(30*time.Second, time.Minute)) // only a wake ends a held wait early
	listed := e.ownerOK(cockpitapi.RoomOwnerCreate, ownerReq{Name: "listed room", Listed: true}).Room
	zero := 0
	e.ownerOK(cockpitapi.RoomOwnerSetBudget, ownerReq{Room: listed, Budget: &zero}) // an owner's turn spends none

	joiner := e.seat(cockpitapi.WakeKindPoll)
	room, waiting := e.heldUntilApproved(joiner, e.askFor(joiner, cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: cockpitapi.RoomTarget{Room: listed}}))
	if room != listed || !slices.Equal(waiting, []string{listed}) {
		t.Fatalf("approved join of %s: room %q, the held wait answered %v", joiner, room, waiting)
	}
	d := e.detail(listed)
	if tu := ownerTurnOf(t, d, joiner); tu.Status != cockpitapi.TurnQueued {
		t.Fatalf("the approved seat's turn is %+v, want queued", tu)
	}
	if d.TurnsUsed == nil || *d.TurnsUsed != 0 {
		t.Fatalf("turns used %v, want 0: an owner's turn spends no budget", d.TurnsUsed)
	}
	if r := e.readAs(joiner, listed); r.TurnTrigger != cockpitapi.TurnTriggerOwner {
		t.Fatalf("the read of the approved seat reported trigger %q", r.TurnTrigger)
	}
	if tu := ownerTurnOf(t, e.detail(listed), joiner); tu.Status != cockpitapi.TurnRunning {
		t.Fatalf("after its read the approved seat's turn is %+v, want running", tu)
	}

	creator := e.seat(cockpitapi.WakeKindPoll)
	made, waiting := e.heldUntilApproved(creator, e.askFor(creator, cockpitapi.RequestRoomPayload{Kind: "create", Name: "asked for", Purpose: "p"}))
	if made == "" || !slices.Equal(waiting, []string{made}) {
		t.Fatalf("approved create of %s: room %q, the held wait answered %v", creator, made, waiting)
	}
	ownerTurnOf(t, e.detail(made), creator)
	if !slices.Contains(texts(e.transcript(made, "").Messages), "Waking @"+creator) {
		t.Fatalf("the made room does not say its seat is woken: %v", texts(e.transcript(made, "").Messages))
	}

	t3 := e.seat(cockpitapi.WakeKindT3)
	request := e.askFor(t3, cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: cockpitapi.RoomTarget{Room: listed}})
	e.wakes.take()
	e.ownerOK(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: request})
	if got := e.wakes.take(); !slices.Contains(got, cockpitapi.StreamEventRelay+":") {
		t.Fatalf("approving a t3 seat's join published %v, want a relay wake for its daemon", got)
	}
	if tu, ok := handed(e.claim("e1"), listed, t3); !ok || tu.Trigger != cockpitapi.TurnTriggerOwner {
		t.Fatalf("the claim handed out %+v (%v), want the approved t3 seat's turn with the owner's trigger", tu, ok)
	}

	refused := e.seat(cockpitapi.WakeKindPoll)
	e.ownerOK(cockpitapi.RoomOwnerDenyRequest, ownerReq{Request: e.askFor(refused, cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: cockpitapi.RoomTarget{Room: listed}})})
	if got := waitingOf(t, e.waitAs(e.tokA, refused, 1)); len(got) != 0 {
		t.Fatalf("a denied seat's wait answered %v", got)
	}
	if ts := turnsOf(e.detail(listed), refused); len(ts) != 0 {
		t.Fatalf("a denied request queued %+v", ts)
	}
}

// TestApprovalFollowsTheOwnerTurnRules: the turn an approval gives follows the rules of an
// owner's mention, and an approval never fails for want of it: a paused room starts none, a
// muted seat gets none (the room says so), and a seat that has a turn queued keeps that one.
func TestApprovalFollowsTheOwnerTurnRules(t *testing.T) {
	e := newEnv(t)
	join := func(seat, room string) string {
		return e.askFor(seat, cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: cockpitapi.RoomTarget{Room: room}})
	}

	paused := e.ownerOK(cockpitapi.RoomOwnerCreate, ownerReq{Name: "paused room", Listed: true}).Room
	a := e.seat(cockpitapi.WakeKindPoll)
	q := join(a, paused)
	e.ownerOK(cockpitapi.RoomOwnerPause, ownerReq{Room: paused, On: flag(true)})
	before := len(e.transcript(paused, "").Messages)
	if r := e.ownerOK(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: q}); r.Room != paused || r.Request.Status != cockpitapi.RequestStatusApproved {
		t.Fatalf("approving a join to a paused room: %+v", r)
	}
	if ts := turnsOf(e.detail(paused), a); len(ts) != 0 || len(e.transcript(paused, "").Messages) != before {
		t.Fatalf("a paused room started %+v or wrote a line", ts)
	}

	b := e.seat(cockpitapi.WakeKindPoll)
	muted := e.ownerOK(cockpitapi.RoomOwnerCreate, ownerReq{Name: "muted room", Listed: true, Members: []string{b}}).Room
	e.ownerOK(cockpitapi.RoomOwnerMute, ownerReq{Room: muted, Seat: b, On: flag(true)})
	mustStatus(t, e.act(cockpitapi.RouteRoomsLeave, target(muted, b)), 200)
	e.ownerOK(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: join(b, muted)})
	if ts := turnsOf(e.detail(muted), b); len(ts) != 0 {
		t.Fatalf("a muted seat was given %+v", ts)
	}
	if msgs := texts(e.transcript(muted, "").Messages); !strings.Contains(strings.Join(msgs, "|"), "@"+b+" was not woken: is muted") {
		t.Fatalf("the room does not say the muted seat was not woken: %v", msgs)
	}

	c := e.seat(cockpitapi.WakeKindPoll)
	busy := e.ownerOK(cockpitapi.RoomOwnerCreate, ownerReq{Name: "busy room", Listed: true}).Room
	q = join(c, busy)
	e.ownerOK(cockpitapi.RoomOwnerAddMember, ownerReq{Room: busy, Seat: c})
	e.say(busy, "@"+c+" look")
	e.ownerOK(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: q})
	if ts := turnsOf(e.detail(busy), c); len(ts) != 1 || ts[0].Trigger != cockpitapi.TurnTriggerMention || ts[0].Status != cockpitapi.TurnQueued {
		t.Fatalf("a seat with a turn queued has %+v, want that one turn kept", ts)
	}
}
