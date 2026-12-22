package rooms

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// ---- helpers ------------------------------------------------------------

func (e *env) claimAs(tok, machine, epoch string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.post(tok, cockpitapi.RouteRoomsRelayClaim, cockpitapi.RelayClaimRequest{
		Label: "test", MachineID: machine, RelayStartedAt: epoch, Repos: []string{}, Runtimes: []string{}})
}

// claim is machine-a's claim; the answer must be 200.
func (e *env) claim(epoch string) []cockpitapi.RelayTurn {
	e.t.Helper()
	w := e.claimAs(e.tokA, "machine-a", epoch)
	mustStatus(e.t, w, http.StatusOK)
	return decode[cockpitapi.RelayClaimResponse](e.t, w).Turns
}

func (e *env) doneAs(tok, machine string, turn int64, ok bool, reason string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.post(tok, cockpitapi.RouteRoomsRelayDone, cockpitapi.RelayDonePayload{TurnID: turn, MachineID: machine, OK: ok, Reason: reason})
}

func (e *env) done(turn int64, ok bool, reason string) {
	e.t.Helper()
	mustStatus(e.t, e.doneAs(e.tokA, "machine-a", turn, ok, reason), http.StatusOK)
}

// idOf is the id of a handed-out turn (a JSON number once decoded).
func idOf(t testing.TB, rt cockpitapi.RelayTurn) int64 {
	t.Helper()
	f, ok := rt.TurnID.(float64)
	if !ok || f < 1 || f != float64(int64(f)) {
		t.Fatalf("turn_id %v (%T) is not a whole number", rt.TurnID, rt.TurnID)
	}
	return int64(f)
}

func handed(turns []cockpitapi.RelayTurn, room, seat string) (cockpitapi.RelayTurn, bool) {
	for _, tu := range turns {
		if tu.Room == room && tu.Handle == seat {
			return tu, true
		}
	}
	return cockpitapi.RelayTurn{}, false
}

func (e *env) waitAs(tok, seat string, secs int) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.post(tok, cockpitapi.RouteRoomsWait, cockpitapi.WaitRoomRequest{Seat: seat, TimeoutSeconds: secs})
}

// last is the status of the seat's newest turn in the room, and its reason.
func (e *env) last(room, seat string) (status, reason string) {
	e.t.Helper()
	ts := turnsOf(e.detail(room), seat)
	if len(ts) == 0 {
		e.t.Fatalf("seat %s has no turn in %s", seat, room)
	}
	return ts[len(ts)-1].Status, ts[len(ts)-1].Reason
}

// ---- the state machine through the routes ----------------------------------

// TestTheTurnTableThroughTheRoutes walks each row of the turn state machine
// (docs/rooms-design.md §3.2, rules.go stepTurn) from the outside, for a t3 seat
// (its relay claims and reports) and a poll seat (its own reads, posts and passes).
func TestTheTurnTableThroughTheRoutes(t *testing.T) {
	newT3 := func(t *testing.T) (e *env, seat, room string) {
		e = newEnv(t)
		seat = e.seat(cockpitapi.WakeKindT3)
		room = e.room(seat)
		e.say(room, "@"+seat+" please look")
		return
	}
	newPoll := func(t *testing.T) (e *env, seat, room string) {
		e = newEnv(t)
		seat = e.seat(cockpitapi.WakeKindPoll)
		room = e.room(seat)
		e.say(room, "@"+seat+" please look")
		return
	}
	want := func(t *testing.T, e *env, room, seat, status, reason string) {
		t.Helper()
		if s, r := e.last(room, seat); s != status || (reason != "" && r != reason) {
			t.Errorf("turn is %q (%q), want %q (%q)", s, r, status, reason)
		}
	}

	t.Run("t3: a claim starts the turn and hands it out once", func(t *testing.T) {
		e, seat, room := newT3(t)
		turns := e.claim("e1")
		tu, ok := handed(turns, room, seat)
		if !ok || len(turns) != 1 || idOf(t, tu) < 1 || tu.WakeKind != cockpitapi.WakeKindT3 || tu.WakeAddress == "" || tu.Prompt == "" || tu.Runtime != "test" {
			t.Fatalf("claim answered %+v", turns)
		}
		if strings.Contains(tu.Prompt, "please look") {
			t.Errorf("the wake prompt carries message text: %q", tu.Prompt)
		}
		want(t, e, room, seat, "running", "")
		if again := e.claim("e1"); len(again) != 0 {
			t.Errorf("a second claim handed out %+v", again)
		}
		if m, _ := memberOf(e.detail(room), seat); m.State != cockpitapi.SeatStateWorking {
			t.Errorf("seat state %q, want working", m.State)
		}
	})
	t.Run("t3: done ok after a post is replied", func(t *testing.T) {
		e, seat, room := newT3(t)
		id := idOf(t, e.claim("e1")[0])
		e.postOK(seat, room, "an answer")
		want(t, e, room, seat, "running", "") // a t3 seat's post leaves its turn to its relay
		e.done(id, true, "")
		want(t, e, room, seat, "replied", "")
	})
	t.Run("t3: done ok with no post is silent", func(t *testing.T) {
		e, seat, room := newT3(t)
		e.done(idOf(t, e.claim("e1")[0]), true, "")
		want(t, e, room, seat, "silent", "")
	})
	t.Run("t3: a post of an earlier turn does not make the next one replied", func(t *testing.T) {
		e, seat, room := newT3(t)
		first := idOf(t, e.claim("e1")[0])
		e.postOK(seat, room, "an answer to the first")
		e.done(first, true, "")
		want(t, e, room, seat, "replied", "")
		e.say(room, "@"+seat+" and again")
		e.done(idOf(t, e.claim("e1")[0]), true, "")
		want(t, e, room, seat, "silent", "")
	})
	t.Run("t3: done not ok fails with its reason, the seat is unreachable and the room waits", func(t *testing.T) {
		e, seat, room := newT3(t)
		e.done(idOf(t, e.claim("e1")[0]), false, strings.Repeat("r", 400))
		s, r := e.last(room, seat)
		if s != "failed" || len(r) != maxReason {
			t.Fatalf("turn %q with a reason of %d bytes", s, len(r))
		}
		d := e.detail(room)
		if m, _ := memberOf(d, seat); m.State != cockpitapi.SeatStateUnreachable || d.Room.State != cockpitapi.RoomStateWaiting {
			t.Errorf("seat %q, room %q", m.State, d.Room.State)
		}
		e.say(room, "@"+seat+" try again")
		if d := e.detail(room); d.Room.State == cockpitapi.RoomStateWaiting {
			t.Error("a later turn of the seat did not clear the failure")
		}
	})
	t.Run("t3: done not ok without a reason still says why", func(t *testing.T) {
		e, seat, room := newT3(t)
		e.done(idOf(t, e.claim("e1")[0]), false, "")
		if s, r := e.last(room, seat); s != "failed" || r == "" {
			t.Errorf("turn %q reason %q", s, r)
		}
	})
	t.Run("t3: a pass ends a running turn silent and a later done changes nothing", func(t *testing.T) {
		e, seat, room := newT3(t)
		id := idOf(t, e.claim("e1")[0])
		mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsPass, target(room, seat)), 200)
		want(t, e, room, seat, "silent", "")
		before := e.dump()
		e.done(id, false, "late")
		if e.dump() != before {
			t.Error("a done after a pass changed something")
		}
	})
	t.Run("t3: a claim with nothing unread skips the turn", func(t *testing.T) {
		e, seat, room := newT3(t)
		e.readAs(seat, room)
		if turns := e.claim("e1"); len(turns) != 0 {
			t.Fatalf("handed out %+v", turns)
		}
		want(t, e, room, seat, "skipped", "")
	})
	t.Run("t3: the seat's own post answers a queued turn before any claim", func(t *testing.T) {
		e, seat, room := newT3(t)
		e.postOK(seat, room, "already on it")
		want(t, e, room, seat, "replied", "")
		if turns := e.claim("e1"); len(turns) != 0 {
			t.Fatalf("handed out %+v", turns)
		}
	})
	t.Run("t3: a seat's read does not start or end a relay turn", func(t *testing.T) {
		e, seat, room := newT3(t)
		e.readAs(seat, room)
		want(t, e, room, seat, "queued", "")
		// The read took what was unread, so the relay finds nothing for the turn.
		if turns := e.claim("e1"); len(turns) != 0 {
			t.Fatalf("handed out %+v", turns)
		}
		want(t, e, room, seat, "skipped", "")
	})
	t.Run("t3: a running turn expires after 20 minutes and a late done is 2xx", func(t *testing.T) {
		e, seat, room := newT3(t)
		id := idOf(t, e.claim("e1")[0])
		e.clock.Advance(20*time.Minute + time.Second)
		e.done(id, true, "")
		want(t, e, room, seat, "failed", "no result in time")
	})

	t.Run("poll: a claim never hands out the turn", func(t *testing.T) {
		e, seat, room := newPoll(t)
		if turns := e.claim("e1"); len(turns) != 0 {
			t.Fatalf("handed out %+v", turns)
		}
		want(t, e, room, seat, "queued", "")
	})
	t.Run("poll: its own read starts the turn and its post replies", func(t *testing.T) {
		e, seat, room := newPoll(t)
		e.readAs(seat, room)
		want(t, e, room, seat, "running", "")
		e.postOK(seat, room, "an answer")
		want(t, e, room, seat, "replied", "")
	})
	t.Run("poll: a read with nothing unread skips the turn", func(t *testing.T) {
		e, seat, room := newPoll(t)
		e.sql(`UPDATE rooms_members SET last_read_seq = (SELECT last_seq FROM rooms_rooms WHERE id = ?)`, room)
		e.readAs(seat, room)
		want(t, e, room, seat, "skipped", "")
	})
	t.Run("poll: a pass ends the turn silent, queued or running", func(t *testing.T) {
		e, seat, room := newPoll(t)
		mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsPass, target(room, seat)), 200)
		want(t, e, room, seat, "silent", "")
		e.say(room, "@"+seat+" again")
		e.readAs(seat, room)
		mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsPass, target(room, seat)), 200)
		want(t, e, room, seat, "silent", "")
	})
	t.Run("poll: a running turn expires after 20 minutes", func(t *testing.T) {
		e, seat, room := newPoll(t)
		e.readAs(seat, room)
		e.clock.Advance(20*time.Minute + time.Second)
		if s, _ := e.last(room, seat); s != "failed" {
			t.Errorf("the turn reads %q", s)
		}
	})
	t.Run("poll: the relay's done for a poll turn follows the same rule", func(t *testing.T) {
		e, seat, room := newPoll(t)
		id := int64(e.count(`SELECT id FROM rooms_turns`))
		e.readAs(seat, room)
		e.done(id, true, "")
		want(t, e, room, seat, "silent", "")
	})
}

// TestARelayRechecksBeforeHandingOut: a seat that left, was muted or removed, or a
// room that is paused or closed, cancels the queued turn instead of handing it out.
func TestARelayRechecksBeforeHandingOut(t *testing.T) {
	for name, c := range map[string]struct {
		change string
		reason string
	}{
		"a muted seat":       {`UPDATE rooms_members SET muted = 1`, "muted"},
		"a seat that left":   {`UPDATE rooms_members SET left_at = '2026-12-14T12:00:00Z'`, "no longer a member"},
		"a paused room":      {`UPDATE rooms_rooms SET status = 'paused'`, "paused"},
		"a closed room":      {`UPDATE rooms_rooms SET status = 'closed', closed_at = '2026-12-14T12:00:00Z'`, "closed"},
		"a seat removed too": {`UPDATE rooms_members SET left_at = '2026-12-14T12:00:00Z', removed_by_owner = 1`, "no longer a member"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			seat := e.seat(cockpitapi.WakeKindT3)
			room := e.room(seat)
			e.say(room, "@"+seat+" look")
			e.sql(c.change)
			if turns := e.claim("e1"); len(turns) != 0 {
				t.Fatalf("handed out %+v", turns)
			}
			if s, r := e.last(room, seat); s != "cancelled" || !strings.Contains(r, c.reason) {
				t.Errorf("turn %q (%q), want cancelled for %q", s, r, c.reason)
			}
		})
	}
}

// TestASeatMentionedInTwoRoomsRunsOneTurnAtATime: the claim hands out the older turn;
// the other waits until the first ends.
func TestASeatMentionedInTwoRoomsRunsOneTurnAtATime(t *testing.T) {
	e := newEnv(t)
	seat := e.seat(cockpitapi.WakeKindT3)
	a, b := e.room(seat), e.room(seat)
	e.say(a, "@"+seat+" first")
	e.say(b, "@"+seat+" second")
	turns := e.claim("e1")
	if len(turns) != 1 || turns[0].Room != a {
		t.Fatalf("the claim answered %+v, want the turn in %s alone", turns, a)
	}
	if s, _ := e.last(b, seat); s != "queued" {
		t.Fatalf("the second turn is %q", s)
	}
	if turns := e.claim("e1"); len(turns) != 0 {
		t.Fatalf("a claim while the seat runs a turn handed out %+v", turns)
	}
	e.done(idOf(t, e.claim("e1x")[0]), true, "") // a new epoch: the running turn failed, the other starts
}

// TestTheEpochIsOnlyCompared: a different value fails the machine's running t3
// turns, whatever the value is and whatever the clock says; an equal one fails
// nothing; another machine's turns and poll turns are not touched.
func TestTheEpochIsOnlyCompared(t *testing.T) {
	e := newEnv(t)
	seat := e.seat(cockpitapi.WakeKindT3)
	poll := e.seat(cockpitapi.WakeKindPoll)
	elsewhere := e.seatOn(e.tokB, "machine-b", cockpitapi.WakeKindT3)
	room := e.room(seat, poll, elsewhere)
	e.say(room, "@"+seat+" @"+poll+" @"+elsewhere+" go")
	e.readAs(poll, room)
	mustStatus(t, e.claimAs(e.tokB, "machine-b", "other-daemon"), 200)
	if _, ok := handed(e.claim("2026-12-14T11:59:00Z"), room, seat); !ok {
		t.Fatal("the t3 turn was not handed out")
	}
	// The same value again, and the first claim of a machine, fail nothing.
	e.claim("2026-12-14T11:59:00Z")
	if s, _ := e.last(room, seat); s != "running" {
		t.Fatalf("an equal epoch changed the turn to %q", s)
	}
	// A new value 10 minutes before the server's clock is no skew: it is a restart.
	e.claim(e.clock.Now().Add(-10 * time.Minute).Format(time.RFC3339))
	if s, r := e.last(room, seat); s != "failed" || r != reasonRestarted {
		t.Fatalf("after a new epoch the turn is %q (%q)", s, r)
	}
	if s, _ := e.last(room, poll); s != "running" {
		t.Errorf("the poll seat's turn is %q after the machine's epoch changed", s)
	}
	if s, _ := e.last(room, elsewhere); s != "running" {
		t.Errorf("another machine's turn is %q", s)
	}
	// The value is opaque: text that is no time is a value, and so is the same
	// instant written with fractions (the whole string is compared).
	e.say(room, "@"+seat+" again")
	e.claim("daemon-7")
	if s, _ := e.last(room, seat); s != "running" {
		t.Fatalf("the turn is %q", s)
	}
	e.claim("daemon-7")
	if s, _ := e.last(room, seat); s != "running" {
		t.Fatalf("an equal opaque epoch failed the turn: %q", s)
	}
	e.claim("daemon-8")
	if s, _ := e.last(room, seat); s != "failed" {
		t.Fatalf("a different opaque epoch left the turn %q", s)
	}
}

// TestALostClaimAnswerDoesNotHandOutTheTurnAgain: the turn is running after the
// claim whether or not the daemon heard the answer; it ends by done, by the next epoch
// or by the expiry, and a mention after that is handed out.
func TestALostClaimAnswerDoesNotHandOutTheTurnAgain(t *testing.T) {
	e := newEnv(t)
	seat := e.seat(cockpitapi.WakeKindT3)
	room := e.room(seat)
	e.say(room, "@"+seat+" go")
	e.claim("e1") // the answer is lost
	if turns := e.claim("e1"); len(turns) != 0 {
		t.Fatalf("handed out again: %+v", turns)
	}
	e.clock.Advance(21 * time.Minute)
	e.say(room, "@"+seat+" and now?")
	if _, ok := handed(e.claim("e1"), room, seat); !ok {
		t.Fatal("after the expiry the next turn was not handed out")
	}
	ts := turnsOf(e.detail(room), seat)
	if len(ts) != 2 || ts[0].Status != "failed" || ts[0].Reason != "no result in time" || ts[1].Status != "running" {
		t.Fatalf("turns %+v", ts)
	}
}

// TestADoneTellsTheDaemonToStopOrKeepRetrying: 2xx for a turn it may stop retrying,
// 403 for another machine's turn, 404 for an unknown one, 400 for an id that is not a
// turn id; nothing is stored for a refused one.
func TestADoneTellsTheDaemonToStopOrKeepRetrying(t *testing.T) {
	e := newEnv(t)
	seat := e.seat(cockpitapi.WakeKindT3)
	room := e.room(seat)
	e.say(room, "@"+seat+" go")
	id := idOf(t, e.claim("e1")[0])
	before := e.dump()
	refused(t, e.doneAs(e.tokB, "machine-b", id, true, ""), http.StatusForbidden)
	refused(t, e.doneAs(e.tokB, "machine-a", id, true, ""), http.StatusForbidden)
	refused(t, e.doneAs(e.tokA, "machine-b", id, true, ""), http.StatusForbidden)
	refused(t, e.doneAs(e.tokA, "machine-a", cockpitapi.MaxRelayTurnID, true, ""), http.StatusNotFound)
	refused(t, e.doneAs(e.tokA, "machine-a", 0, true, ""), http.StatusBadRequest)
	refused(t, e.doneAs(e.tokA, "machine-a", -3, true, ""), http.StatusBadRequest)
	refused(t, e.doneAs(e.creds.mach, "", id, true, ""), http.StatusBadRequest)
	refused(t, e.doneAs(e.creds.read, "machine-a", id, true, ""), http.StatusForbidden)
	refused(t, e.doneAs("", "machine-a", id, true, ""), http.StatusUnauthorized)
	if e.dump() != before {
		t.Fatal("a refused done stored something")
	}
	// The shared token naming the machine, and the admin tier, may report.
	mustStatus(t, e.doneAs(e.creds.mach, "machine-a", id, true, ""), 200)
	for i := 0; i < 3; i++ {
		mustStatus(t, e.doneAs(e.tokA, "machine-a", id, false, "a repeat"), 200)
	}
	if s, _ := e.last(room, seat); s != "silent" {
		t.Fatalf("the turn is %q", s)
	}
	// A done for a turn that was never handed out (queued) is 2xx and leaves it queued.
	e.say(room, "@"+seat+" again")
	q := int64(e.count(`SELECT MAX(id) FROM rooms_turns`))
	mustStatus(t, e.doneAs(e.creds.admin, "", q, true, ""), 200)
	if s, _ := e.last(room, seat); s != "queued" {
		t.Fatalf("a done for a queued turn made it %q", s)
	}
}

// TestRelayAndWaitRefuseTheWrongCaller is the negative control of the delivery routes.
func TestRelayAndWaitRefuseTheWrongCaller(t *testing.T) {
	e := newEnv(t)
	seat := e.seat(cockpitapi.WakeKindPoll)
	cookie := e.humanCookie()
	before := e.dump()
	for _, route := range []string{cockpitapi.RouteRoomsRelayClaim, cockpitapi.RouteRoomsRelayDone, cockpitapi.RouteRoomsWait} {
		body := map[string]any{"machine_id": "machine-a", "turn_id": 1, "seat": seat, "relay_started_at": "x"}
		for name, c := range map[string]struct {
			call call
			want int
		}{
			"no credential":      {call{}, 401},
			"a wrong credential": {call{bearer: randSecret(t)}, 401},
			"the read tier":      {call{bearer: e.creds.read}, 403},
			"a human session":    {call{cookie: cookie, origin: testOrigin}, 403},
			"another machine":    {call{bearer: e.tokB}, 403},
		} {
			c.call.method, c.call.path, c.call.body = "POST", route, body
			w := e.do(c.call)
			if w.Code != c.want {
				t.Errorf("%s %s: %d, want %d: %s", route, name, w.Code, c.want, w.Body.String())
				continue
			}
			errorBody(t, w)
		}
	}
	if e.dump() != before {
		t.Fatal("a refused request stored something")
	}
	// A GET is not a delivery route.
	for _, route := range []string{cockpitapi.RouteRoomsRelayClaim, cockpitapi.RouteRoomsRelayDone, cockpitapi.RouteRoomsWait} {
		if w := e.get(e.creds.admin, route); w.Code != http.StatusMethodNotAllowed && w.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d", route, w.Code)
		}
	}
	// The claim names its machine: the shared token must, and a bound token must name its own.
	refused(t, e.post(e.creds.mach, cockpitapi.RouteRoomsRelayClaim, cockpitapi.RelayClaimRequest{RelayStartedAt: "x"}), http.StatusBadRequest)
	refused(t, e.post(e.creds.admin, cockpitapi.RouteRoomsRelayClaim, cockpitapi.RelayClaimRequest{RelayStartedAt: "x"}), http.StatusBadRequest)
	mustStatus(t, e.post(e.creds.mach, cockpitapi.RouteRoomsRelayClaim, cockpitapi.RelayClaimRequest{MachineID: "machine-a", RelayStartedAt: "x"}), 200)
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsRelayClaim, cockpitapi.RelayClaimRequest{RelayStartedAt: "x"}), 200)
	// A bad body is 400, not a hang.
	refused(t, e.post(e.tokA, cockpitapi.RouteRoomsRelayClaim, "not json"), http.StatusBadRequest)
}

// TestARestartedServerKeepsTurnsOpen: the turns are the database's, so a restart
// loses none; a queued turn is handed out after it, and the turn that was running
// goes on and ends by done.
func TestARestartedServerKeepsTurnsOpen(t *testing.T) {
	e := newEnv(t)
	t3a, t3b := e.seat(cockpitapi.WakeKindT3), e.seat(cockpitapi.WakeKindT3)
	poll := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(t3a, t3b, poll)
	e.say(room, "@"+t3a+" first")
	running := idOf(t, e.claim("e1")[0])
	e.say(room, "@"+t3b+" @"+poll+" next")
	e.restart()
	if s, _ := e.last(room, t3a); s != "running" {
		t.Fatalf("after the restart the running turn is %q", s)
	}
	if s, _ := e.last(room, poll); s != "queued" {
		t.Fatalf("after the restart the poll turn is %q", s)
	}
	turns := e.claim("e1")
	if len(turns) != 1 || turns[0].Handle != t3b {
		t.Fatalf("the claim after the restart answered %+v", turns)
	}
	e.done(running, true, "")
	if s, _ := e.last(room, t3a); s != "silent" {
		t.Fatalf("the turn that ran through the restart is %q", s)
	}
	e.readAs(poll, room)
	if s, _ := e.last(room, poll); s != "running" {
		t.Fatalf("the poll turn is %q", s)
	}
}

// TestADaemonThatDiedMidTurn: the daemon restarts (a new epoch) and the turn it was
// running fails; the owner sees the room waiting and the seat unreachable.
func TestADaemonThatDiedMidTurn(t *testing.T) {
	e := newEnv(t)
	seat := e.seat(cockpitapi.WakeKindT3)
	room := e.room(seat)
	e.say(room, "@"+seat+" go")
	e.claim("e1")
	e.claim("e2")
	d := e.detail(room)
	if m, _ := memberOf(d, seat); m.State != cockpitapi.SeatStateUnreachable || d.Room.State != cockpitapi.RoomStateWaiting {
		t.Fatalf("seat %q, room %q", m.State, d.Room.State)
	}
	if len(d.Prompts) != 1 || d.Prompts[0].Kind != cockpitapi.PromptFailed {
		t.Fatalf("prompts %+v", d.Prompts)
	}
}

// ---- wait --------------------------------------------------------------------

func withWait(max, recheck time.Duration) option {
	return func(s *service) { s.waitMax, s.recheck = max, recheck }
}

func waitingOf(t testing.TB, w *httptest.ResponseRecorder) []string {
	t.Helper()
	mustStatus(t, w, 200)
	return decode[cockpitapi.WaitRoomResponse](t, w).Waiting
}

// waitIn is waitingOf for a goroutine: it reports a failure with Errorf.
func waitIn(t testing.TB, e *env, tok, seat string, secs int) []string {
	w := e.waitAs(tok, seat, secs)
	var resp cockpitapi.WaitRoomResponse
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &resp) != nil {
		t.Errorf("wait: %d %s", w.Code, w.Body.String())
	}
	return resp.Waiting
}

// TestWaitIsLevelTriggeredAndHeld: a turn that waits is named at once and again; a
// turn that was cancelled before the answer is not; with nothing waiting the call is
// held for the timeout and then empty; a turn queued while it is held ends it at once.
func TestWaitIsLevelTriggeredAndHeld(t *testing.T) {
	if testing.Short() {
		t.Skip("a wait with nothing waiting is held for its timeout, and a queued turn ends it (about 5 s): not in -short")
	}
	e := newEnv(t, withWait(2*time.Second, time.Minute))
	seat := e.seat(cockpitapi.WakeKindPoll)
	other := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(seat, other)

	start := time.Now()
	if got := waitingOf(t, e.waitAs(e.tokA, seat, 1)); len(got) != 0 {
		t.Fatalf("nothing waits but wait answered %v", got)
	}
	if d := time.Since(start); d < 900*time.Millisecond || d > 1900*time.Millisecond {
		t.Fatalf("a wait of 1 s was held for %v", d)
	}
	// The hold is capped at the server's maximum.
	start = time.Now()
	waitingOf(t, e.waitAs(e.tokA, seat, 1000))
	if d := time.Since(start); d < 1900*time.Millisecond || d > 3500*time.Millisecond {
		t.Fatalf("a wait of 1000 s was held for %v, want the cap of 2 s", d)
	}

	// A turn arrives while the call is held.
	got := make(chan []string, 1)
	go func() { got <- waitIn(t, e, e.tokA, seat, 30) }()
	time.Sleep(150 * time.Millisecond)
	start = time.Now()
	e.say(room, "@"+seat+" wake")
	select {
	case ids := <-got:
		if !slices.Equal(ids, []string{room}) || time.Since(start) > time.Second {
			t.Fatalf("woken with %v after %v", ids, time.Since(start))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a held wait did not end when a turn was queued")
	}
	// Level: the turn still waits.
	if got := waitingOf(t, e.waitAs(e.tokA, seat, 1)); !slices.Equal(got, []string{room}) {
		t.Fatalf("the second wait answered %v", got)
	}
	// A turn that was cancelled before the answer is not reported.
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsLeave, target(room, seat)), 200)
	if got := waitingOf(t, e.waitAs(e.tokA, seat, 1)); len(got) != 0 {
		t.Fatalf("a cancelled turn is reported: %v", got)
	}
	// The wake of one seat does not end another's wait.
	other2 := make(chan []string, 1)
	go func() { other2 <- waitIn(t, e, e.tokA, other, 1) }()
	time.Sleep(100 * time.Millisecond)
	e.say(room, "@"+seat+" nobody here")
	if ids := <-other2; len(ids) != 0 {
		t.Fatalf("another seat's wait answered %v", ids)
	}
	// A wait counts as the seat looking at its rooms.
	if e.count(`SELECT COUNT(*) FROM rooms_seats WHERE handle = ? AND last_checked_at IS NOT NULL`, seat) != 1 {
		t.Error("a wait did not record the seat's check")
	}
}

// TestWaitersHoldNoDatabaseHandleAndNeverPoll: with many waits held, no database
// connection is in use, and the registry is empty once they end.
func TestWaitersHoldNoDatabaseHandleAndNeverPoll(t *testing.T) {
	e := newEnv(t, withWait(2*time.Second, time.Minute))
	var seats []string
	for i := 0; i < 40; i++ {
		seats = append(seats, e.seat(cockpitapi.WakeKindPoll))
	}
	room := e.room(seats[:25]...)
	done := make(chan []string, len(seats))
	for _, s := range seats {
		go func() { done <- waitIn(t, e, e.creds.admin, s, 30) }()
	}
	time.Sleep(500 * time.Millisecond)
	if n := e.db.Unguarded().Stats().InUse; n != 0 {
		t.Fatalf("%d database connections are in use while %d waits are held", n, len(seats))
	}
	// Every write that queues turns wakes exactly the seats it queued turns for.
	e.say(room, strings.Join(func() (m []string) {
		for _, s := range seats[:8] {
			m = append(m, "@"+s)
		}
		return
	}(), " ")+" wake")
	woken := 0
	deadline := time.After(5 * time.Second)
	for woken < 8 {
		select {
		case ids := <-done:
			if !slices.Equal(ids, []string{room}) {
				t.Fatalf("a wait ended with %v", ids)
			}
			woken++
		case <-deadline:
			t.Fatalf("%d of 8 waits ended", woken)
		}
	}
	select {
	case ids := <-done:
		t.Fatalf("a seat that was not mentioned was woken: %v", ids)
	case <-time.After(300 * time.Millisecond):
	}
	// Ending the server ends the rest with the base context (an empty answer).
	e.stop()
	for i := 0; i < len(seats)-8; i++ {
		select {
		case ids := <-done:
			if len(ids) != 0 {
				t.Fatalf("a wait ended by shutdown answered %v", ids)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%d waits did not end with the server", len(seats)-8-i)
		}
	}
}

// TestWaitEndsWhenItsCredentialIsRevoked: a wait held with a machine token ends 401
// within the recheck interval of the token being revoked, as the stream does.
func TestWaitEndsWhenItsCredentialIsRevoked(t *testing.T) {
	e := newEnv(t, withWait(30*time.Second, 100*time.Millisecond))
	id, tok := e.issue("machine-a")
	seat := e.seat(cockpitapi.WakeKindPoll)
	res := make(chan *httptest.ResponseRecorder, 1)
	go func() { res <- e.waitAs(tok, seat, 30) }()
	time.Sleep(300 * time.Millisecond)
	if _, err := e.toks.Revoke(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	select {
	case w := <-res:
		refused(t, w, http.StatusUnauthorized)
	case <-time.After(3 * time.Second):
		t.Fatal("a wait held with a revoked token did not end")
	}
}

// TestTheWakeEventsOfTheDeliveryRoutes: a claim that moves a turn publishes its room.
func TestTheWakeEventsOfTheDeliveryRoutes(t *testing.T) {
	e := newEnv(t)
	seat := e.seat(cockpitapi.WakeKindT3)
	room := e.room(seat)
	e.say(room, "@"+seat+" go")
	e.wakes.take()
	id := idOf(t, e.claim("e1")[0])
	if got := e.wakes.take(); !slices.Contains(got, cockpitapi.StreamEventRooms+":"+room) {
		t.Fatalf("a claim published %v", got)
	}
	e.done(id, true, "")
	if got := e.wakes.take(); !slices.Contains(got, cockpitapi.StreamEventRooms+":"+room) {
		t.Fatalf("a done published %v", got)
	}
	// A claim that changes nothing publishes nothing.
	e.claim("e1")
	if got := e.wakes.take(); len(got) != 0 {
		t.Fatalf("an empty claim published %v", got)
	}
}
