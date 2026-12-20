package rooms

import (
	"slices"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestARunningTurnThatEndsWithTheRoomOrTheSeatKeepsWhatTheSeatPosted: the room closing, the
// owner removing the seat and the seat leaving end a running turn like the relay's done:
// replied when the seat posted since the turn started, silent when it did not.
func TestARunningTurnThatEndsWithTheRoomOrTheSeatKeepsWhatTheSeatPosted(t *testing.T) {
	for name, end := range map[string]func(e *env, room, seat string){
		"close": func(e *env, room, seat string) { e.ownerOK(cockpitapi.RoomOwnerClose, ownerReq{Room: room}) },
		"remove": func(e *env, room, seat string) {
			e.ownerOK(cockpitapi.RoomOwnerRemoveMember, ownerReq{Room: room, Seat: seat})
		},
		"leave": func(e *env, room, seat string) {
			mustStatus(e.t, e.act(cockpitapi.RouteRoomsLeave, target(room, seat)), 200)
		},
	} {
		for _, posted := range []bool{true, false} {
			e := newEnv(t)
			seat := e.seat(cockpitapi.WakeKindT3)
			room := e.room(seat)
			e.say(room, "@"+seat+" go")
			if _, ok := handed(e.claim("e1"), room, seat); !ok {
				t.Fatal("no turn handed out")
			}
			want := cockpitapi.TurnSilent
			if posted {
				e.postOK(seat, room, "an answer")
				want = cockpitapi.TurnReplied
			}
			end(e, room, seat)
			if got, _ := e.last(room, seat); got != want {
				t.Errorf("%s, posted %v: the turn ended %s, want %s", name, posted, got, want)
			}
		}
	}
}

// TestDeletingASeatTakesItOutOfPendingCreateRequests: a request to make a room that
// proposed a seat that is deleted no longer proposes it (so a later seat of that handle
// is never made a member by it); a seat that is gone another way is named in the new
// room's transcript when the request is approved.
func TestDeletingASeatTakesItOutOfPendingCreateRequests(t *testing.T) {
	e := newEnv(t)
	a, b, c := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	ask := func(name string, members ...string) string {
		w := e.act(cockpitapi.RouteRoomsRequest, cockpitapi.RequestRoomPayload{RoomTarget: target("", a), Kind: "create", Name: name, Members: members})
		mustStatus(t, w, 200)
		return decode[cockpitapi.RequestRoomResponse](t, w).Request.ID
	}
	first, second := ask("first room", b, c), ask("second room", b, c)
	e.ownerOK(cockpitapi.RoomOwnerDeleteSeat, ownerReq{Seat: b})
	for _, n := range []int{1, 2} {
		var members string
		if err := e.db.QueryRow(`SELECT members FROM rooms_requests WHERE n = ?`, n).Scan(&members); err != nil || members != c {
			t.Fatalf("request %d proposes %q (%v)", n, members, err)
		}
	}
	room := e.ownerOK(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: first}).Room
	d := e.detail(room)
	if _, ok := memberOf(d, b); ok || len(d.Members) != 2 {
		t.Fatalf("members %+v", d.Members)
	}
	// The only line is the approval waking the seat that asked.
	if got := e.lines(room); !slices.Equal(got, []string{"Waking @" + a}) {
		t.Fatalf("a seat deleted through its owner action is named in the room: %q", got)
	}
	// A seat that vanished another way is skipped, and the room says so.
	e.sql(`DELETE FROM rooms_members WHERE handle = ?`, c)
	e.sql(`DELETE FROM rooms_seats WHERE handle = ?`, c)
	room = e.ownerOK(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: second}).Room
	if got := e.lines(room); !slices.Equal(got, []string{"@" + c + " no longer exists, so it was not added", "Waking @" + a}) {
		t.Fatalf("%q", got)
	}
	if d := e.detail(room); len(d.Members) != 1 {
		t.Fatalf("members %+v", d.Members)
	}
}

// TestTextFieldsRefuseWhatShapesATerminalAndNamesRefuseWhatReorders: one check for every
// text field. A control character other than a newline and a tab is refused everywhere
// (the message text too); a one-line field refuses those as well; a direction control is
// refused in names, purposes and reasons and left in a message as it was sent.
func TestTextFieldsRefuseWhatShapesATerminalAndNamesRefuseWhatReorders(t *testing.T) {
	e := newEnv(t)
	a := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	listed := e.ownerOK(cockpitapi.RoomOwnerCreate, ownerReq{Name: "listed one", Listed: true}).Room
	rq := decode[cockpitapi.RequestRoomResponse](t, e.act(cockpitapi.RouteRoomsRequest, cockpitapi.RequestRoomPayload{RoomTarget: target(listed, a), Kind: "join"})).Request.ID
	const esc, cr, nul, rlo, lri, lrm = "\x1b[31m", "a\rb", "a\x00b", "a\u202eb", "a\u2066b", "a\u200eb"
	owner := func(action string, in ownerReq) int { return e.owner(action, in).Code }
	say := func(text string) int {
		return owner(cockpitapi.RoomOwnerSend, ownerReq{Room: room, ID: e.uniq("t"), Text: text})
	}
	for name, c := range map[string]struct {
		got  int
		want int
	}{
		"message with ESC":           {say("x" + esc), 400},
		"message with CR":            {say(cr), 400},
		"message with NUL":           {say(nul), 400},
		"message with newline, tab":  {say("a\n\tb"), 200},
		"message with a bidi mark":   {say(rlo + lri + lrm), 200},
		"name with newline":          {owner(cockpitapi.RoomOwnerCreate, ownerReq{Name: "a\nb room"}), 400},
		"name with tab":              {owner(cockpitapi.RoomOwnerCreate, ownerReq{Name: "a\tb room"}), 400},
		"name with ESC":              {owner(cockpitapi.RoomOwnerCreate, ownerReq{Name: "a" + esc + " room"}), 400},
		"name with RLO":              {owner(cockpitapi.RoomOwnerCreate, ownerReq{Name: "r" + rlo + " room"}), 400},
		"name with LRI":              {owner(cockpitapi.RoomOwnerCreate, ownerReq{Name: "r" + lri + " room"}), 400},
		"name with LRM":              {owner(cockpitapi.RoomOwnerCreate, ownerReq{Name: "r" + lrm + " room"}), 400},
		"purpose with ESC":           {owner(cockpitapi.RoomOwnerCreate, ownerReq{Name: "p1 room", Purpose: esc}), 400},
		"purpose with RLO":           {owner(cockpitapi.RoomOwnerCreate, ownerReq{Name: "p2 room", Purpose: rlo}), 400},
		"purpose with a newline":     {owner(cockpitapi.RoomOwnerCreate, ownerReq{Name: "p3 room", Purpose: "a\nb\tc"}), 200},
		"deny reason with RLO":       {owner(cockpitapi.RoomOwnerDenyRequest, ownerReq{Request: rq, Reason: rlo}), 400},
		"deny reason with ESC":       {owner(cockpitapi.RoomOwnerDenyRequest, ownerReq{Request: rq, Reason: esc}), 400},
		"seat post with ESC":         {e.postAs(a, room, esc).Code, 400},
		"seat post with a bidi mark": {e.postAs(a, room, rlo).Code, 200},
		"seat request name with RLO": {e.act(cockpitapi.RouteRoomsRequest, cockpitapi.RequestRoomPayload{RoomTarget: target("", a), Kind: "create", Name: "q" + rlo + " room"}).Code, 400},
		"seat request note with RLO": {e.act(cockpitapi.RouteRoomsRequest, cockpitapi.RequestRoomPayload{RoomTarget: target("", a), Kind: "create", Name: "q room", Note: rlo}).Code, 400},
		"brief with ESC":             {e.act(cockpitapi.RouteRoomsBrief, cockpitapi.BriefRoomRequest{Room: room, Seat: a, Text: esc}).Code, 400},
		"brief with a bidi mark":     {e.act(cockpitapi.RouteRoomsBrief, cockpitapi.BriefRoomRequest{Room: room, Seat: a, Text: rlo}).Code, 200},
	} {
		if c.got != c.want {
			t.Errorf("%s: %d, want %d", name, c.got, c.want)
		}
	}
	// The daemon's reason is cleaned, not refused: control and direction characters become spaces.
	t3 := e.seat(cockpitapi.WakeKindT3)
	r3 := e.room(t3)
	e.say(r3, "@"+t3+" go")
	e.done(idOf(t, e.claim("e1")[0]), false, "bad\x1b[31m\u202e\nreason")
	if _, reason := e.last(r3, t3); reason != "bad [31m  reason" {
		t.Fatalf("reason %q", reason)
	}
}

// TestAWaitOfATurnForAT3SeatNamesNothing: a t3 seat's turns reach it through its daemon,
// so a wait for one answers empty; a poll seat's wait names the room.
func TestAWaitOfATurnForAT3SeatNamesNothing(t *testing.T) {
	e := newEnv(t, withWait(time.Second, time.Minute))
	t3, poll := e.seat(cockpitapi.WakeKindT3), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(t3, poll)
	e.say(room, "@"+t3+" @"+poll+" go")
	if got := waitIn(t, e, e.tokA, t3, 1); len(got) != 0 {
		t.Fatalf("a t3 seat's wait named %v", got)
	}
	if got := waitIn(t, e, e.tokA, poll, 1); !slices.Equal(got, []string{room}) {
		t.Fatalf("a poll seat's wait named %v", got)
	}
}

// TestACreateRequestShowsWhatItProposes: a create request carries its purpose and the seats it
// proposes wherever it is shown (the requests list, and the answer of the action that
// decides it); a join request, and a row stored without them, show none.
func TestACreateRequestShowsWhatItProposes(t *testing.T) {
	e := newEnv(t)
	a, b, c := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	listed := e.ownerOK(cockpitapi.RoomOwnerCreate, ownerReq{Name: "listed room", Listed: true}).Room
	ask := func(p cockpitapi.RequestRoomPayload) cockpitapi.RoomRequestSummary {
		p.RoomTarget.Seat = a
		w := e.act(cockpitapi.RouteRoomsRequest, p)
		mustStatus(t, w, 200)
		return decode[cockpitapi.RequestRoomResponse](t, w).Request
	}
	create := ask(cockpitapi.RequestRoomPayload{Kind: "create", Name: "proposed", Purpose: "to plan", Members: []string{c, b, c}})
	join := ask(cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: cockpitapi.RoomTarget{Room: listed}})
	old := ask(cockpitapi.RequestRoomPayload{Kind: "create", Name: "stored before 1.6"})
	e.sql(`UPDATE rooms_requests SET purpose = '', members = '' WHERE n = ?`, 3)
	shown := func(id string) cockpitapi.RoomRequestSummary {
		for _, r := range decode[cockpitapi.RoomRequestListResponse](t, e.get(e.creds.read, cockpitapi.RouteRoomsRequests+"?status=all")).Requests {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("%s is not listed", id)
		return cockpitapi.RoomRequestSummary{}
	}
	if r := shown(create.ID); r.Purpose != "to plan" || !slices.Equal(r.Members, []string{b, c}) || create.Purpose != "to plan" {
		t.Fatalf("a create request shows %+v (asked: %+v)", r, create)
	}
	if r := shown(join.ID); r.Purpose != "" || r.Members != nil {
		t.Fatalf("a join request shows %+v", r)
	}
	if r := shown(old.ID); r.Purpose != "" || r.Members != nil || r.Status != cockpitapi.RequestStatusPending {
		t.Fatalf("a request stored without a proposal shows %+v", r)
	}
	denied := e.ownerOK(cockpitapi.RoomOwnerDenyRequest, ownerReq{Request: create.ID})
	if denied.Request.Purpose != "to plan" || !slices.Equal(denied.Request.Members, []string{b, c}) {
		t.Fatalf("the decided request shows %+v", denied.Request)
	}
}
