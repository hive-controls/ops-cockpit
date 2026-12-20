package rooms

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

func (e *env) take(bearer string, req cockpitapi.TakeSeatRequest) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.post(bearer, cockpitapi.RouteRoomsSeatsTake, req)
}

// TestSeatKeyIsThePerKindSession: the key of a t3 seat is its thread id and the key of
// a poll seat its session id; the other id does not matter.
func TestSeatKeyIsThePerKindSession(t *testing.T) {
	e := newEnv(t)
	req := cockpitapi.TakeSeatRequest{Repo: "r", MachineID: "machine-a", Runtime: "x", SessionID: "s1", WakeKind: cockpitapi.WakeKindT3, WakeAddress: "thread-1"}
	a := decode[cockpitapi.TakeSeatResponse](t, e.take(e.tokA, req))
	req.SessionID = "s2" // another session id, the same thread
	b := decode[cockpitapi.TakeSeatResponse](t, e.take(e.tokA, req))
	if a.Seat.Handle != b.Seat.Handle || *b.Created {
		t.Fatalf("the same thread is the same seat: %+v then %+v", a, b)
	}
	req.WakeAddress = "thread-2"
	if c := decode[cockpitapi.TakeSeatResponse](t, e.take(e.tokA, req)); c.Seat.Handle == a.Seat.Handle {
		t.Fatalf("another thread is another seat: %+v", c)
	}
	// A poll seat's key is its session id, whatever wake address it sends.
	p := cockpitapi.TakeSeatRequest{Repo: "p", MachineID: "machine-a", SessionID: "ps", WakeKind: cockpitapi.WakeKindPoll, WakeAddress: "ignored"}
	first := decode[cockpitapi.TakeSeatResponse](t, e.take(e.tokA, p))
	p.WakeAddress = "other"
	if again := decode[cockpitapi.TakeSeatResponse](t, e.take(e.tokA, p)); again.Seat.Handle != first.Seat.Handle {
		t.Fatalf("a poll seat is keyed by its session id: %+v then %+v", first, again)
	}
	// Two machines with one session id are two seats.
	p2 := p
	p2.MachineID = "machine-b"
	if other := decode[cockpitapi.TakeSeatResponse](t, e.take(e.tokB, p2)); other.Seat.Handle == first.Seat.Handle {
		t.Fatalf("a session id is scoped to its machine: %+v", other)
	}
}

// TestSeatHandleRules: a handle that a live seat holds is 409, a silent holder on
// the same machine is replaced, a holder with a turn waiting is not.
func TestSeatHandleRules(t *testing.T) {
	e := newEnv(t)
	holder := e.takeReq(cockpitapi.WakeKindPoll)
	holder.Handle = "taken"
	mustStatus(t, e.take(e.tokA, holder), 200)

	steal := e.takeReq(cockpitapi.WakeKindPoll)
	steal.Handle = "taken"
	refused(t, e.take(e.tokA, steal), http.StatusConflict)

	// Another machine's holder is never replaced, however silent.
	e.clock.Advance(48 * time.Hour)
	foreign := e.takeReq(cockpitapi.WakeKindPoll)
	foreign.Handle, foreign.MachineID = "taken", "machine-b"
	refused(t, e.take(e.tokB, foreign), http.StatusConflict)

	// 23 hours 59 minutes after its last contact it is still live.
	live := e.takeReq(cockpitapi.WakeKindPoll)
	live.Handle = "fresh"
	mustStatus(t, e.take(e.tokA, live), 200)
	e.clock.Advance(24*time.Hour - time.Minute)
	steal2 := e.takeReq(cockpitapi.WakeKindPoll)
	steal2.Handle = "fresh"
	refused(t, e.take(e.tokA, steal2), http.StatusConflict)

	// A holder with a turn queued less than 24 hours ago is not silent, however long
	// ago the seat was heard from; once the turn has lapsed (the seat did not check
	// in for 24 hours) it is cancelled and the takeover goes through.
	busy := e.takeReq(cockpitapi.WakeKindPoll)
	busy.Handle = "waiting"
	mustStatus(t, e.take(e.tokA, busy), 200)
	room := e.room("waiting")
	e.clock.Advance(10 * time.Hour)
	e.say(room, "@waiting wake up")
	e.clock.Advance(14*time.Hour + time.Minute)
	steal3 := e.takeReq(cockpitapi.WakeKindPoll)
	steal3.Handle = "waiting"
	refused(t, e.take(e.tokA, steal3), http.StatusConflict)
	e.clock.Advance(10 * time.Hour)
	mustStatus(t, e.take(e.tokA, steal3), 200)
	if got := e.turnStatus(room, "waiting"); !slices.Equal(got, []string{"cancelled"}) {
		t.Fatalf("the idle turn of the replaced holder: %v", got)
	}

	// A silent holder on the same machine is replaced; the handle keeps its rooms.
	mustStatus(t, e.take(e.tokA, e.takeReq(cockpitapi.WakeKindPoll)), 200)
	quiet := e.takeReq(cockpitapi.WakeKindPoll)
	quiet.Handle = "quiet"
	mustStatus(t, e.take(e.tokA, quiet), 200)
	r2 := e.room("quiet")
	e.clock.Advance(25 * time.Hour)
	heir := e.takeReq(cockpitapi.WakeKindT3)
	heir.Handle = "quiet"
	got := decode[cockpitapi.TakeSeatResponse](t, e.take(e.tokA, heir))
	if got.Seat.Handle != "quiet" || got.Created == nil || !*got.Created {
		t.Fatalf("a silent holder's handle taken over: %+v", got)
	}
	if m, ok := memberOf(e.detail(r2), "quiet"); !ok || m.WakeKind != cockpitapi.WakeKindT3 {
		t.Fatalf("the heir is the member of the room with its own wake kind: %+v %v", m, ok)
	}
	// The old session's key is gone: it gets a new seat if it returns.
	quiet.Handle = ""
	back := decode[cockpitapi.TakeSeatResponse](t, e.take(e.tokA, quiet))
	if back.Seat.Handle == "quiet" {
		t.Fatalf("the replaced session got its old handle back: %+v", back)
	}
	// Reserved and malformed handles and aliases.
	for _, h := range []string{"owner", "all", "here", "A", "x", "-ab", "ab-", "has space", strings.Repeat("a", 41)} {
		bad := e.takeReq(cockpitapi.WakeKindPoll)
		bad.Handle = h
		refused(t, e.take(e.tokA, bad), http.StatusBadRequest)
		bad.Handle, bad.Alias = "", h
		refused(t, e.take(e.tokA, bad), http.StatusBadRequest)
	}
}

func TestSeatAlias(t *testing.T) {
	e := newEnv(t)
	a := e.takeReq(cockpitapi.WakeKindPoll)
	a.Alias = "scout"
	got := decode[cockpitapi.TakeSeatResponse](t, e.take(e.tokA, a))
	if got.Seat.Alias != "scout" {
		t.Fatalf("alias not kept: %+v", got)
	}
	b := e.takeReq(cockpitapi.WakeKindPoll)
	b.Alias = "scout"
	refused(t, e.take(e.tokA, b), http.StatusConflict)
	if n := e.count(`SELECT COUNT(*) FROM rooms_seats`); n != 1 {
		t.Fatalf("a refused take stored a seat (%d)", n)
	}
	// A refresh may change attributes, and refuses another seat's alias.
	b.Alias = "other"
	decode[cockpitapi.TakeSeatResponse](t, e.take(e.tokA, b))
	a.Alias = "other"
	refused(t, e.take(e.tokA, a), http.StatusConflict)
}

// TestSeatTakeValidation: what a take must carry.
func TestSeatTakeValidation(t *testing.T) {
	e := newEnv(t)
	for name, mod := range map[string]func(*cockpitapi.TakeSeatRequest){
		"poll without a session id":  func(r *cockpitapi.TakeSeatRequest) { r.WakeKind, r.SessionID = cockpitapi.WakeKindPoll, "" },
		"t3 without a thread id":     func(r *cockpitapi.TakeSeatRequest) { r.WakeKind, r.WakeAddress = cockpitapi.WakeKindT3, "" },
		"an unknown wake kind":       func(r *cockpitapi.TakeSeatRequest) { r.WakeKind = "carrier-pigeon" },
		"a control character":        func(r *cockpitapi.TakeSeatRequest) { r.Repo = "a\nb" },
		"a repo over its size":       func(r *cockpitapi.TakeSeatRequest) { r.Repo = strings.Repeat("r", maxRepoBytes+1) },
		"a session id over its size": func(r *cockpitapi.TakeSeatRequest) { r.SessionID = strings.Repeat("s", maxSessionBytes+1) },
	} {
		req := e.takeReq(cockpitapi.WakeKindPoll)
		mod(&req)
		w := e.take(e.tokA, req)
		if w.Code != http.StatusBadRequest && w.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: status %d, want 400 or 413: %s", name, w.Code, w.Body.String())
		}
		errorBody(t, w)
	}
	// No wake kind: t3 when a thread id came, else poll.
	req := e.takeReq(cockpitapi.WakeKindT3)
	req.WakeKind = ""
	mustStatus(t, e.take(e.tokA, req), 200)
	if k := e.count(`SELECT COUNT(*) FROM rooms_seats WHERE wake_kind = 't3'`); k != 1 {
		t.Fatalf("a take with a thread id and no kind is a t3 seat (%d)", k)
	}
	req = e.takeReq(cockpitapi.WakeKindPoll)
	req.WakeKind = ""
	mustStatus(t, e.take(e.tokA, req), 200)
	if k := e.count(`SELECT COUNT(*) FROM rooms_seats WHERE wake_kind = 'poll'`); k != 1 {
		t.Fatalf("a take with a session id and no kind is a poll seat (%d)", k)
	}
	// An at-limit value is accepted.
	req = e.takeReq(cockpitapi.WakeKindPoll)
	req.Repo, req.SessionID = strings.Repeat("r", maxRepoBytes), strings.Repeat("s", maxSessionBytes)
	mustStatus(t, e.take(e.tokA, req), 200)
}

// TestSeatTakeBinding: a machine token takes seats only for its own machine; the
// shared token and the admin must name one.
func TestSeatTakeBinding(t *testing.T) {
	e := newEnv(t)
	req := e.takeReq(cockpitapi.WakeKindPoll)
	req.MachineID = "machine-b"
	refused(t, e.take(e.tokA, req), http.StatusForbidden)
	req.MachineID = "machine-a"
	mustStatus(t, e.take(e.tokA, req), 200)
	// A bound token that names no machine is its own.
	req = e.takeReq(cockpitapi.WakeKindPoll)
	req.MachineID = ""
	got := decode[cockpitapi.TakeSeatResponse](t, e.take(e.tokA, req))
	if got.Seat.MachineID != "machine-a" {
		t.Fatalf("an unnamed machine is the token's: %+v", got.Seat)
	}
	// The shared machine token and the admin tier name the machine.
	for _, tok := range []string{e.creds.mach, e.creds.admin} {
		req = e.takeReq(cockpitapi.WakeKindPoll)
		req.MachineID = ""
		refused(t, e.take(tok, req), http.StatusBadRequest)
		req.MachineID = "machine-z"
		if got := decode[cockpitapi.TakeSeatResponse](t, e.take(tok, req)); got.Seat.MachineID != "machine-z" {
			t.Fatalf("%+v", got.Seat)
		}
	}
	req.MachineID = "bad machine"
	refused(t, e.take(e.creds.admin, req), http.StatusBadRequest)
	refused(t, e.take(e.tokA, req), http.StatusBadRequest)
}
