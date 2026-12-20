package nodes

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
	"os"
	"runtime"
	"strconv"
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

// TestMain fails the package if a sessions activity flusher outlives the test
// servers: every test server is closed by its owner (Server.Close, then the
// service's final flush).
func TestMain(m *testing.M) {
	code := m.Run()
	deadline := time.Now().Add(2 * time.Second)
	for {
		buf := make([]byte, 1<<20)
		for {
			n := runtime.Stack(buf, true)
			if n < len(buf) {
				buf = buf[:n]
				break
			}
			buf = make([]byte, 2*len(buf))
		}
		n := strings.Count(string(buf), "session.(*activity).run(")
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			if code == 0 {
				fmt.Fprintf(os.Stderr, "FAIL: %d session activity flusher(s) outlived their test servers\n", n)
				code = 1
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	os.Exit(code)
}

// randSecret is a test credential generated at run time.
func randSecret(t testing.TB) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// clock is an injectable time source for the nodes lane.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)} }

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

// recorder is the test Publisher.
type recorder struct {
	mu     sync.Mutex
	events [][2]string
}

func (r *recorder) Publish(eventType, id string) {
	r.mu.Lock()
	r.events = append(r.events, [2]string{eventType, id})
	r.mu.Unlock()
}

func (r *recorder) take() [][2]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.events
	r.events = nil
	return out
}

// fakeContacts is a feature.Contacts with fixed answers.
type fakeContacts struct {
	mu  sync.Mutex
	m   map[string]feature.Contact
	err error
}

// set records a contact of an active machine; setRevoked one whose tokens are all revoked.
func (f *fakeContacts) set(id string, at time.Time) { f.put(id, at, true) }

func (f *fakeContacts) setRevoked(id string, at time.Time) { f.put(id, at, false) }

func (f *fakeContacts) put(id string, at time.Time, active bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.m == nil {
		f.m = map[string]feature.Contact{}
	}
	f.m[id] = feature.Contact{At: at, Active: active}
}

func (f *fakeContacts) LastContacts(context.Context) (map[string]feature.Contact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]feature.Contact{}
	for k, v := range f.m {
		out[k] = v
	}
	return out, f.err
}

const testOrigin = "http://127.0.0.1:8740"

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// env is one test server (the real router, the real verifier chain with
// static tokens, per-machine tokens and sessions, the sessions and nodes
// features) over one database in a data directory.
type env struct {
	t                        *testing.T
	dir                      string
	cfg                      config.Config
	db                       *store.DB
	clock                    *clock
	pub                      *recorder
	svc                      *session.Service
	tokens                   *session.Tokens
	srv                      *server.Server
	h                        http.Handler
	login, read, mach, admin string
	contacts                 feature.Contacts // the service, unless a test replaces it
	log                      *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func openDB(t testing.TB, dir string) *store.DB {
	t.Helper()
	db := storetest.Open(t, dir, store.MigrationSet{Owner: "session", FS: session.New(config.Config{}).Feature().Migrations},
		store.MigrationSet{Owner: "nodes", FS: Feature().Migrations})
	return db
}

type option func(*env)

// withContacts replaces the contacts seam (nil: none wired).
func withContacts(c feature.Contacts) option {
	return func(e *env) { e.contacts = c }
}

func newEnv(t *testing.T, opts ...option) *env {
	t.Helper()
	e := &env{t: t, clock: newClock(), pub: &recorder{}, log: &syncBuffer{}, dir: t.TempDir(),
		login: randSecret(t), read: randSecret(t), mach: randSecret(t), admin: randSecret(t)}
	e.start(opts...)
	return e
}

// start opens the database in e.dir and builds a server, as a (re)start does.
func (e *env) start(opts ...option) {
	t := e.t
	t.Helper()
	e.cfg = config.Config{
		Listen: "127.0.0.1:8740", DataDir: e.dir, Mode: cockpitapi.MetaModeFleet,
		LoginSecret: config.Secret(e.login), PublicOrigin: testOrigin,
		Sources:            map[string]string{"LOGIN_SECRET": config.SourceEnvironment},
		SessionIdleTimeout: config.DefaultSessionIdleTimeout, SessionMaxLifetime: config.DefaultSessionMaxLifetime,
	}
	e.db = openDB(t, e.dir)
	static, err := auth.NewStaticTokens(e.read, e.mach, e.admin)
	if err != nil {
		t.Fatal(err)
	}
	e.svc = session.New(e.cfg)
	if err := e.svc.Open(e.db); err != nil {
		t.Fatal(err)
	}
	vs := e.svc.Verifiers()
	e.tokens = vs[0].(*session.Tokens)
	e.contacts = e.svc
	for _, o := range opts {
		o(e)
	}
	srv, err := server.New(server.Options{
		Deps: feature.Deps{
			DB: e.db, Verifier: append(auth.Chain{static}, vs...), Config: e.cfg,
			Logger: slog.New(slog.NewJSONHandler(e.log, nil)), Publisher: e.pub, Contacts: e.contacts,
		},
		Features: []feature.Feature{e.svc.Feature(), newFeature(e.clock.Now)},
		Version:  "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	e.srv = srv
	e.h = srv.Handler()
	t.Cleanup(e.stop)
}

// stop is the owner's stop, in order: end the base context (the flusher
// stops), the final flush, then the database. Calling it twice is harmless.
func (e *env) stop() {
	if e.srv == nil {
		return
	}
	e.srv.Close()
	e.svc.Close()
	_ = e.db.Close()
	e.srv = nil
}

// restart stops the server and starts a new one on the same data directory.
func (e *env) restart(opts ...option) {
	e.stop()
	e.start(opts...)
}

// req describes one request.
type req struct {
	method, path, body string
	bearer, cookie     string
	origin             string
	chunked            bool // send the body without a declared length
}

func (e *env) do(q req) *httptest.ResponseRecorder {
	e.t.Helper()
	var body io.Reader
	if q.body != "" {
		body = strings.NewReader(q.body)
	}
	r := httptest.NewRequest(q.method, q.path, body)
	r.Host = "127.0.0.1:8740" // the loopback Host check admits the listen address
	if q.chunked {
		r.ContentLength = -1
	}
	if q.bearer != "" {
		r.Header.Set("Authorization", "Bearer "+q.bearer)
	}
	if q.cookie != "" {
		r.Header.Set("Cookie", session.CookieName(e.cfg.PublicOrigin)+"="+q.cookie)
	}
	if q.origin != "" {
		r.Header.Set("Origin", q.origin)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

// signIn signs in as a human and returns the session cookie's value.
func (e *env) signIn() string {
	e.t.Helper()
	b, _ := json.Marshal(cockpitapi.SessionRequest{LoginSecret: e.login})
	w := e.do(req{method: "POST", path: cockpitapi.RouteSession, body: string(b), origin: e.cfg.PublicOrigin})
	if w.Code != http.StatusNoContent {
		e.t.Fatalf("sign-in: %d %s", w.Code, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == session.CookieName(e.cfg.PublicOrigin) {
			return c.Value
		}
	}
	e.t.Fatal("no session cookie set")
	return ""
}

// issue issues a per-machine token bound to machineID.
func (e *env) issue(machineID string) string {
	e.t.Helper()
	_, tok, err := e.tokens.Issue(context.Background(), machineID)
	if err != nil {
		e.t.Fatal(err)
	}
	return tok
}

// pushDoc is a valid push for machineID (empty: the body omits it).
func pushDoc(machineID string) cockpitapi.NodePushRequest {
	return cockpitapi.NodePushRequest{
		Label: "workstation-1",
		Inventory: cockpitapi.NodeInventory{
			Version: 1, MachineID: machineID, OpskitVersion: "v0.1.0", Commit: "abc1234", OS: "linux", Arch: "amd64",
			UpdateCheck: &cockpitapi.InventoryUpdateCheck{
				CheckedAt: "2026-03-04T05:00:00Z", CurrentVersion: "v0.1.0", LatestVersion: "v0.2.0",
				ReleaseURL: "https://github.com/hive-controls/ops-kit/releases/tag/v0.2.0", UpdateAvailable: true,
			},
			Overlays:    []cockpitapi.OverlayInventory{{Name: "team", Enabled: true, Exists: true, HeadCommit: "def5678"}},
			Repos:       []cockpitapi.RepoInventory{{Slug: "alpha", Projection: "standard", Exists: true, UpdatedAt: "2026-03-04T04:00:00Z"}, {Slug: "beta", Exists: false}},
			CollectedAt: "2026-03-04T05:06:00Z",
		},
		Doctor: &cockpitapi.DoctorSummary{
			SchemaVersion: 1, GeneratedAt: "2026-03-04T05:05:00Z",
			Summary: cockpitapi.DoctorCounts{Total: 2, Pass: 1, Warn: 1},
			Checks: []cockpitapi.DoctorCheck{
				{ID: "cockpit.contract", Status: cockpitapi.DoctorStatusPass, Mechanism: cockpitapi.MechanismLive},
				{ID: "cockpit.stream", Status: cockpitapi.DoctorStatusWarn, Mechanism: cockpitapi.MechanismArmed},
			},
		},
	}
}

func mustJSON(t testing.TB, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// push posts doc with bearer and returns the response.
func (e *env) push(bearer string, doc cockpitapi.NodePushRequest) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: mustJSON(e.t, doc), bearer: bearer})
}

// mustPush posts doc with the admin token and fails unless it is accepted.
func (e *env) mustPush(doc cockpitapi.NodePushRequest) {
	e.t.Helper()
	if w := e.push(e.admin, doc); w.Code != http.StatusNoContent {
		e.t.Fatalf("push: %d %s", w.Code, w.Body.String())
	}
}

func (e *env) getNode(id string) (cockpitapi.Node, int) {
	e.t.Helper()
	w := e.do(req{method: "GET", path: cockpitapi.RouteFleetNodes + "/" + id, bearer: e.read})
	var n cockpitapi.Node
	if w.Code == http.StatusOK {
		decode(e.t, w.Body.Bytes(), &n)
	}
	return n, w.Code
}

func (e *env) list() []cockpitapi.Node {
	e.t.Helper()
	w := e.do(req{method: "GET", path: cockpitapi.RouteFleetNodes, bearer: e.read})
	if w.Code != http.StatusOK {
		e.t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	var l cockpitapi.NodeListResponse
	decode(e.t, w.Body.Bytes(), &l)
	return l.Nodes
}

func decode(t testing.TB, b []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("decode %q: %v", b, err)
	}
}

// errorBody checks that w is a non-2xx answer in the standard error shape
// and returns it.
func errorBody(t testing.TB, w *httptest.ResponseRecorder) cockpitapi.ErrorBody {
	t.Helper()
	if w.Code < 400 {
		t.Fatalf("status %d, want an error", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("error content type %q", ct)
	}
	var b cockpitapi.ErrorBody
	decode(t, w.Body.Bytes(), &b)
	if b.Error == "" {
		t.Fatalf("error body has no message: %s", w.Body.String())
	}
	return b
}

// rows counts the stored machines.
func (e *env) rows() int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRow("SELECT count(*) FROM nodes_inventory").Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func itoa(n int) string { return strconv.Itoa(n) }
