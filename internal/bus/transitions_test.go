package bus

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Every row of the state table in the package comment is a case here: each
// start state, each operation, each kind of caller, with the answer and the
// state after.

const (
	worker = "worker"
	other  = "other-agent"
	target = "target-agent"
)

// state names a way to reach a start state through the API.
type state string

const (
	sUnread     state = "unread"
	sAddressed  state = "unread, addressed to target-agent"
	sInProgress state = "in_progress, lease live"
	sStale      state = "in_progress, lease passed"
	sReleased   state = "unread, released after a claim"
	sDone       state = "done"
	sFailed     state = "failed"
)

var seq int

// reach stores a message and drives it into st; the claimant is "worker".
func reach(t *testing.T, e *env, st state) string {
	t.Helper()
	seq++
	id := fmt.Sprintf("tr-%d", seq)
	m := env1(id, "proj")
	if st == sAddressed {
		m.ToAgent = target
	}
	e.sendOK(m)
	claim := func(lease int) {
		w := e.post(e.tokB, cockpitapi.RouteBusClaim, cockpitapi.BusClaimRequest{ID: id, Agent: worker, LeaseSeconds: lease})
		mustStatus(t, w, 200)
	}
	switch st {
	case sInProgress:
		claim(0)
	case sStale:
		claim(30)
		e.clock.Advance(31 * time.Second)
	case sReleased:
		claim(0)
		mustStatus(t, e.release(e.tokB, id, worker), 200)
	case sDone, sFailed:
		claim(0)
		outcome := "done"
		if st == sFailed {
			outcome = "failed"
		}
		mustStatus(t, e.complete(e.tokB, id, worker, outcome), 200)
	}
	e.wakes.take()
	return id
}

type op struct {
	name string
	run  func(e *env, id string) *result
}

type result struct {
	code int
	body string
}

func doOp(f func(e *env, id string) (int, string)) func(e *env, id string) *result {
	return func(e *env, id string) *result {
		c, b := f(e, id)
		return &result{c, b}
	}
}

func claimOp(agent string) op {
	return op{"claim by " + agent, doOp(func(e *env, id string) (int, string) {
		w := e.claim(e.tokB, id, agent)
		return w.Code, w.Body.String()
	})}
}

func completeOp(agent, outcome string) op {
	return op{fmt.Sprintf("complete %s by %s", outcome, agent), doOp(func(e *env, id string) (int, string) {
		w := e.complete(e.tokB, id, agent, outcome)
		return w.Code, w.Body.String()
	})}
}

func releaseOp(agent string) op {
	return op{"release by " + agent, doOp(func(e *env, id string) (int, string) {
		w := e.release(e.tokB, id, agent)
		return w.Code, w.Body.String()
	})}
}

var readOp = op{"read", doOp(func(e *env, id string) (int, string) {
	w := e.post(e.tokB, cockpitapi.RouteBusRead, cockpitapi.BusReadRequest{IDs: []string{id}})
	return w.Code, w.Body.String()
})}

// after describes the state a case must leave; "" means unchanged.
type after struct {
	status    string
	claimedBy string
	attempts  int
	read      bool // read_at set afterwards
	changed   bool // a wake event was published for the id
}

func TestStateMachine(t *testing.T) {
	// Each row: start state, operation, expected HTTP status, the stored
	// state afterwards. "unchanged" rows assert the message is identical
	// to before.
	type row struct {
		from state
		op   op
		code int
		to   *after // nil: the message must be unchanged
	}
	ch := func(status, by string, attempts int, read bool) *after {
		return &after{status, by, attempts, read, true}
	}
	rows := []row{
		// unread
		{sUnread, claimOp(worker), 200, ch("in_progress", worker, 0, false)},
		{sUnread, claimOp(other), 200, ch("in_progress", other, 0, false)},
		{sUnread, completeOp(worker, "done"), 200, ch("done", worker, 0, true)},
		{sUnread, completeOp(worker, "failed"), 200, ch("failed", worker, 0, true)},
		{sUnread, releaseOp(worker), 200, nil},
		{sUnread, readOp, 200, ch("unread", "", 0, true)},
		// released after a claim (attempts 1): a claim must come first
		{sReleased, completeOp(worker, "done"), 409, nil},
		{sReleased, completeOp(other, "failed"), 409, nil},
		{sReleased, claimOp(other), 200, ch("in_progress", other, 1, false)},
		{sReleased, releaseOp(worker), 200, nil},
		// unread, addressed: only the addressee claims; complete does not check
		{sAddressed, claimOp(target), 200, ch("in_progress", target, 0, false)},
		{sAddressed, claimOp(other), 409, nil},
		{sAddressed, completeOp(other, "done"), 200, ch("done", other, 0, true)},
		{sAddressed, releaseOp(other), 200, nil},
		// in_progress, lease live
		{sInProgress, claimOp(worker), 202, nil},
		{sInProgress, claimOp(other), 202, nil},
		{sInProgress, completeOp(worker, "done"), 200, ch("done", worker, 0, true)},
		{sInProgress, completeOp(worker, "failed"), 200, ch("failed", worker, 0, true)},
		{sInProgress, completeOp(other, "done"), 409, nil},
		{sInProgress, completeOp(other, "failed"), 409, nil},
		{sInProgress, releaseOp(worker), 200, ch("unread", "", 1, false)},
		{sInProgress, releaseOp(other), 409, nil},
		{sInProgress, readOp, 200, ch("in_progress", worker, 0, true)},
		// in_progress, lease passed: report-only, never reclaimed by itself
		{sStale, claimOp(other), 202, nil},
		{sStale, completeOp(worker, "done"), 200, ch("done", worker, 0, true)},
		{sStale, completeOp(other, "done"), 409, nil},
		{sStale, releaseOp(other), 200, ch("unread", "", 1, false)},
		{sStale, releaseOp(worker), 200, ch("unread", "", 1, false)},
		// done
		{sDone, claimOp(other), 202, nil},
		{sDone, claimOp(worker), 202, nil},
		{sDone, completeOp(worker, "done"), 200, nil},
		{sDone, completeOp(worker, "failed"), 409, nil},
		{sDone, completeOp(other, "done"), 409, nil},
		{sDone, releaseOp(worker), 200, ch("unread", "", 1, false)},
		{sDone, releaseOp(other), 200, ch("unread", "", 1, false)},
		{sDone, readOp, 200, nil}, // read_at was set by complete
		// failed
		{sFailed, claimOp(other), 202, nil},
		{sFailed, completeOp(worker, "failed"), 200, nil},
		{sFailed, completeOp(worker, "done"), 409, nil},
		{sFailed, completeOp(other, "failed"), 409, nil},
		{sFailed, releaseOp(other), 200, ch("unread", "", 1, false)},
	}
	for _, r := range rows {
		t.Run(string(r.from)+"/"+r.op.name, func(t *testing.T) {
			e := newEnv(t)
			id := reach(t, e, r.from)
			before := e.one(id)
			got := r.op.run(e, id)
			if got.code != r.code {
				t.Fatalf("status %d, want %d (%s)", got.code, r.code, got.body)
			}
			now := e.one(id)
			events := e.wakes.take()
			if r.code >= 400 {
				var eb cockpitapi.ErrorBody
				if err := json.Unmarshal([]byte(got.body), &eb); err != nil || eb.Error == "" {
					t.Fatalf("refusal is not an ErrorBody: %q", got.body)
				}
			}
			if r.to == nil {
				if now != before {
					t.Fatalf("expected no change:\n before %+v\n after  %+v", before, now)
				}
				if len(events) != 0 {
					t.Fatalf("a no-op published %v", events)
				}
				return
			}
			if now.Status != r.to.status || now.ClaimedBy != r.to.claimedBy || now.Attempts != r.to.attempts || (now.ReadAt != "") != r.to.read {
				t.Fatalf("after: %+v, want %+v", now, *r.to)
			}
			if want := []string{cockpitapi.StreamEventBus + ":" + id}; len(events) != 1 || events[0] != want[0] {
				t.Fatalf("events %v, want %v", events, want)
			}
			// The CHECK-constrained shape of each state.
			switch now.Status {
			case "unread":
				if now.ClaimedAt != "" || now.LeaseUntil != "" || now.CompletedAt != "" {
					t.Errorf("unread keeps claim fields: %+v", now)
				}
			case "in_progress":
				if now.ClaimedAt == "" || now.LeaseUntil == "" || now.CompletedAt != "" {
					t.Errorf("in_progress fields: %+v", now)
				}
			case "done", "failed":
				if now.CompletedAt == "" {
					t.Errorf("finished without completed_at: %+v", now)
				}
			}
		})
	}
}

// TestClaimAnswers: the exact bodies the kit client reads (client.go
// ClaimBusMessage): a win is 200 {claimed:1}, a loss is 202 {claimed:0,
// status, claimed_by}, never a 409.
func TestClaimAnswers(t *testing.T) {
	e := newEnv(t)
	e.sendOK(env1("c1", "proj"))
	decode := func(w interface{ Bytes() []byte }) cockpitapi.BusClaimResponse {
		var r cockpitapi.BusClaimResponse
		if err := json.Unmarshal(w.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	w := e.claim(e.tokB, "c1", worker)
	mustStatus(t, w, 200)
	if r := decode(w.Body); r != (cockpitapi.BusClaimResponse{Claimed: 1, Status: "in_progress", ClaimedBy: worker}) {
		t.Fatalf("win: %+v", r)
	}
	w = e.claim(e.tokA, "c1", other)
	mustStatus(t, w, http.StatusAccepted)
	if r := decode(w.Body); r != (cockpitapi.BusClaimResponse{Claimed: 0, Status: "in_progress", ClaimedBy: worker}) {
		t.Fatalf("loss: %+v", r)
	}
	// A finished message answers the same way.
	mustStatus(t, e.complete(e.tokB, "c1", worker, "done"), 200)
	w = e.claim(e.tokA, "c1", other)
	mustStatus(t, w, http.StatusAccepted)
	if r := decode(w.Body); r != (cockpitapi.BusClaimResponse{Claimed: 0, Status: "done", ClaimedBy: worker}) {
		t.Fatalf("loss after done: %+v", r)
	}
}

// TestLease: claim sets the lease (default 900 s, or lease_seconds); it is
// report-only.
func TestLease(t *testing.T) {
	e := newEnv(t)
	e.sendOK(env1("l1", "p"), env1("l2", "p"))
	now := e.clock.Now()
	mustStatus(t, e.claim(e.tokB, "l1", worker), 200)
	got := e.one("l1")
	if got.ClaimedAt != stamp(now) || got.LeaseUntil != stamp(now.Add(defaultLeaseSeconds*time.Second)) {
		t.Errorf("default lease: %+v", got)
	}
	mustStatus(t, e.post(e.tokB, cockpitapi.RouteBusClaim, cockpitapi.BusClaimRequest{ID: "l2", Agent: worker, LeaseSeconds: 30}), 200)
	if got := e.one("l2"); got.LeaseUntil != stamp(now.Add(30*time.Second)) {
		t.Errorf("30 s lease: %+v", got)
	}
	// An hour on, nothing moved by itself.
	e.clock.Advance(time.Hour)
	if got := e.one("l2"); got.Status != "in_progress" || got.ClaimedBy != worker {
		t.Errorf("a passed lease moved the message: %+v", got)
	}
}

// TestStaleClaimantIsFenced: the claimant that released its claim, or lost it
// to a stale-lease release, can no longer complete; the new claimant can.
func TestStaleClaimantIsFenced(t *testing.T) {
	e := newEnv(t)
	e.sendOK(env1("f1", "p"))
	mustStatus(t, e.claim(e.tokB, "f1", worker), 200)
	mustStatus(t, e.release(e.tokB, "f1", worker), 200)
	mustStatus(t, e.claim(e.tokA, "f1", other), 200)
	w := e.complete(e.tokB, "f1", worker, "done")
	mustStatus(t, w, http.StatusConflict)
	if b := errorBody(t, w); !strings.Contains(b.Hint, other) {
		t.Errorf("the refusal does not say who holds the claim: %+v", b)
	}
	if got := e.one("f1"); got.Status != "in_progress" || got.ClaimedBy != other {
		t.Fatalf("a fenced completion changed the message: %+v", got)
	}
	mustStatus(t, e.complete(e.tokA, "f1", other, "done"), 200)
}

// TestCompleteFromUnreadIsTheOutboxPath: the kit's outbox sends a locally
// finished message and then completes it with its local claimant, or
// "redeliver-local-only" when it had none; the server never saw a claim.
func TestCompleteFromUnreadIsTheOutboxPath(t *testing.T) {
	e := newEnv(t)
	m := env1("ob1", "proj")
	e.sendOK(m)
	mustStatus(t, e.complete(e.tokA, "ob1", "redeliver-local-only", "failed"), 200)
	got := e.one("ob1")
	if got.Status != "failed" || got.ClaimedBy != "redeliver-local-only" || got.LastError != "n" {
		t.Fatalf("%+v", got)
	}
	// A retry of the whole redelivery (send, then complete) changes nothing.
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{m}), 200)
	mustStatus(t, e.complete(e.tokA, "ob1", "redeliver-local-only", "failed"), 200)
	if again := e.one("ob1"); again != got {
		t.Fatalf("a retry changed the message: %+v", again)
	}
	if ev := e.wakes.take(); len(ev) != 2 { // the send and the completion; the retry is silent
		t.Errorf("events %v", ev)
	}
}

// TestNotes: note is kept for a failure and dropped for done.
func TestNotes(t *testing.T) {
	e := newEnv(t)
	e.sendOK(env1("n1", "p"), env1("n2", "p"))
	mustStatus(t, e.post(e.tokB, cockpitapi.RouteBusComplete, cockpitapi.BusCompleteRequest{ID: "n1", Agent: worker, Outcome: "done", Note: "all fine"}), 200)
	mustStatus(t, e.post(e.tokB, cockpitapi.RouteBusComplete, cockpitapi.BusCompleteRequest{ID: "n2", Agent: worker, Outcome: "failed", Note: "it broke"}), 200)
	if got := e.one("n1"); got.LastError != "" {
		t.Errorf("done kept a note: %+v", got)
	}
	if got := e.one("n2"); got.LastError != "it broke" {
		t.Errorf("failed lost its note: %+v", got)
	}
}

// TestUnknownIDAndBadInputs: 404 for an unknown id on every action route,
// 400/413 for malformed ones; nothing changes.
func TestUnknownIDAndBadInputs(t *testing.T) {
	e := newEnv(t)
	e.sendOK(env1("known", "p"))
	long := strings.Repeat("a", 129)
	for _, c := range []struct {
		name, path string
		body       any
		want       int
	}{
		{"claim unknown", cockpitapi.RouteBusClaim, cockpitapi.BusClaimRequest{ID: "nope", Agent: "a"}, 404},
		{"complete unknown", cockpitapi.RouteBusComplete, cockpitapi.BusCompleteRequest{ID: "nope", Agent: "a", Outcome: "done"}, 404},
		{"release unknown", cockpitapi.RouteBusRelease, cockpitapi.BusReleaseRequest{ID: "nope", Agent: "a"}, 404},
		{"read unknown", cockpitapi.RouteBusRead, cockpitapi.BusReadRequest{IDs: []string{"nope"}}, 404},
		{"read known and unknown", cockpitapi.RouteBusRead, cockpitapi.BusReadRequest{IDs: []string{"known", "nope"}}, 404},
		{"claim no id", cockpitapi.RouteBusClaim, cockpitapi.BusClaimRequest{Agent: "a"}, 400},
		{"claim bad id", cockpitapi.RouteBusClaim, cockpitapi.BusClaimRequest{ID: "a b", Agent: "a"}, 400},
		{"claim no agent", cockpitapi.RouteBusClaim, cockpitapi.BusClaimRequest{ID: "known"}, 400},
		{"claim blank agent", cockpitapi.RouteBusClaim, cockpitapi.BusClaimRequest{ID: "known", Agent: "  "}, 400},
		{"claim long agent", cockpitapi.RouteBusClaim, cockpitapi.BusClaimRequest{ID: "known", Agent: long}, 400},
		{"claim agent with control", cockpitapi.RouteBusClaim, cockpitapi.BusClaimRequest{ID: "known", Agent: "a\x07b"}, 400},
		{"claim negative lease", cockpitapi.RouteBusClaim, map[string]any{"id": "known", "agent": "a", "lease_seconds": -1}, 400},
		{"claim lease over max", cockpitapi.RouteBusClaim, cockpitapi.BusClaimRequest{ID: "known", Agent: "a", LeaseSeconds: maxLeaseSeconds + 1}, 400},
		{"complete no outcome", cockpitapi.RouteBusComplete, cockpitapi.BusCompleteRequest{ID: "known", Agent: "a"}, 400},
		{"complete odd outcome", cockpitapi.RouteBusComplete, cockpitapi.BusCompleteRequest{ID: "known", Agent: "a", Outcome: "unread"}, 400},
		{"complete note too long", cockpitapi.RouteBusComplete, cockpitapi.BusCompleteRequest{ID: "known", Agent: "a", Outcome: "failed", Note: strings.Repeat("n", cockpitapi.BusMaxNoteBytes+1)}, 413},
		{"release no agent", cockpitapi.RouteBusRelease, cockpitapi.BusReleaseRequest{ID: "known"}, 400},
		{"read no ids", cockpitapi.RouteBusRead, cockpitapi.BusReadRequest{}, 400},
		{"read bad id", cockpitapi.RouteBusRead, cockpitapi.BusReadRequest{IDs: []string{"a b"}}, 400},
		{"read too many ids", cockpitapi.RouteBusRead, cockpitapi.BusReadRequest{IDs: manyIDs(cockpitapi.BusMaxReadIDs + 1)}, 400},
		{"claim not json", cockpitapi.RouteBusClaim, `{"id":`, 400},
		{"claim two values", cockpitapi.RouteBusClaim, `{"id":"known","agent":"a"} {}`, 400},
		{"claim body over the request cap", cockpitapi.RouteBusClaim, `{"id":"known","agent":"` + strings.Repeat("a", cockpitapi.MaxRequestBytes) + `"}`, 413},
	} {
		w := e.post(e.tokB, c.path, c.body)
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d (%s)", c.name, w.Code, c.want, w.Body.String())
			continue
		}
		errorBody(t, w)
	}
	if got := e.one("known"); got.Status != "unread" || got.ReadAt != "" {
		t.Errorf("a refused request changed a message: %+v", got)
	}
	if ev := e.wakes.take(); len(ev) != 1 { // only the first send
		t.Errorf("events %v", ev)
	}
}

func manyIDs(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("id-%d", i)
	}
	return out
}

// TestRead: read_at is set once and never moved; duplicates in one request
// count once; the reply counts what changed.
func TestRead(t *testing.T) {
	e := newEnv(t)
	e.sendOK(env1("r1", "p"), env1("r2", "p"))
	e.wakes.take()
	w := e.post(e.tokB, cockpitapi.RouteBusRead, cockpitapi.BusReadRequest{IDs: []string{"r1", "r1", "r2"}})
	mustStatus(t, w, 200)
	if !strings.Contains(w.Body.String(), `"marked":2`) {
		t.Errorf("reply %s", w.Body.String())
	}
	first := e.one("r1").ReadAt
	if first != stamp(e.clock.Now()) {
		t.Errorf("read_at %q", first)
	}
	if ev := e.wakes.take(); len(ev) != 2 {
		t.Errorf("events %v", ev)
	}
	e.clock.Advance(time.Minute)
	w = e.post(e.tokB, cockpitapi.RouteBusRead, cockpitapi.BusReadRequest{IDs: []string{"r1"}})
	mustStatus(t, w, 200)
	if !strings.Contains(w.Body.String(), `"marked":0`) || e.one("r1").ReadAt != first {
		t.Errorf("a second read moved read_at: %s", w.Body.String())
	}
	if ev := e.wakes.take(); len(ev) != 0 {
		t.Errorf("a repeat read published %v", ev)
	}
}

// TestReleaseClearsRead: a released message returns to the default inbox.
func TestReleaseClearsRead(t *testing.T) {
	e := newEnv(t)
	e.sendOK(env1("rc", "p"))
	mustStatus(t, e.claim(e.tokB, "rc", worker), 200)
	mustStatus(t, e.post(e.tokB, cockpitapi.RouteBusRead, cockpitapi.BusReadRequest{IDs: []string{"rc"}}), 200)
	if n := len(e.list("to_project=p").Messages); n != 0 {
		t.Fatalf("a read message is in the default inbox: %d", n)
	}
	mustStatus(t, e.release(e.tokB, "rc", worker), 200)
	if n := len(e.list("to_project=p").Messages); n != 1 {
		t.Fatalf("a released message is not back in the inbox: %d", n)
	}
}

// TestAdminActsOnTheStateRoutes: the admin tier satisfies the machine tier
// and uses the same fence (it has an agent string like anyone).
func TestAdminActsOnTheStateRoutes(t *testing.T) {
	e := newEnv(t)
	e.sendOK(env1("ad", "p"))
	mustStatus(t, e.claim(e.creds.admin, "ad", "ops"), 200)
	mustStatus(t, e.complete(e.creds.mach, "ad", "someone", "done"), http.StatusConflict)
	mustStatus(t, e.complete(e.creds.admin, "ad", "ops", "done"), 200)
}

// TestRefusalHintsNameTheRightAct: a refused release does not tell the
// caller that "only the claimant completes a message".
func TestRefusalHintsNameTheRightAct(t *testing.T) {
	e := newEnv(t)
	id := reach(t, e, sInProgress)
	w := e.release(e.tokA, id, other)
	mustStatus(t, w, http.StatusConflict)
	hint := errorBody(t, w).Hint
	if !strings.Contains(hint, "releases a claim") || strings.Contains(hint, "completes") || !strings.Contains(hint, worker) {
		t.Errorf("release hint %q", hint)
	}
	w = e.complete(e.tokA, id, other, "done")
	mustStatus(t, w, http.StatusConflict)
	if hint := errorBody(t, w).Hint; !strings.Contains(hint, "only the claimant completes") {
		t.Errorf("complete hint %q", hint)
	}
}

// TestActionBodiesAcceptTheContractsLimits: a claim, complete or read request
// that is within every contract limit is accepted however JSON encodes it. A
// note of BusMaxNoteBytes control characters is six bytes each on the wire
// (96 KiB), and the lane once capped these bodies at 64 KiB, which refused
// what a conforming client may send; the one whole-request cap
// (cockpitapi.MaxRequestBytes) is the only cap now. A claimant and a
// project of the contract's maximum length are accepted too.
func TestActionBodiesAcceptTheContractsLimits(t *testing.T) {
	e := newEnv(t)
	agent := strings.Repeat("g", cockpitapi.BusMaxAgentBytes)
	m := env1("lim1", strings.Repeat("p", cockpitapi.BusMaxProjectBytes))
	m.ToAgent, m.FromAgent = agent, agent
	e.sendOK(m)
	mustStatus(t, e.claim(e.tokA, "lim1", agent), 200)
	note := strings.Repeat("\x01", cockpitapi.BusMaxNoteBytes)
	req := cockpitapi.BusCompleteRequest{ID: "lim1", Agent: agent, Outcome: "failed", Note: note}
	if raw, _ := json.Marshal(req); len(raw) <= 64<<10 || len(raw) > cockpitapi.MaxRequestBytes {
		t.Fatalf("the complete request is %d bytes: not a case the old 64 KiB cap refused", len(raw))
	}
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusComplete, req), 200)
	if got := e.one("lim1"); got.Status != "failed" || got.LastError != note {
		t.Fatalf("the note was not stored whole: %d bytes, status %q", len(got.LastError), got.Status)
	}
	// One byte over the note limit is still refused.
	req.Note = note + "x"
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusComplete, req), http.StatusRequestEntityTooLarge)
	// BusMaxReadIDs ids of the longest length.
	var ids []string
	for i := 0; i < cockpitapi.BusMaxReadIDs; i++ {
		ids = append(ids, fmt.Sprintf("%0*d", maxIDBytes, i))
	}
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusRead, cockpitapi.BusReadRequest{IDs: ids}), 404) // unknown ids: a valid request
}
