package memory

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestTierMatrix: every route against every credential kind.
func TestTierMatrix(t *testing.T) {
	e := newEnv(t)
	cookie := e.signIn()
	seed := entry("seed-1", "Seeded entry about widgets")
	mustStatus(t, e.push(e.tokA, seed), http.StatusCreated)

	type cred struct {
		name, bearer, cookie string
	}
	creds := []cred{
		{"none", "", ""}, {"invalid bearer", "ocm_" + randSecret(t), ""}, {"unknown bearer", randSecret(t), ""},
		{"read", e.read, ""}, {"machine static", e.mach, ""}, {"machine bound", e.tokA, ""},
		{"admin", e.admin, ""}, {"human", "", cookie},
	}
	routes := []struct {
		name, method, path, body string
		want                     map[string]int
	}{
		{"push", "POST", cockpitapi.RouteMemory, "", map[string]int{
			"none": 401, "invalid bearer": 401, "unknown bearer": 401, "read": 403,
			"machine static": 201, "machine bound": 201, "admin": 201, "human": 403,
		}},
		{"search", "GET", cockpitapi.RouteMemorySearch + "?q=widgets", "", map[string]int{
			"none": 401, "invalid bearer": 401, "unknown bearer": 401, "read": 200,
			"machine static": 200, "machine bound": 200, "admin": 200, "human": 200,
		}},
		{"get", "GET", cockpitapi.RouteMemory + "/seed-1", "", map[string]int{
			"none": 401, "invalid bearer": 401, "unknown bearer": 401, "read": 200,
			"machine static": 200, "machine bound": 200, "admin": 200, "human": 200,
		}},
	}
	for _, rt := range routes {
		for _, c := range creds {
			t.Run(rt.name+"/"+c.name, func(t *testing.T) {
				// The unbound machine token and admin must name the machine; the
				// push body carries machineA, which a bound machineA token accepts.
				q := req{method: rt.method, path: rt.path, body: rt.body, bearer: c.bearer, cookie: c.cookie}
				if rt.name == "push" { // a new entry per credential, so each success is a create
					q.body = mustJSON(t, []cockpitapi.MemoryPushEntry{entry("matrix-"+strings.ReplaceAll(c.name, " ", "-"), "Matrix entry")})
				}
				if c.cookie != "" && rt.method == "POST" {
					q.origin = testOrigin // the cookie passes the origin check; the tier still refuses it
				}
				w := e.do(q)
				if w.Code != rt.want[c.name] {
					t.Fatalf("status %d, want %d: %s", w.Code, rt.want[c.name], w.Body.String())
				}
				if w.Code >= 300 {
					errorBody(t, w)
				}
				if strings.Contains(w.Body.String(), c.bearer) && c.bearer != "" {
					t.Fatal("the response echoes a credential")
				}
			})
		}
	}
}

func TestMethodsNotServed(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct{ method, path string }{
		{"PUT", cockpitapi.RouteMemory}, {"GET", cockpitapi.RouteMemory}, {"DELETE", cockpitapi.RouteMemory},
		{"POST", cockpitapi.RouteMemorySearch}, {"POST", cockpitapi.RouteMemory + "/some-id"},
		{"DELETE", cockpitapi.RouteMemory + "/some-id"}, {"PUT", cockpitapi.RouteMemory + "/some-id"},
	} {
		w := e.do(req{method: c.method, path: c.path, bearer: e.admin})
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: %d, want 405: %s", c.method, c.path, w.Code, w.Body.String())
			continue
		}
		errorBody(t, w)
	}
}

func TestCapabilitiesAdvertised(t *testing.T) {
	e := newEnv(t)
	w := e.do(req{method: "GET", path: cockpitapi.RouteMeta, bearer: e.read})
	mustStatus(t, w, 200)
	var m cockpitapi.Meta
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, c := range m.Capabilities {
		have[c] = true
	}
	if !have[cockpitapi.CapabilityMemory] || !have[cockpitapi.CapabilityMemorySearchFTS] {
		t.Fatalf("capabilities %v lack memory and memory.search.fts", m.Capabilities)
	}
}

func getEntry(t *testing.T, e *env, id string) cockpitapi.MemoryEntry {
	t.Helper()
	w := e.do(req{method: "GET", path: cockpitapi.RouteMemory + "/" + id, bearer: e.read})
	mustStatus(t, w, 200)
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content type %q", ct)
	}
	var me cockpitapi.MemoryEntry
	if err := json.Unmarshal(w.Body.Bytes(), &me); err != nil {
		t.Fatal(err)
	}
	return me
}

type stamps struct{ received, updated int64 }

func (e *env) stamps(id string) stamps {
	e.t.Helper()
	var s stamps
	if err := e.db.QueryRow("SELECT received_ms, updated_ms FROM memory_entries WHERE id = ?", id).Scan(&s.received, &s.updated); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func TestPushCreateUpdateAndNoOp(t *testing.T) {
	e := newEnv(t)
	pe := entry("e-1", "Use WAL for the store")
	pe.Narrative = "short summary"
	pe.Body = "SQLite in WAL mode lets readers proceed during a write."
	pe.Repo = "ops-cockpit"
	pe.Tags = []string{"sqlite", "wal"}
	pe.Scope, pe.Runtime, pe.ThreadID = "project", "claude", "thread-9"
	w := e.push(e.tokA, pe)
	mustStatus(t, w, 201)
	if w.Body.Len() != 0 {
		t.Fatalf("the contract defines no reply body, got %q", w.Body.String())
	}
	first := e.stamps("e-1")

	got := getEntry(t, e, "e-1")
	want := cockpitapi.MemoryEntry{
		ID: "e-1", OriginID: "e-1", ContentHash: pe.ContentHash, Title: pe.Summary, Repo: "ops-cockpit",
		Summary: pe.Summary, Narrative: pe.Narrative, Body: pe.Body, TopType: "memory", Action: "decision",
		MachineID: machineA, MachineLabel: "Machine A", CreatedAt: "2026-05-30T10:00:00Z", Kind: "decision",
		Tags: []string{"sqlite", "wal"},
	}
	if a, b := mustJSON(t, got), mustJSON(t, want); a != b {
		t.Fatalf("entry\n got  %s\n want %s", a, b)
	}

	// The very same push: 200, and nothing changes, not even a timestamp.
	e.clock.Advance(time.Hour)
	w = e.push(e.tokA, pe)
	mustStatus(t, w, 200)
	if w.Body.Len() != 0 {
		t.Fatalf("reply body %q", w.Body.String())
	}
	if s := e.stamps("e-1"); s != first {
		t.Fatalf("a no-op push changed timestamps: %+v -> %+v", first, s)
	}
	if got := getEntry(t, e, "e-1"); mustJSON(t, got) != mustJSON(t, want) {
		t.Fatalf("a no-op push changed the entry: %s", mustJSON(t, got))
	}

	// The kit's content_hash covers only title, summary and body, so a change
	// to anything else arrives with the SAME hash and must still be stored.
	for _, c := range []struct {
		name   string
		mutate func(*cockpitapi.MemoryPushEntry)
		check  func(cockpitapi.MemoryEntry) bool
	}{
		{"tags only (same count)", func(p *cockpitapi.MemoryPushEntry) { p.Tags = []string{"sqlite", "changed"} }, func(g cockpitapi.MemoryEntry) bool { return len(g.Tags) == 2 && g.Tags[1] == "changed" }},
		{"tags only (fewer)", func(p *cockpitapi.MemoryPushEntry) { p.Tags = []string{"changed"} }, func(g cockpitapi.MemoryEntry) bool { return len(g.Tags) == 1 && g.Tags[0] == "changed" }},
		{"repo only", func(p *cockpitapi.MemoryPushEntry) { p.Repo = "elsewhere" }, func(g cockpitapi.MemoryEntry) bool { return g.Repo == "elsewhere" }},
		{"label only", func(p *cockpitapi.MemoryPushEntry) { p.MachineLabel = "Renamed" }, func(cockpitapi.MemoryEntry) bool {
			return e.count("SELECT count(*) FROM memory_entries WHERE id = 'e-1' AND machine_label = 'Renamed'") == 1 // stored, not served
		}},
		{"kind only", func(p *cockpitapi.MemoryPushEntry) { p.Subtype, p.Action = "note", "note" }, func(g cockpitapi.MemoryEntry) bool { return g.Kind == "note" && g.Action == "note" }},
	} {
		before := e.stamps("e-1")
		e.clock.Advance(time.Hour)
		ch := pe
		c.mutate(&ch)
		if ch.ContentHash != pe.ContentHash {
			t.Fatal("the test must keep the hash")
		}
		mustStatus(t, e.push(e.tokA, ch), 200)
		if g := getEntry(t, e, "e-1"); !c.check(g) {
			t.Fatalf("%s: the change was lost: %s", c.name, mustJSON(t, g))
		}
		if after := e.stamps("e-1"); after.updated == before.updated {
			t.Fatalf("%s: updated_ms did not move", c.name)
		}
		// Back to the original, for the next case.
		mustStatus(t, e.push(e.tokA, pe), 200)
	}
	first = e.stamps("e-1")

	// A different hash from the owner replaces the entry; received stays, updated moves.
	up := pe
	up.ContentHash = "new-hash"
	up.Summary = "Use WAL and a busy timeout"
	up.Body = "Changed body about checkpoints."
	up.Tags = []string{"sqlite"}
	e.clock.Advance(time.Hour)
	w = e.push(e.tokA, up)
	mustStatus(t, w, 200)
	s := e.stamps("e-1")
	if s.received != first.received || s.updated == first.updated {
		t.Fatalf("stamps after update %+v (first %+v)", s, first)
	}
	if g := getEntry(t, e, "e-1"); g.Summary != up.Summary || g.Body != up.Body || len(g.Tags) != 1 {
		t.Fatalf("not replaced: %+v", g)
	}
	// The index followed the rows.
	if n := len(decodeHits(t, e.search("q=checkpoints"))); n != 1 {
		t.Fatalf("new text: %d hits", n)
	}
	if n := len(decodeHits(t, e.search("q=readers"))); n != 0 {
		t.Fatalf("old text still found: %d hits", n)
	}
	if n := e.count("SELECT count(*) FROM memory_entries"); n != 1 {
		t.Fatalf("%d rows", n)
	}
}

// TestContentHashIsOpaque: the pusher's content_hash is stored and returned
// and decides nothing, whether empty, repeated, or forged.
func TestContentHashIsOpaque(t *testing.T) {
	e := newEnv(t)
	// The owner pushes different text under one hash (or none): replaced each time.
	pe := entry("opaque-1", "First text")
	pe.ContentHash = ""
	mustStatus(t, e.push(e.tokA, pe), 201)
	pe.Summary = "Second text"
	mustStatus(t, e.push(e.tokA, pe), 200)
	if g := getEntry(t, e, "opaque-1"); g.Summary != "Second text" {
		t.Fatalf("an empty hash was treated as a match: %+v", g)
	}
	pe.ContentHash = "same"
	mustStatus(t, e.push(e.tokA, pe), 200)
	pe.Summary = "Third text, same hash"
	mustStatus(t, e.push(e.tokA, pe), 200)
	if g := getEntry(t, e, "opaque-1"); g.Summary != "Third text, same hash" || g.ContentHash != "same" {
		t.Fatalf("a repeated hash was treated as a match: %+v", g)
	}

	// Another machine cannot turn A's real push into a no-op by pushing first
	// with the hash A will send: A's push is refused (B owns the id), never
	// "unchanged", and B's text stays what is served.
	forged := entry("opaque-2", "B's text under A's future hash")
	forged.MachineID, forged.ContentHash = machineB, "the-hash-a-will-send"
	mustStatus(t, e.push(e.tokB, forged), 201)
	real := entry("opaque-2", "A's real text")
	real.ContentHash = "the-hash-a-will-send"
	w := e.push(e.tokA, real)
	mustStatus(t, w, 409)
	if g := getEntry(t, e, "opaque-2"); g.Summary != forged.Summary || g.MachineID != machineB {
		t.Fatalf("%+v", g)
	}
}

func TestSerializedFields(t *testing.T) {
	e := newEnv(t)
	pe := cockpitapi.MemoryPushEntry{ID: "min-1", Summary: "Only a title", MachineID: machineA}
	mustStatus(t, e.push(e.tokA, pe), 201)
	var raw map[string]any
	w := e.do(req{method: "GET", path: cockpitapi.RouteMemory + "/min-1", bearer: e.read})
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	// created_at is always present (the receipt time when none was pushed);
	// empty fields are omitted.
	for _, k := range []string{"id", "title", "summary", "machine_id", "created_at"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("missing %s: %v", k, raw)
		}
	}
	for _, k := range []string{"tags", "body", "narrative", "repo", "kind", "superseded_by", "project"} {
		if _, ok := raw[k]; ok {
			t.Errorf("empty field %s present: %v", k, raw)
		}
	}
	if raw["created_at"] != "2026-06-01T12:00:00Z" {
		t.Errorf("created_at %v, want the receipt time", raw["created_at"])
	}
}

func TestBindingRule(t *testing.T) {
	e := newEnv(t)
	for i, c := range []struct {
		name, bearer, machine string
		want                  int
		stored                string
	}{
		{"bound, empty body machine: stamped", e.tokA, "", 201, machineA},
		{"bound, same machine", e.tokA, machineA, 201, machineA},
		{"bound, other machine", e.tokA, machineB, 403, ""},
		{"bound, malformed machine", e.tokA, "bad machine!", 400, ""},
		{"unbound token, empty machine", e.mach, "", 400, ""},
		{"unbound token, names a machine", e.mach, "machine-z", 201, "machine-z"},
		{"admin, empty machine", e.admin, "", 400, ""},
		{"admin, names a machine", e.admin, "machine-y", 201, "machine-y"},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := fmt.Sprintf("bind-%d", i)
			pe := entry(id, "Binding test "+c.name)
			pe.MachineID = c.machine
			w := e.push(c.bearer, pe)
			mustStatus(t, w, c.want)
			if c.want >= 300 {
				errorBody(t, w)
				if e.count("SELECT count(*) FROM memory_entries WHERE id = ?", id) != 0 {
					t.Fatal("a refused push stored something")
				}
				return
			}
			if got := getEntry(t, e, id).MachineID; got != c.stored {
				t.Fatalf("stored machine %q, want %q", got, c.stored)
			}
		})
	}
}

// TestCrossMachineOverwrite: the entry id is owned by the machine that
// pushed it first.
func TestCrossMachineOverwrite(t *testing.T) {
	e := newEnv(t)
	a := entry("shared-1", "Written by machine A")
	a.Body = "A's history"
	mustStatus(t, e.push(e.tokA, a), 201)
	before := getEntry(t, e, "shared-1")
	stampsBefore := e.stamps("shared-1")

	// B pushes different content under A's id: refused, nothing changes.
	b := entry("shared-1", "Rewritten by machine B")
	b.MachineID = machineB
	b.Body = "B rewrites A"
	w := e.push(e.tokB, b)
	mustStatus(t, w, 409)
	errorBody(t, w)
	if strings.Contains(w.Body.String(), machineA) {
		t.Fatalf("the refusal names the owner: %s", w.Body.String())
	}
	if got := getEntry(t, e, "shared-1"); mustJSON(t, got) != mustJSON(t, before) {
		t.Fatalf("entry changed: %s", mustJSON(t, got))
	}
	// Nor can the admin tier take an id over by naming another machine...
	mustStatus(t, e.push(e.admin, b), 409)
	// ...nor the unbound machine token.
	mustStatus(t, e.push(e.mach, b), 409)
	if e.stamps("shared-1") != stampsBefore {
		t.Fatal("a refused push changed timestamps")
	}

	// B pushing A's exact content is not a no-op (B is another machine): refused too.
	same := a
	same.MachineID = machineB
	mustStatus(t, e.push(e.tokB, same), 409)
	if got := getEntry(t, e, "shared-1"); got.MachineID != machineA || got.Body != "A's history" {
		t.Fatalf("a push by B changed the entry: %+v", got)
	}
	// A repeating itself is the no-op.
	mustStatus(t, e.push(e.tokA, a), 200)
	if e.stamps("shared-1") != stampsBefore {
		t.Fatal("a repeated push changed timestamps")
	}

	// The owner may replace its own entry, as itself or as admin naming it.
	a2 := a
	a2.ContentHash, a2.Body = "a-new-hash", "A's revised history"
	mustStatus(t, e.push(e.tokA, a2), 200)
	a3 := a2
	a3.ContentHash, a3.Body = "a-newer-hash", "A again, via admin"
	mustStatus(t, e.push(e.admin, a3), 200)
	if got := getEntry(t, e, "shared-1"); got.Body != "A again, via admin" || got.MachineID != machineA {
		t.Fatalf("%+v", got)
	}
}

func TestConcurrentPushOfOneNewID(t *testing.T) {
	e := newEnv(t)
	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pe := entry("race-1", "racing writer")
			tok, m := e.tokA, machineA
			if i%2 == 1 {
				tok, m = e.tokB, machineB
			}
			pe.MachineID, pe.ContentHash, pe.Body = m, "hash-"+m+string(rune('a'+i)), "writer "+m
			codes[i] = e.push(tok, pe).Code
		}()
	}
	wg.Wait()
	created := 0
	for i, c := range codes {
		if c == 201 {
			created++
		}
		if c != 201 && c != 200 && c != 409 {
			t.Errorf("writer %d: %d", i, c)
		}
	}
	if created != 1 {
		t.Fatalf("%d writers created the entry: %v", created, codes)
	}
	// Whoever won owns it; the other machine's pushes were 409.
	owner := getEntry(t, e, "race-1").MachineID
	for i, c := range codes {
		m := machineA
		if i%2 == 1 {
			m = machineB
		}
		if m != owner && c != 409 {
			t.Errorf("non-owner writer %d got %d", i, c)
		}
	}
}

func TestPushShape(t *testing.T) {
	e := newEnv(t)
	one := mustJSON(t, entry("shape-ok", "fine"))
	for _, c := range []struct {
		name, body string
		want       int
	}{
		{"zero elements", `[]`, 400},
		{"two elements", "[" + one + "," + one + "]", 400},
		{"bare object", one, 400},
		{"null", `null`, 400},
		{"empty body", ``, 400},
		{"not json", `not json`, 400},
		{"trailing data", "[" + one + "] x", 400},
		{"two arrays", "[" + one + "][" + one + "]", 400},
		{"empty element", `[{}]`, 400},
		{"null element", `[null]`, 400},
		{"id of the wrong type", `[{"id":5,"summary":"x"}]`, 400},
		{"tags of the wrong type", `[{"id":"t","summary":"x","tags":"a"}]`, 400},
		{"one element", "[" + one + "]", 201},
		{"trailing whitespace", "[" + one + "]  \n", 200},
		{"unknown fields are ignored", `[{"id":"shape-unk","summary":"x","machine_id":"machine-a","future_field":{"a":1},"score":9}]`, 201},
		{"null tags", `[{"id":"shape-null","summary":"x","tags":null}]`, 201},
		{"empty tags", `[{"id":"shape-empty","summary":"x","tags":[]}]`, 201},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := e.pushRaw(e.tokA, c.body)
			mustStatus(t, w, c.want)
			if c.want >= 300 {
				errorBody(t, w)
			}
		})
	}
}

func TestPushValidation(t *testing.T) {
	e := newEnv(t)
	long := func(n int) string { return strings.Repeat("a", n) }
	for _, c := range []struct {
		name   string
		mutate func(*cockpitapi.MemoryPushEntry)
		want   int
	}{
		{"missing id", func(p *cockpitapi.MemoryPushEntry) { p.ID = "" }, 400},
		{"reserved id search", func(p *cockpitapi.MemoryPushEntry) { p.ID = "search" }, 400},
		{"dot id", func(p *cockpitapi.MemoryPushEntry) { p.ID = "." }, 400},
		{"dotdot id", func(p *cockpitapi.MemoryPushEntry) { p.ID = ".." }, 400},
		{"leading hyphen id", func(p *cockpitapi.MemoryPushEntry) { p.ID = "-x" }, 400},
		{"slash id", func(p *cockpitapi.MemoryPushEntry) { p.ID = "a/b" }, 400},
		{"space id", func(p *cockpitapi.MemoryPushEntry) { p.ID = "a b" }, 400},
		{"non-ascii id", func(p *cockpitapi.MemoryPushEntry) { p.ID = "idé" }, 400},
		{"newline id", func(p *cockpitapi.MemoryPushEntry) { p.ID = "a\nb" }, 400},
		{"id 128", func(p *cockpitapi.MemoryPushEntry) { p.ID = long(128) }, 201},
		{"id 129", func(p *cockpitapi.MemoryPushEntry) { p.ID = long(129) }, 400},
		{"searching is a fine id", func(p *cockpitapi.MemoryPushEntry) { p.ID = "searching" }, 201},
		{"Search is a fine id", func(p *cockpitapi.MemoryPushEntry) { p.ID = "Search" }, 201},
		{"colon at plus tilde id", func(p *cockpitapi.MemoryPushEntry) { p.ID = "room-briefing:a@b+c~d.e_f" }, 201},
		{"no content", func(p *cockpitapi.MemoryPushEntry) { p.Summary, p.Narrative, p.Body = "  ", "", "\n" }, 400},
		{"body only", func(p *cockpitapi.MemoryPushEntry) { p.Summary, p.Narrative, p.Body = "", "", "just a body" }, 201},
		{"NUL in body", func(p *cockpitapi.MemoryPushEntry) { p.Body = "a\x00b" }, 400},
		{"NUL in tag", func(p *cockpitapi.MemoryPushEntry) { p.Tags = []string{"a\x00"} }, 400},
		{"NUL in id", func(p *cockpitapi.MemoryPushEntry) { p.ID = "a\x00b" }, 400},
		{"unparsable created_at is accepted", func(p *cockpitapi.MemoryPushEntry) { p.CreatedAt = "yesterday" }, 201},
		{"bad machine id", func(p *cockpitapi.MemoryPushEntry) { p.MachineID = "no spaces allowed" }, 400},
	} {
		t.Run(c.name, func(t *testing.T) {
			pe := entry("val-"+strings.ReplaceAll(c.name, " ", "-"), "validation "+c.name)
			c.mutate(&pe)
			w := e.push(e.admin, pe)
			mustStatus(t, w, c.want)
			if c.want >= 300 {
				errorBody(t, w)
			}
		})
	}
}

func TestPushBounds(t *testing.T) {
	e := newEnv(t)
	rep := func(n int) string { return strings.Repeat("x", n) }
	for _, c := range []struct {
		name   string
		mutate func(*cockpitapi.MemoryPushEntry)
		want   int
	}{
		{"summary at limit", func(p *cockpitapi.MemoryPushEntry) { p.Summary = rep(cockpitapi.MemoryMaxSummaryBytes) }, 201},
		{"summary over", func(p *cockpitapi.MemoryPushEntry) { p.Summary = rep(cockpitapi.MemoryMaxSummaryBytes + 1) }, 413},
		{"narrative at limit", func(p *cockpitapi.MemoryPushEntry) { p.Narrative = rep(cockpitapi.MemoryMaxNarrativeBytes) }, 201},
		{"narrative over", func(p *cockpitapi.MemoryPushEntry) { p.Narrative = rep(cockpitapi.MemoryMaxNarrativeBytes + 1) }, 413},
		{"body at limit", func(p *cockpitapi.MemoryPushEntry) { p.Body = rep(cockpitapi.MemoryMaxBodyBytes) }, 201},
		{"body over", func(p *cockpitapi.MemoryPushEntry) { p.Body = rep(cockpitapi.MemoryMaxBodyBytes + 1) }, 413},
		{"repo over", func(p *cockpitapi.MemoryPushEntry) { p.Repo = rep(cockpitapi.MemoryMaxRepoBytes + 1) }, 413},
		{"label over", func(p *cockpitapi.MemoryPushEntry) { p.MachineLabel = rep(maxLabelBytes + 1) }, 413},
		{"kind over", func(p *cockpitapi.MemoryPushEntry) { p.Subtype = rep(maxKindBytes + 1) }, 413},
		{"action over", func(p *cockpitapi.MemoryPushEntry) { p.Action = rep(maxKindBytes + 1) }, 413},
		{"hash over", func(p *cockpitapi.MemoryPushEntry) { p.ContentHash = rep(maxHashBytes + 1) }, 413},
		{"created_at over", func(p *cockpitapi.MemoryPushEntry) { p.CreatedAt = rep(maxCreatedAtBytes + 1) }, 413},
		{"thread_id over (not stored, still bounded)", func(p *cockpitapi.MemoryPushEntry) { p.ThreadID = rep(cockpitapi.MemoryMaxOtherBytes + 1) }, 413},
		{"origin_id over", func(p *cockpitapi.MemoryPushEntry) { p.OriginID = rep(maxIDBytes + 1) }, 413},
		{"tags at limit", func(p *cockpitapi.MemoryPushEntry) {
			for i := 0; i < cockpitapi.MemoryMaxTags; i++ {
				p.Tags = append(p.Tags, rep(cockpitapi.MemoryMaxTagBytes))
			}
		}, 201},
		{"too many tags", func(p *cockpitapi.MemoryPushEntry) {
			for i := 0; i <= cockpitapi.MemoryMaxTags; i++ {
				p.Tags = append(p.Tags, "t")
			}
		}, 413},
		{"tag over", func(p *cockpitapi.MemoryPushEntry) { p.Tags = []string{rep(cockpitapi.MemoryMaxTagBytes + 1)} }, 413},
	} {
		t.Run(c.name, func(t *testing.T) {
			pe := entry("bound-"+strings.NewReplacer(" ", "-", "(", "", ")", "", ",", "").Replace(c.name), "bounds")
			c.mutate(&pe)
			w := e.push(e.tokA, pe)
			mustStatus(t, w, c.want)
			if c.want >= 300 {
				errorBody(t, w)
			}
		})
	}

	// The whole body: over the one request cap (the middleware's), declared
	// or chunked, is 413 in the error shape.
	huge := `[{"id":"huge","summary":"x","body":"` + strings.Repeat("y", cockpitapi.MaxRequestBytes+10) + `"}]`
	w := e.pushRaw(e.tokA, huge)
	mustStatus(t, w, 413)
	errorBody(t, w)
	r := e.do(req{method: "POST", path: cockpitapi.RouteMemory, bearer: e.tokA, body: huge, headers: map[string]string{"Content-Length": "-1"}})
	if r.Code != 413 {
		t.Fatalf("unknown-length oversize body: %d %s", r.Code, r.Body.String())
	}
	if e.count("SELECT count(*) FROM memory_entries WHERE id = 'huge'") != 0 {
		t.Fatal("an oversize push stored something")
	}
}

// TestMaxFieldsFitTheClientCap: an entry at every bound, with the worst JSON
// escaping, stays under the kit client's 4 MiB response cap, singly and 100
// at a time in a search answer.
func TestMaxFieldsFitTheClientCap(t *testing.T) {
	e := newEnv(t)
	const clientCap = 4 << 20
	// "<" is one byte on the wire and six (\u003c) in a JSON response: the worst
	// expansion a stored character can have.
	ctl := func(n int) string { return strings.Repeat("<", n) }
	for i := 0; i < 120; i++ {
		pe := entry("fat-"+string(rune('a'+i%26))+string(rune('a'+i/26)), "")
		pe.Summary = "needle " + ctl(cockpitapi.MemoryMaxSummaryBytes-7)
		pe.Narrative, pe.Body = ctl(cockpitapi.MemoryMaxNarrativeBytes), ctl(cockpitapi.MemoryMaxBodyBytes)
		pe.Repo, pe.MachineLabel, pe.Subtype, pe.Action, pe.TopType = ctl(cockpitapi.MemoryMaxRepoBytes), ctl(maxLabelBytes), ctl(maxKindBytes), ctl(maxKindBytes), ctl(maxKindBytes)
		pe.ContentHash = ctl(maxHashBytes)
		for j := 0; j < cockpitapi.MemoryMaxTags; j++ {
			pe.Tags = append(pe.Tags, ctl(cockpitapi.MemoryMaxTagBytes))
		}
		if w := e.push(e.tokA, pe); w.Code != 201 {
			t.Fatalf("push %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	w := e.do(req{method: "GET", path: cockpitapi.RouteMemory + "/fat-aa", bearer: e.read})
	mustStatus(t, w, 200)
	if w.Body.Len() >= clientCap {
		t.Fatalf("one entry is %d bytes, over the client's cap", w.Body.Len())
	}
	w = e.search("q=needle&limit=100")
	mustStatus(t, w, 200)
	if w.Body.Len() >= clientCap {
		t.Fatalf("a search answer is %d bytes, over the client's cap", w.Body.Len())
	}
	hits := decodeHits(t, w)
	if len(hits) == 0 || len(hits) >= 100 {
		t.Fatalf("%d hits: the byte budget should have cut the worst case short without emptying it", len(hits))
	}
}

func TestStoredContentIsNotInterpreted(t *testing.T) {
	e := newEnv(t)
	pe := entry("hostile-1", `<script>alert(1)</script> {"a":1} \u0000 ' OR 1=1 --`)
	pe.Body = "<img src=x onerror=alert(1)>\n\"quoted\" \\ back slash 😀"
	pe.Tags = []string{`"; DROP TABLE memory_entries; --`}
	mustStatus(t, e.push(e.tokA, pe), 201)
	w := e.do(req{method: "GET", path: cockpitapi.RouteMemory + "/hostile-1", bearer: e.read})
	mustStatus(t, w, 200)
	if ct := w.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("content type %q", ct)
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("no nosniff")
	}
	if got := getEntry(t, e, "hostile-1"); got.Summary != pe.Summary || got.Body != pe.Body || got.Tags[0] != pe.Tags[0] {
		t.Fatalf("the content did not round-trip: %+v", got)
	}
}
