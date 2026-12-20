package memory

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/server"
	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

const (
	testOrigin = "http://127.0.0.1:8740"
	machineA   = "machine-a"
	machineB   = "machine-b"
)

// randSecret is a test credential generated at run time.
func randSecret(t testing.TB) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// clock is the lane's injectable time source.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// env is one real server (router, verifier chain, middleware, the sessions
// lane's credential profiles) over a real database.
type env struct {
	t     *testing.T
	dir   string
	db    *store.DB
	srv   *server.Server
	svc   *session.Service
	h     http.Handler
	clock *clock
	// labels is the node registry the lane reads machine labels from, as
	// internal/app wires it: machineA is labelled "Machine A", machineB has no
	// label. A test sets it with labels.set.
	labels *fakeLabels

	login, read, mach, admin string // static credentials and the login secret
	tokA, tokB               string // per-machine tokens for machineA and machineB
	closeOnce                sync.Once
}

// fakeLabels is a feature.Labels over a map, the stand-in for the node
// registry in this package's tests (the lane never imports the real one).
type fakeLabels struct {
	mu   sync.Mutex
	m    map[string]string
	err  error
	asks int
}

func (f *fakeLabels) set(machine, label string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m[machine] = label
}

func (f *fakeLabels) MachineLabels(_ context.Context, ids []string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asks++
	if f.err != nil {
		return nil, f.err
	}
	out := map[string]string{}
	for _, id := range ids {
		if l, ok := f.m[id]; ok {
			out[id] = l
		}
	}
	return out, nil
}

type envOpts struct {
	dir   string
	clock *clock
	tune  tuning // zero: the defaults
}

func openDB(t testing.TB, dir string, svc *session.Service) *store.DB {
	t.Helper()
	db := storetest.Open(t, dir, store.MigrationSet{Owner: "session", FS: svc.Feature().Migrations}, store.MigrationSet{Owner: "memory", FS: migrationsFS()})
	return db
}

func newEnv(t *testing.T) *env { return newEnvWith(t, envOpts{}) }

func newEnvWith(t *testing.T, o envOpts) *env {
	t.Helper()
	if o.dir == "" {
		o.dir = t.TempDir()
	}
	if o.clock == nil {
		o.clock = newClock()
	}
	d := defaultTuning()
	if o.tune.searchTimeout != 0 {
		d.searchTimeout = o.tune.searchTimeout
	}
	if o.tune.maxSearches != 0 {
		d.maxSearches = o.tune.maxSearches
	}
	if o.tune.perCaller != 0 {
		d.perCaller = o.tune.perCaller
	}
	if o.tune.slotWait != 0 {
		d.slotWait = o.tune.slotWait
	}
	d.work = o.tune.work
	if o.tune.answerBudget != 0 {
		d.answerBudget = o.tune.answerBudget
	}
	o.tune = d
	e := &env{t: t, dir: o.dir, clock: o.clock, labels: &fakeLabels{m: map[string]string{machineA: "Machine A"}}, login: randSecret(t), read: randSecret(t), mach: randSecret(t), admin: randSecret(t)}
	cfg := config.Config{
		Listen: "127.0.0.1:8740", DataDir: o.dir, Mode: cockpitapi.MetaModeFleet,
		LoginSecret: config.Secret(e.login), PublicOrigin: testOrigin,
		Sources:            map[string]string{"LOGIN_SECRET": config.SourceEnvironment},
		SessionIdleTimeout: config.DefaultSessionIdleTimeout, SessionMaxLifetime: config.DefaultSessionMaxLifetime,
	}
	e.svc = session.New(cfg)
	e.db = openDB(t, o.dir, e.svc)
	if err := e.svc.Open(e.db); err != nil {
		t.Fatal(err)
	}
	static, err := auth.NewStaticTokens(e.read, e.mach, e.admin)
	if err != nil {
		t.Fatal(err)
	}
	vs := e.svc.Verifiers()
	toks := vs[0].(*session.Tokens)
	issue := func(m string) string {
		_, tok, err := toks.Issue(context.Background(), m)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	e.tokA, e.tokB = issue(machineA), issue(machineB)
	srv, err := server.New(server.Options{
		Deps: feature.Deps{
			DB: e.db, Verifier: append(auth.Chain{static}, vs...), Config: cfg,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Labels: e.labels,
		},
		Features: []feature.Feature{e.svc.Feature(), newFeature(o.clock.Now, o.tune)},
		Version:  "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	e.srv, e.h = srv, srv.Handler()
	t.Cleanup(e.close)
	return e
}

// close stops the server's base context and the sessions flusher, then
// closes the database. Safe to call more than once.
func (e *env) close() {
	e.closeOnce.Do(func() {
		e.srv.Close()
		e.svc.Close()
		_ = e.db.Close()
	})
}

type req struct {
	method, path string
	body         string
	bearer       string
	cookie       string
	origin       string
	headers      map[string]string
}

func (e *env) do(q req) *httptest.ResponseRecorder {
	e.t.Helper()
	var body io.Reader
	if q.body != "" {
		body = strings.NewReader(q.body)
	}
	r := httptest.NewRequest(q.method, q.path, body)
	r.Host = "127.0.0.1:8740"
	if q.bearer != "" {
		r.Header.Set("Authorization", "Bearer "+q.bearer)
	}
	if q.cookie != "" {
		r.Header.Set("Cookie", session.CookieName(testOrigin)+"="+q.cookie)
	}
	if q.origin != "" {
		r.Header.Set("Origin", q.origin)
	}
	for k, v := range q.headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

// signIn returns a human session cookie value.
func (e *env) signIn() string {
	e.t.Helper()
	b, _ := json.Marshal(map[string]string{"login_secret": e.login})
	w := e.do(req{method: "POST", path: cockpitapi.RouteSession, body: string(b), origin: testOrigin})
	if w.Code != http.StatusNoContent {
		e.t.Fatalf("sign-in: %d %s", w.Code, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == session.CookieName(testOrigin) {
			return c.Value
		}
	}
	e.t.Fatal("no session cookie")
	return ""
}

// pushRaw posts a body as the given bearer.
func (e *env) pushRaw(bearer, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do(req{method: "POST", path: cockpitapi.RouteMemory, body: body, bearer: bearer})
}

// push posts one entry as a one-element array.
func (e *env) push(bearer string, pe cockpitapi.MemoryPushEntry) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.pushRaw(bearer, mustJSON(e.t, []cockpitapi.MemoryPushEntry{pe}))
}

func mustJSON(t testing.TB, v any) string {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf) // "<" stays one byte: a request is sized by its wire bytes
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(buf.String())
}

// entry builds a pushed entry the way the kit's PushMemory does.
func entry(id, title string) cockpitapi.MemoryPushEntry {
	return cockpitapi.MemoryPushEntry{
		ID: id, OriginID: id, TopType: "memory", Subtype: "decision", Action: "decision", Summary: title,
		ContentHash: "h-" + id + "-" + fmt.Sprint(len(title)) + title, CreatedAt: "2026-05-30T10:00:00Z",
		MachineID: machineA, MachineLabel: "Machine A",
	}
}

// search runs a search as the read credential.
func (e *env) search(rawQuery string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do(req{method: "GET", path: cockpitapi.RouteMemorySearch + "?" + rawQuery, bearer: e.read})
}

func decodeHits(t testing.TB, w *httptest.ResponseRecorder) []cockpitapi.FleetMemoryHit {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("search: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Results []cockpitapi.FleetMemoryHit `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
	if resp.Results == nil {
		t.Fatalf("results is null, want an array: %s", w.Body.String())
	}
	return resp.Results
}

func ids(hits []cockpitapi.FleetMemoryHit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.ID
	}
	return out
}

func mustStatus(t testing.TB, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("status %d, want %d: %s", w.Code, want, w.Body.String())
	}
}

// errorBody asserts the standard error shape and returns it.
func errorBody(t testing.TB, w *httptest.ResponseRecorder) cockpitapi.ErrorBody {
	t.Helper()
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("error content type %q", ct)
	}
	var eb cockpitapi.ErrorBody
	dec := json.NewDecoder(bytes.NewReader(w.Body.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&eb); err != nil || eb.Error == "" {
		t.Fatalf("not the error shape: %q (%v)", w.Body.String(), err)
	}
	return eb
}

func (e *env) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRow(query, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}
