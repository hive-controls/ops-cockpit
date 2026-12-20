package bus

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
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

// randSecret is a test credential generated at run time.
func randSecret(t testing.TB) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// clock is an injectable time source.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)} }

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

// wakes records the wake events the lane publishes.
type wakes struct {
	mu     sync.Mutex
	events []string // "type:id"
	// hook, when set, runs in Publish after the event is recorded, as a
	// subscriber woken by the event would.
	hook func(eventType, id string)
}

func (w *wakes) Publish(eventType, id string) {
	w.mu.Lock()
	w.events = append(w.events, eventType+":"+id)
	hook := w.hook
	w.mu.Unlock()
	if hook != nil {
		hook(eventType, id)
	}
}

// take returns and clears the recorded events.
func (w *wakes) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.events
	w.events = nil
	return out
}

const testOrigin = "http://127.0.0.1:8740"

// creds are the run-time credentials of a test server; a restart reuses them.
type creds struct{ login, read, mach, admin string }

func newCreds(t testing.TB) creds {
	return creds{login: randSecret(t), read: randSecret(t), mach: randSecret(t), admin: randSecret(t)}
}

// env is one test server: the real router, middleware chain and verifier
// chain (static tier tokens, per-machine tokens, human sessions), the
// sessions lane for the credentials, and the bus lane under test.
type env struct {
	t     *testing.T
	dir   string
	cfg   config.Config
	creds creds
	db    *store.DB
	clock *clock
	wakes *wakes
	sess  *session.Service
	srv   *server.Server
	h     http.Handler
	log   *syncBuffer
	// verifier is the credential chain of the server above.
	verifier auth.Verifier
	svcOpts  []option
	tokA     string // per-machine token bound to machine-a
	tokB     string // per-machine token bound to machine-b
	once     sync.Once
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

type envOption func(*env)

// withServiceOptions builds the bus lane with the given service options.
func withServiceOptions(opts ...option) envOption {
	return func(e *env) { e.svcOpts = opts }
}

// inDir runs the server on an existing data directory with the given
// credentials and clock: a restart of the same server.
func inDir(dir string, c creds, clk *clock) envOption {
	return func(e *env) { e.dir, e.creds, e.clock = dir, c, clk }
}

func newEnv(t *testing.T, opts ...envOption) *env {
	t.Helper()
	e := &env{t: t, wakes: &wakes{}, log: &syncBuffer{}}
	for _, o := range opts {
		o(e)
	}
	if e.dir == "" {
		e.dir, e.creds = t.TempDir(), newCreds(t)
	}
	if e.clock == nil {
		e.clock = newClock()
	}
	e.cfg = config.Config{
		Listen: "127.0.0.1:8740", DataDir: e.dir, Mode: cockpitapi.MetaModeFleet,
		LoginSecret: config.Secret(e.creds.login), PublicOrigin: testOrigin,
		Sources:            map[string]string{"LOGIN_SECRET": config.SourceEnvironment},
		SessionIdleTimeout: config.DefaultSessionIdleTimeout, SessionMaxLifetime: config.DefaultSessionMaxLifetime,
	}
	e.sess = session.New(e.cfg)
	db := storetest.Open(t, e.dir, store.MigrationSet{Owner: "session", FS: e.sess.Feature().Migrations}, store.MigrationSet{Owner: "bus", FS: migrationsFS()})
	e.db = db
	if err := e.sess.Open(db); err != nil {
		t.Fatal(err)
	}
	static, err := auth.NewStaticTokens(e.creds.read, e.creds.mach, e.creds.admin)
	if err != nil {
		t.Fatal(err)
	}
	vs := e.sess.Verifiers()
	e.verifier = append(auth.Chain{static}, vs...)
	srv, err := server.New(server.Options{
		Deps: feature.Deps{
			DB: db, Verifier: e.verifier, Config: e.cfg,
			Logger: slog.New(slog.NewJSONHandler(e.log, nil)), Publisher: e.wakes,
		},
		Features: []feature.Feature{e.sess.Feature(), newFeature(e.clock.Now, e.svcOpts...)},
		Version:  "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	e.srv, e.h = srv, srv.Handler()
	// The owner's stop, in order: end the server, make the final session
	// flush, then close the database. Nothing outlives the test.
	t.Cleanup(e.close)
	toks := vs[0].(*session.Tokens)
	for _, m := range []struct {
		machine string
		into    *string
	}{{"machine-a", &e.tokA}, {"machine-b", &e.tokB}} {
		_, tok, err := toks.Issue(context.Background(), m.machine)
		if err != nil {
			t.Fatal(err)
		}
		*m.into = tok
	}
	return e
}

// close stops the server and closes the database; safe to call twice.
func (e *env) close() {
	e.once.Do(func() {
		e.srv.Close()
		e.sess.Close()
		_ = e.db.Close()
	})
}

// call is one request.
type call struct {
	method, path string
	body         any // string and []byte are sent as they are, anything else as JSON
	bearer       string
	cookie       string
	origin       string
}

func (e *env) do(c call) *httptest.ResponseRecorder {
	e.t.Helper()
	var rd io.Reader
	switch b := c.body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	case []byte:
		rd = bytes.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(c.method, c.path, rd)
	r.Host = "127.0.0.1:8740" // the loopback Host check admits the listen address
	if c.bearer != "" {
		r.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	if c.cookie != "" {
		r.Header.Set("Cookie", session.CookieName(testOrigin)+"="+c.cookie)
	}
	if c.origin != "" {
		r.Header.Set("Origin", c.origin)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

// humanCookie signs in and returns the session cookie's value.
func (e *env) humanCookie() string {
	e.t.Helper()
	w := e.do(call{method: "POST", path: cockpitapi.RouteSession, body: map[string]string{"login_secret": e.creds.login}, origin: testOrigin})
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

// post is an authenticated POST with the given bearer.
func (e *env) post(bearer, path string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do(call{method: "POST", path: path, body: body, bearer: bearer})
}

func (e *env) get(bearer, path string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do(call{method: "GET", path: path, bearer: bearer})
}

// mustStatus fails the test unless w has the status.
func mustStatus(t testing.TB, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("status %d, want %d; body %s", w.Code, want, w.Body.String())
	}
}

// errorBody decodes a non-2xx reply, requiring the contract's error shape.
func errorBody(t testing.TB, w *httptest.ResponseRecorder) cockpitapi.ErrorBody {
	t.Helper()
	var b cockpitapi.ErrorBody
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil || b.Error == "" {
		t.Fatalf("status %d body %q is not a cockpitapi.ErrorBody", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("error Content-Type %q", ct)
	}
	return b
}

// env is a message in a send body.
func env1(id, toProject string) cockpitapi.BusEnvelope {
	return cockpitapi.BusEnvelope{
		ID: id, FromProject: "sender", ToProject: toProject, Kind: "note", Subject: "subject " + id,
		Body: "body of " + id, CreatedAt: "2026-12-14T10:00:00Z",
	}
}

// sendOK sends messages with the machine-a token and requires 200.
func (e *env) sendOK(msgs ...cockpitapi.BusEnvelope) {
	e.t.Helper()
	mustStatus(e.t, e.post(e.tokA, cockpitapi.RouteBusMessages, msgs), http.StatusOK)
}

// list returns the decoded list reply for a query string like "to_project=p".
func (e *env) list(query string) cockpitapi.BusListResponse {
	e.t.Helper()
	w := e.get(e.creds.read, cockpitapi.RouteBusMessages+"?"+query)
	mustStatus(e.t, w, http.StatusOK)
	var out cockpitapi.BusListResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

// one returns the message with id (any status), failing if it is absent.
func (e *env) one(id string) cockpitapi.BusEnvelope {
	e.t.Helper()
	got := e.list("id=" + id + "&include_read=true").Messages
	if len(got) != 1 {
		e.t.Fatalf("message %q: %d results", id, len(got))
	}
	return got[0]
}

func (e *env) claim(bearer, id, agent string) *httptest.ResponseRecorder {
	return e.post(bearer, cockpitapi.RouteBusClaim, cockpitapi.BusClaimRequest{ID: id, Agent: agent})
}

func (e *env) complete(bearer, id, agent, outcome string) *httptest.ResponseRecorder {
	return e.post(bearer, cockpitapi.RouteBusComplete, cockpitapi.BusCompleteRequest{ID: id, Agent: agent, Outcome: outcome, Note: "n"})
}

func (e *env) release(bearer, id, agent string) *httptest.ResponseRecorder {
	return e.post(bearer, cockpitapi.RouteBusRelease, cockpitapi.BusReleaseRequest{ID: id, Agent: agent})
}

// total counts every stored message.
func (e *env) total() int {
	e.t.Helper()
	n := 0
	cur := ""
	for {
		q := "include_read=true&limit=" + "500"
		if cur != "" {
			q += "&cursor=" + cur
		}
		page := e.list(q)
		n += len(page.Messages)
		if page.NextCursor == "" {
			return n
		}
		cur = page.NextCursor
	}
}
