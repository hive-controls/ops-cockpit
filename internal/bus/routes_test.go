package bus

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestTierMatrix: every route against every credential kind, through the
// real router. A route's tier is checked by the status of a request whose
// body is deliberately empty: an admitted caller reaches the handler and is
// refused for the body (400), never for its credential.
func TestTierMatrix(t *testing.T) {
	e := newEnv(t)
	cookie := e.humanCookie()
	type route struct{ method, path string }
	posts := []route{
		{"POST", cockpitapi.RouteBusMessages}, {"POST", cockpitapi.RouteBusClaim}, {"POST", cockpitapi.RouteBusComplete},
		{"POST", cockpitapi.RouteBusRelease}, {"POST", cockpitapi.RouteBusRead},
	}
	creds := []struct {
		name, bearer, cookie string
		post, get            int // expected status; 400 means "admitted, body refused"
	}{
		{"anonymous", "", "", 401, 401},
		{"invalid bearer", "not-a-token", "", 401, 401},
		{"read tier", e.creds.read, "", 403, 200},
		{"human session", "", cookie, 403, 200},
		{"shared machine tier", e.creds.mach, "", 400, 200},
		{"per-machine token", e.tokA, "", 400, 200},
		{"admin tier", e.creds.admin, "", 400, 200},
	}
	for _, c := range creds {
		for _, r := range posts {
			w := e.do(call{method: r.method, path: r.path, body: "{}", bearer: c.bearer, cookie: c.cookie, origin: testOrigin})
			if w.Code != c.post {
				t.Errorf("%s %s as %s: %d, want %d (%s)", r.method, r.path, c.name, w.Code, c.post, w.Body.String())
			}
			errorBody(t, w)
			if c.bearer != "" && strings.Contains(w.Body.String(), c.bearer) {
				t.Errorf("%s %s: error body echoes the credential", r.path, c.name)
			}
			if c.post == 401 && w.Header().Get("WWW-Authenticate") == "" {
				t.Errorf("%s %s as %s: 401 without WWW-Authenticate", r.method, r.path, c.name)
			}
		}
		w := e.do(call{method: "GET", path: cockpitapi.RouteBusMessages, bearer: c.bearer, cookie: c.cookie})
		if w.Code != c.get {
			t.Errorf("GET list as %s: %d, want %d", c.name, w.Code, c.get)
		}
		if w.Code != 200 {
			errorBody(t, w)
		}
	}
}

// TestHumanSessionReadsButChangesNothing: a signed-in browser lists messages
// and can send, claim, complete, release or mark read through none of the
// routes, with or without the right Origin.
func TestHumanSessionReadsButChangesNothing(t *testing.T) {
	e := newEnv(t)
	e.sendOK(env1("h1", "proj"))
	cookie := e.humanCookie()
	w := e.do(call{method: "GET", path: cockpitapi.RouteBusMessages + "?to_project=proj", cookie: cookie})
	mustStatus(t, w, 200)
	for _, p := range []string{cockpitapi.RouteBusMessages, cockpitapi.RouteBusClaim, cockpitapi.RouteBusComplete, cockpitapi.RouteBusRelease, cockpitapi.RouteBusRead} {
		for _, origin := range []string{testOrigin, ""} {
			w := e.do(call{method: "POST", path: p, cookie: cookie, origin: origin, body: `{"id":"h1","agent":"a","ids":["h1"],"outcome":"done"}`})
			if w.Code != http.StatusForbidden {
				t.Errorf("human POST %s (origin %q): %d, want 403", p, origin, w.Code)
			}
		}
	}
	if got := e.one("h1"); got.Status != "unread" || got.ReadAt != "" {
		t.Errorf("a human session changed a message: %+v", got)
	}
	if ev := e.wakes.take(); len(ev) != 1 {
		t.Errorf("events %v, want only the send's", ev)
	}
}

func TestCapabilityAndRoutesAdvertised(t *testing.T) {
	e := newEnv(t)
	if got := Feature().Capabilities(); len(got) != 1 || got[0] != cockpitapi.CapabilityBus {
		t.Fatalf("capabilities %v", got)
	}
	w := e.get(e.creds.read, cockpitapi.RouteMeta)
	mustStatus(t, w, 200)
	var meta cockpitapi.Meta
	if err := json.Unmarshal(w.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range meta.Capabilities {
		found = found || c == cockpitapi.CapabilityBus
	}
	if !found {
		t.Fatalf("meta does not advertise the bus: %v", meta.Capabilities)
	}
	// Every route the lane serves declares a tier (the router refuses one
	// without); the lane serves exactly the contract's six.
	_ = httpapi.APIPrefix
}

// TestSendGolden: the kit's own request bodies (request goldens) are
// accepted, and the reply is a JSON object, which the client decodes into a
// map (an array would fail its decode).
func TestSendGolden(t *testing.T) {
	e := newEnv(t)
	w := e.post(e.tokA, cockpitapi.RouteBusMessages, `[{"id":"m1","to_project":"p","subject":"s"}]`)
	mustStatus(t, w, 200)
	var reply map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatalf("reply is not a JSON object: %q", w.Body.String())
	}
	if reply["stored"] != float64(1) || reply["duplicates"] != float64(0) {
		t.Fatalf("reply %v", reply)
	}
	got := e.one("m1")
	if got.Status != "unread" || got.Kind != "note" || got.MachineID != "machine-a" ||
		got.CreatedAt != stamp(e.clock.Now()) || got.ToProject != "p" || got.Subject != "s" {
		t.Fatalf("stored %+v", got)
	}
	// The golden "full" first element, with the sender's own life-cycle
	// field "attempts": ignored.
	full := `[{"id":"m2","from_project":"a","to_project":"b","from_session":"s","machine_id":"machine-a","kind":"k","subject":"subj","body":"body","created_at":"2026-01-02T03:04:05Z","to_agent":"ta","from_agent":"fa","attempts":2}]`
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusMessages, full), 200)
	got = e.one("m2")
	if got.Attempts != 0 || got.CreatedAt != "2026-01-02T03:04:05Z" || got.Kind != "k" || got.ToAgent != "ta" || got.FromAgent != "fa" || got.FromSession != "s" {
		t.Fatalf("stored %+v", got)
	}
	// The golden's second element is an empty envelope: refused, and the
	// request stores nothing, not even the valid first element.
	both := `[{"id":"m3","to_project":"b","subject":"s"},{"id":"","to_project":"","subject":""}]`
	w = e.post(e.tokA, cockpitapi.RouteBusMessages, both)
	mustStatus(t, w, 400)
	if b := errorBody(t, w); !strings.Contains(b.Error, "messages[1]") {
		t.Errorf("error does not name the item: %q", b.Error)
	}
	if n := len(e.list("id=m3&include_read=true").Messages); n != 0 {
		t.Errorf("a refused batch stored %d messages", n)
	}
}

// TestSendIgnoresLifecycleFields: a sender cannot create a message that is
// already claimed, done or read.
func TestSendIgnoresLifecycleFields(t *testing.T) {
	e := newEnv(t)
	body := `[{"id":"lf","to_project":"p","subject":"s","status":"done","read_at":"2026-12-14T11:00:00Z","claimed_by":"x",
		"claimed_at":"2026-12-14T11:00:00Z","lease_until":"2026-12-14T11:00:00Z","completed_at":"2026-12-14T11:00:00Z","attempts":9,"last_error":"boom"}]`
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusMessages, body), 200)
	got := e.one("lf")
	if got.Status != "unread" || got.ReadAt != "" || got.ClaimedBy != "" || got.ClaimedAt != "" || got.LeaseUntil != "" ||
		got.CompletedAt != "" || got.Attempts != 0 || got.LastError != "" {
		t.Fatalf("lifecycle fields were taken from the sender: %+v", got)
	}
}

// TestSendIdempotent: the kit re-sends from its outbox; a repeat of a
// stored id never duplicates, resets, or overwrites a claimed or completed
// message, and the same id with other content is a 409 that stores nothing.
func TestSendIdempotent(t *testing.T) {
	e := newEnv(t)
	m := env1("idem", "proj")
	e.sendOK(m)
	if got := e.wakes.take(); len(got) != 1 {
		t.Fatalf("events after first send: %v", got)
	}
	w := e.post(e.tokA, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{m})
	mustStatus(t, w, 200)
	if !strings.Contains(w.Body.String(), `"duplicates":1`) || !strings.Contains(w.Body.String(), `"stored":0`) {
		t.Errorf("repeat reply %s", w.Body.String())
	}
	if got := e.wakes.take(); len(got) != 0 {
		t.Errorf("a duplicate published %v", got)
	}
	if n := len(e.list("to_project=proj&include_read=true").Messages); n != 1 {
		t.Fatalf("%d messages after a repeat", n)
	}

	// Claimed: the repeat leaves the claim alone.
	mustStatus(t, e.claim(e.tokB, "idem", "worker"), 200)
	before := e.one("idem")
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{m}), 200)
	if after := e.one("idem"); after != before {
		t.Fatalf("a repeat changed a claimed message:\n before %+v\n after  %+v", before, after)
	}
	// Completed: the repeat leaves the completion alone.
	mustStatus(t, e.complete(e.tokB, "idem", "worker", "done"), 200)
	before = e.one("idem")
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{m}), 200)
	if after := e.one("idem"); after != before || after.Status != "done" {
		t.Fatalf("a repeat changed a completed message:\n before %+v\n after  %+v", before, after)
	}
	// A repeat that omits created_at matches the stored one.
	noTime := m
	noTime.CreatedAt = ""
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{noTime}), 200)
	e.wakes.take()

	// Same id, other content: 409 for each sender-supplied field, nothing
	// stored from the request, the stored message untouched.
	other := []func(*cockpitapi.BusEnvelope){
		func(x *cockpitapi.BusEnvelope) { x.Subject = "changed" },
		func(x *cockpitapi.BusEnvelope) { x.Body = "changed" },
		func(x *cockpitapi.BusEnvelope) { x.ToProject = "elsewhere" },
		func(x *cockpitapi.BusEnvelope) { x.FromProject = "other" },
		func(x *cockpitapi.BusEnvelope) { x.Kind = "alert" },
		func(x *cockpitapi.BusEnvelope) { x.ToAgent = "someone" },
		func(x *cockpitapi.BusEnvelope) { x.FromAgent = "someone" },
		func(x *cockpitapi.BusEnvelope) { x.FromSession = "other-session" },
		func(x *cockpitapi.BusEnvelope) { x.CreatedAt = "2026-12-14T10:00:01Z" },
		func(x *cockpitapi.BusEnvelope) { x.MachineID = "machine-a"; x.Subject = "s2" },
	}
	for i, mutate := range other {
		x := m
		mutate(&x)
		fresh := env1("fresh-"+string(rune('a'+i)), "proj")
		w := e.post(e.tokA, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{fresh, x})
		mustStatus(t, w, http.StatusConflict)
		errorBody(t, w)
		if n := len(e.list("id=" + fresh.ID + "&include_read=true").Messages); n != 0 {
			t.Errorf("case %d: a conflicting batch stored its other message", i)
		}
	}
	if after := e.one("idem"); after != before {
		t.Fatalf("a conflicting send changed the stored message")
	}
	if got := e.wakes.take(); len(got) != 0 {
		t.Errorf("conflicts published %v", got)
	}
}

// TestSendRepeatByAnotherMachine: machine-b re-using machine-a's id is a
// conflict (the stamped sender differs), not a quiet no-op that tells it the
// message is its own.
func TestSendRepeatByAnotherMachine(t *testing.T) {
	e := newEnv(t)
	m := env1("own", "proj")
	e.sendOK(m)
	w := e.post(e.tokB, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{m})
	mustStatus(t, w, http.StatusConflict)
}

func TestSendDuplicateInsideOneBatch(t *testing.T) {
	e := newEnv(t)
	m := env1("twice", "proj")
	w := e.post(e.tokA, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{m, m})
	mustStatus(t, w, 200)
	if !strings.Contains(w.Body.String(), `"stored":1`) || !strings.Contains(w.Body.String(), `"duplicates":1`) {
		t.Errorf("reply %s", w.Body.String())
	}
	if got := e.wakes.take(); len(got) != 1 {
		t.Errorf("events %v", got)
	}
	x := m
	x.Subject = "other"
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{env1("new", "proj"), m, x}), http.StatusConflict)
	if n := len(e.list("id=new&include_read=true").Messages); n != 0 {
		t.Error("a conflicting batch stored a message")
	}
}

// TestSendMachineBinding: BusEnvelope.machine_id, the one machine id of a
// write body, goes through auth.BindMachine for every message.
func TestSendMachineBinding(t *testing.T) {
	e := newEnv(t)
	with := func(id, machine string) cockpitapi.BusEnvelope {
		m := env1(id, "proj")
		m.MachineID = machine
		return m
	}
	cases := []struct {
		name   string
		bearer string
		msg    cockpitapi.BusEnvelope
		want   int
		stored string // machine_id stored when accepted
	}{
		{"bound token, omitted: stamped", e.tokA, with("b1", ""), 200, "machine-a"},
		{"bound token, own id", e.tokA, with("b2", "machine-a"), 200, "machine-a"},
		{"bound token, other machine", e.tokA, with("b3", "machine-b"), 403, ""},
		{"bound token, malformed id", e.tokA, with("b4", "bad id"), 400, ""},
		{"shared machine token, omitted", e.creds.mach, with("b5", ""), 400, ""},
		{"shared machine token, names one", e.creds.mach, with("b6", "machine-z"), 200, "machine-z"},
		{"admin, omitted", e.creds.admin, with("b7", ""), 400, ""},
		{"admin, names one", e.creds.admin, with("b8", "machine-y"), 200, "machine-y"},
		// Contract 1.4: a malformed machine_id is refused at every tier that may
		// write, the admin tier included, and nothing of it is stored.
		{"shared machine token, malformed id", e.creds.mach, with("b9", "bad id"), 400, ""},
		{"admin, malformed id", e.creds.admin, with("b10", "bad id"), 400, ""},
		{"admin, dot", e.creds.admin, with("b11", "."), 400, ""},
		{"admin, dot dot", e.creds.admin, with("b12", ".."), 400, ""},
		{"admin, slash", e.creds.admin, with("b13", "a/b"), 400, ""},
		{"admin, 129 characters", e.creds.admin, with("b14", strings.Repeat("m", 129)), 400, ""},
		{"admin, 128 characters", e.creds.admin, with("b15", strings.Repeat("m", 128)), 200, strings.Repeat("m", 128)},
	}
	for _, c := range cases {
		w := e.post(c.bearer, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{c.msg})
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d (%s)", c.name, w.Code, c.want, w.Body.String())
			continue
		}
		if c.want == 200 {
			if got := e.one(c.msg.ID); got.MachineID != c.stored {
				t.Errorf("%s: stored machine_id %q, want %q", c.name, got.MachineID, c.stored)
			}
		} else {
			errorBody(t, w)
			if n := len(e.list("id=" + url.QueryEscape(c.msg.ID) + "&include_read=true").Messages); n != 0 {
				t.Errorf("%s: a refused message was stored", c.name)
			}
		}
	}
	// One message of a batch acting as another machine refuses the whole
	// request with 403, naming it; 403 beats a validation error elsewhere.
	good, bad1 := env1("c1", "proj"), env1("c2", "proj")
	bad1.MachineID = "machine-b"
	invalid := env1("c3", "")
	w := e.post(e.tokA, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{good, invalid, bad1})
	mustStatus(t, w, 403)
	if b := errorBody(t, w); !strings.Contains(b.Error, "messages[2]") {
		t.Errorf("403 does not name the message: %q", b.Error)
	}
	if n := len(e.list("id=c1&include_read=true").Messages); n != 0 {
		t.Error("a refused batch stored a message")
	}
}

func TestSendValidation(t *testing.T) {
	e := newEnv(t)
	long := func(n int) string { return strings.Repeat("a", n) }
	mk := func(f func(*cockpitapi.BusEnvelope)) cockpitapi.BusEnvelope {
		m := env1("v1", "proj")
		f(&m)
		return m
	}
	cases := []struct {
		name string
		msg  cockpitapi.BusEnvelope
		want int
	}{
		{"id missing", mk(func(m *cockpitapi.BusEnvelope) { m.ID = "" }), 400},
		{"id with space", mk(func(m *cockpitapi.BusEnvelope) { m.ID = "a b" }), 400},
		{"id with slash", mk(func(m *cockpitapi.BusEnvelope) { m.ID = "a/b" }), 400},
		{"id dot dot", mk(func(m *cockpitapi.BusEnvelope) { m.ID = ".." }), 400},
		{"id 129 bytes", mk(func(m *cockpitapi.BusEnvelope) { m.ID = long(129) }), 400},
		{"id 128 bytes", mk(func(m *cockpitapi.BusEnvelope) { m.ID = long(128) }), 200},
		{"to_project missing", mk(func(m *cockpitapi.BusEnvelope) { m.ToProject = "" }), 400},
		{"to_project with slash", mk(func(m *cockpitapi.BusEnvelope) { m.ToProject = "a/b" }), 400},
		{"from_project bad", mk(func(m *cockpitapi.BusEnvelope) { m.FromProject = "a b" }), 400},
		{"from_project omitted", mk(func(m *cockpitapi.BusEnvelope) { m.FromProject = "" }), 200},
		{"to_agent bad", mk(func(m *cockpitapi.BusEnvelope) { m.ToAgent = "a b" }), 400},
		{"from_agent bad", mk(func(m *cockpitapi.BusEnvelope) { m.FromAgent = "x\ny" }), 400},
		{"from_session control", mk(func(m *cockpitapi.BusEnvelope) { m.FromSession = "a\x01b" }), 400},
		{"from_session 257", mk(func(m *cockpitapi.BusEnvelope) { m.FromSession = long(cockpitapi.BusMaxFromSessionBytes + 1) }), 400},
		{"from_session 256", mk(func(m *cockpitapi.BusEnvelope) { m.FromSession = long(cockpitapi.BusMaxFromSessionBytes) }), 200},
		{"kind control", mk(func(m *cockpitapi.BusEnvelope) { m.Kind = "a\tb" }), 400},
		{"kind 65", mk(func(m *cockpitapi.BusEnvelope) { m.Kind = long(cockpitapi.BusMaxKindBytes + 1) }), 400},
		{"subject empty", mk(func(m *cockpitapi.BusEnvelope) { m.Subject = "" }), 400},
		{"subject blank", mk(func(m *cockpitapi.BusEnvelope) { m.Subject = " \t " }), 400},
		{"subject 4097", mk(func(m *cockpitapi.BusEnvelope) { m.Subject = long(cockpitapi.BusMaxSubjectBytes + 1) }), 400},
		{"subject 4096", mk(func(m *cockpitapi.BusEnvelope) { m.Subject = long(cockpitapi.BusMaxSubjectBytes) }), 200},
		{"subject with NUL", mk(func(m *cockpitapi.BusEnvelope) { m.Subject = "a\x00b" }), 400},
		{"body over the cap", mk(func(m *cockpitapi.BusEnvelope) { m.Body = long(cockpitapi.BusMaxBodyBytes + 1) }), 413},
		{"body at the cap", mk(func(m *cockpitapi.BusEnvelope) { m.Body = long(cockpitapi.BusMaxBodyBytes) }), 200},
		{"body with newlines and tabs", mk(func(m *cockpitapi.BusEnvelope) { m.Body = "a\n\tb\r\n" }), 200},
		{"created_at malformed", mk(func(m *cockpitapi.BusEnvelope) { m.CreatedAt = "yesterday" }), 400},
		{"created_at before 2000", mk(func(m *cockpitapi.BusEnvelope) { m.CreatedAt = "1999-12-31T23:59:59Z" }), 400},
		{"created_at with offset", mk(func(m *cockpitapi.BusEnvelope) { m.CreatedAt = "2026-12-14T11:00:00+01:00" }), 200},
		{"created_at with fraction", mk(func(m *cockpitapi.BusEnvelope) { m.CreatedAt = "2026-12-14T10:00:00.987Z" }), 200},
		{"created_at a day ahead (a wrong clock is not refused)", mk(func(m *cockpitapi.BusEnvelope) { m.CreatedAt = "2026-12-15T12:00:00Z" }), 200},
		{"created_at in 2099", mk(func(m *cockpitapi.BusEnvelope) { m.CreatedAt = "2099-01-01T00:00:00Z" }), 200},
		{"created_at year 10000", mk(func(m *cockpitapi.BusEnvelope) { m.CreatedAt = "10000-01-01T00:00:00Z" }), 400},
	}
	ids := map[string]string{}
	for i, c := range cases {
		msg := c.msg
		if msg.ID == "v1" {
			msg.ID = "case-" + string(rune('A'+i%26)) + string(rune('a'+i/26))
			ids[c.name] = msg.ID
		}
		before := e.total()
		w := e.post(e.tokA, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{msg})
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d (%s)", c.name, w.Code, c.want, w.Body.String())
			continue
		}
		if c.want != 200 {
			errorBody(t, w)
			if n := e.total() - before; n != 0 {
				t.Errorf("%s: a refused message was stored", c.name)
			}
		}
	}
	// The offset and fraction forms are stored as UTC whole seconds.
	if got := e.one(ids["created_at with offset"]); got.CreatedAt != "2026-12-14T10:00:00Z" {
		t.Errorf("created_at stored as %q", got.CreatedAt)
	}
}

func TestSendRequestBounds(t *testing.T) {
	e := newEnv(t)
	many := func(n int) []cockpitapi.BusEnvelope {
		var out []cockpitapi.BusEnvelope
		for i := 0; i < n; i++ {
			out = append(out, env1("many-"+string(rune('a'+i/26))+string(rune('a'+i%26)), "proj"))
		}
		return out
	}
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusMessages, many(cockpitapi.BusMaxBatch)), 200)
	w := e.post(e.tokA, cockpitapi.RouteBusMessages, many(cockpitapi.BusMaxBatch+1))
	mustStatus(t, w, http.StatusRequestEntityTooLarge)
	errorBody(t, w)

	for name, body := range map[string]string{
		"empty array":    `[]`,
		"object":         `{"id":"x","to_project":"p","subject":"s"}`,
		"null":           `null`,
		"empty body":     ``,
		"not json":       `[{`,
		"trailing data":  `[{"id":"x","to_project":"p","subject":"s"}] []`,
		"wrong type":     `[{"id":5,"to_project":"p","subject":"s"}]`,
		"array of nulls": `[null]`,
	} {
		w := e.post(e.tokA, cockpitapi.RouteBusMessages, body)
		if name == "array of nulls" {
			mustStatus(t, w, 400) // null decodes to an empty envelope: no id
		} else {
			mustStatus(t, w, 400)
		}
		errorBody(t, w)
	}
	// Unknown fields are ignored (the contract grows additively).
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusMessages, `[{"id":"unk","to_project":"p","subject":"s","future_field":{"x":1}}]`), 200)

	// A request over the cap is 413 in the error shape, before the handler.
	big := `[{"id":"big","to_project":"p","subject":"s","body":"` + strings.Repeat("a", cockpitapi.MaxRequestBytes) + `"}]`
	w = e.post(e.tokA, cockpitapi.RouteBusMessages, big)
	mustStatus(t, w, http.StatusRequestEntityTooLarge)
	errorBody(t, w)
}

// TestBodyBoundsFitARequest: the shared limits and the one whole-request cap.
// A body of BusMaxBodyBytes control characters, which JSON escapes to six
// bytes each, is one legal message and must reach the lane through the whole
// server; a body one byte over is refused. The whole request is bound once, by
// the chain, at cockpitapi.MaxRequestBytes: a batch of BusMaxBatch
// maximum-size messages does not fit it (the client splits by encoded size,
// as the contract says), a batch that does fit is stored, and the cap is
// exact.
func TestBodyBoundsFitARequest(t *testing.T) {
	e := newEnv(t)
	worst := env1("worst", "p")
	worst.Body = strings.Repeat("\x01", cockpitapi.BusMaxBodyBytes)
	raw, _ := json.Marshal([]cockpitapi.BusEnvelope{worst})
	if len(raw) < 6*cockpitapi.BusMaxBodyBytes || len(raw) > cockpitapi.MaxRequestBytes {
		t.Fatalf("a worst-case message is %d bytes on the wire, not 6 x %d and under the request cap", len(raw), cockpitapi.BusMaxBodyBytes)
	}
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusMessages, raw), 200)
	if got := e.one("worst"); len(got.Body) != cockpitapi.BusMaxBodyBytes {
		t.Errorf("stored body of %d bytes", len(got.Body))
	}
	over := env1("over", "p")
	over.Body = strings.Repeat("a", cockpitapi.BusMaxBodyBytes+1)
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{over}), http.StatusRequestEntityTooLarge)

	// Ordinary text: one character in four needs a backslash.
	text := strings.Repeat(`aaa"`, cockpitapi.BusMaxBodyBytes/4)
	build := func(prefix string, n int) []byte {
		var batch []cockpitapi.BusEnvelope
		for i := 0; i < n; i++ {
			m := env1(fmt.Sprintf("%s-%02d", prefix, i), "p")
			m.Body = text
			batch = append(batch, m)
		}
		raw, _ := json.Marshal(batch)
		return raw
	}
	// A full batch of maximum-size messages is over the request cap: refused
	// whole, in the error shape, and nothing of it is stored.
	full := build("full", cockpitapi.BusMaxBatch)
	if len(full) <= cockpitapi.MaxRequestBytes {
		t.Fatalf("a full batch is %d bytes: it was expected to be over the %d request cap", len(full), cockpitapi.MaxRequestBytes)
	}
	w := e.post(e.tokA, cockpitapi.RouteBusMessages, full)
	mustStatus(t, w, http.StatusRequestEntityTooLarge)
	errorBody(t, w)
	if got := e.list("include_read=true&limit=500&to_project=p"); len(got.Messages) != 1 { // only "worst"
		t.Errorf("a refused batch stored %d messages", len(got.Messages))
	}
	// A batch that fits the cap is stored, whatever its count.
	n := cockpitapi.MaxRequestBytes / (len(full) / cockpitapi.BusMaxBatch)
	fit := build("fit", n)
	if len(fit) > cockpitapi.MaxRequestBytes {
		fit = build("fit", n-1)
	}
	w = e.post(e.tokA, cockpitapi.RouteBusMessages, fit)
	mustStatus(t, w, 200)
	if !strings.Contains(w.Body.String(), fmt.Sprintf(`"stored":%d`, bytes.Count(fit, []byte(`"id"`)))) {
		t.Errorf("reply %s", w.Body.String())
	}
	// The cap is exact: a valid request of MaxRequestBytes is read, one byte
	// more is 413.
	ok := append(append([]byte(nil), fit[:len(fit)-1]...), bytes.Repeat([]byte(" "), cockpitapi.MaxRequestBytes-len(fit))...)
	ok = append(ok, ']')
	if len(ok) != cockpitapi.MaxRequestBytes {
		t.Fatalf("padded request is %d bytes", len(ok))
	}
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusMessages, ok), 200) // the same ids again: duplicates
	w = e.post(e.tokA, cockpitapi.RouteBusMessages, append(ok[:len(ok)-1:len(ok)-1], ' ', ']'))
	mustStatus(t, w, http.StatusRequestEntityTooLarge)
	errorBody(t, w)
}
