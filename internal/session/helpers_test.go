package session

import (
	"bytes"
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
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/server"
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

func newClock() *clock { return &clock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)} }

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

const testOrigin = "http://127.0.0.1:8740"

// env is one test server with its secrets and handles.
type env struct {
	t                        *testing.T
	cfg                      config.Config
	db                       *store.DB
	clock                    *clock
	h                        http.Handler
	tokens                   *Tokens
	svc                      *Service
	srv                      *server.Server
	login, read, mach, admin string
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

// verifiers opens a new Service, as a (re)started server does, and returns
// its credential profiles.
func verifiers(db *store.DB, cfg config.Config, now func() time.Time) ([]auth.Verifier, error) {
	s := newService(cfg, now)
	if err := s.Open(db); err != nil {
		return nil, err
	}
	return s.Verifiers(), nil
}

func openDB(t testing.TB, dir string) *store.DB {
	t.Helper()
	db := storetest.Open(t, dir, store.MigrationSet{Owner: "session", FS: migrationsFS()})
	t.Cleanup(func() { _ = db.Close() })
	return db
}

type option func(*config.Config)

func withOrigin(o string) option { return func(c *config.Config) { c.PublicOrigin = o } }
func withoutLogin() option {
	return func(c *config.Config) { c.LoginSecret = ""; delete(c.Sources, "LOGIN_SECRET") }
}
func withBehindProxy() option { return func(c *config.Config) { c.BehindTLSProxy = true } }

func newEnv(t *testing.T, opts ...option) *env {
	t.Helper()
	e := &env{t: t, clock: newClock(), log: &syncBuffer{},
		login: randSecret(t), read: randSecret(t), mach: randSecret(t), admin: randSecret(t)}
	dir := t.TempDir()
	e.cfg = config.Config{
		Listen: "127.0.0.1:8740", DataDir: dir, Mode: cockpitapi.MetaModeFleet,
		LoginSecret: config.Secret(e.login), PublicOrigin: testOrigin,
		Sources:            map[string]string{"LOGIN_SECRET": config.SourceEnvironment},
		SessionIdleTimeout: config.DefaultSessionIdleTimeout, SessionMaxLifetime: config.DefaultSessionMaxLifetime,
	}
	for _, o := range opts {
		o(&e.cfg)
	}
	e.db = openDB(t, dir)
	static, err := auth.NewStaticTokens(e.read, e.mach, e.admin)
	if err != nil {
		t.Fatal(err)
	}
	e.svc = newService(e.cfg, e.clock.Now)
	if err := e.svc.Open(e.db); err != nil {
		t.Fatal(err)
	}
	vs := e.svc.Verifiers()
	e.tokens = vs[0].(*Tokens)
	srv, err := server.New(server.Options{
		Deps: feature.Deps{
			DB: e.db, Verifier: append(auth.Chain{static}, vs...), Config: e.cfg,
			Logger: slog.New(slog.NewJSONHandler(e.log, nil)),
		},
		Features: []feature.Feature{e.svc.Feature(), probeFeature()},
		Version:  "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	// The owner's stop, before the database closes: end the base context
	// (the flusher stops), then the final flush.
	t.Cleanup(func() { srv.Close(); e.svc.Close() })
	e.srv = srv
	e.h = srv.Handler()
	return e
}

// probeFeature stands in for the write lanes: a machine-tier write that
// applies the binding rule, a read-tier POST, and an admin route.
func probeFeature() feature.Feature {
	return feature.Feature{
		Name: "probe",
		Register: func(rt *httpapi.Router, _ feature.Deps) {
			rt.HandleFunc("POST /v1/probe/write", auth.RequireMachine, func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					MachineID string `json:"machine_id"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				p, _ := httpapi.PrincipalFrom(r.Context())
				id, err := auth.BindMachine(p, body.MachineID)
				if err != nil {
					httpapi.WriteError(w, http.StatusForbidden, err.Error(), "")
					return
				}
				httpapi.WriteJSON(w, http.StatusOK, map[string]string{"machine_id": id})
			})
			rt.HandleFunc("POST /v1/probe/read", auth.RequireRead, func(w http.ResponseWriter, r *http.Request) {
				p, _ := httpapi.PrincipalFrom(r.Context())
				httpapi.WriteJSON(w, http.StatusOK, p)
			})
			rt.HandleFunc("GET /v1/probe/read", auth.RequireRead, func(w http.ResponseWriter, r *http.Request) {
				p, _ := httpapi.PrincipalFrom(r.Context())
				httpapi.WriteJSON(w, http.StatusOK, p)
			})
			rt.HandleFunc("GET /v1/probe/admin", auth.RequireAdmin, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			})
		},
	}
}

// req describes one request.
type req struct {
	method, path, body string
	bearer, cookie     string
	origin             string
	remote             string
	headers            map[string]string
}

func (e *env) do(q req) *httptest.ResponseRecorder {
	e.t.Helper()
	var body io.Reader
	if q.body != "" {
		body = strings.NewReader(q.body)
	}
	r := httptest.NewRequest(q.method, q.path, body)
	r.Host = "127.0.0.1:8740" // the loopback Host check admits the listen address
	if q.bearer != "" {
		r.Header.Set("Authorization", "Bearer "+q.bearer)
	}
	if q.cookie != "" {
		r.Header.Set("Cookie", CookieName(e.cfg.PublicOrigin)+"="+q.cookie)
	}
	if q.origin != "" {
		r.Header.Set("Origin", q.origin)
	}
	if q.remote != "" {
		r.RemoteAddr = q.remote
	}
	for k, v := range q.headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func loginBody(secret string) string {
	b, _ := json.Marshal(map[string]string{"login_secret": secret})
	return string(b)
}

// signIn signs in and returns the session cookie's value.
func (e *env) signIn() string {
	e.t.Helper()
	w := e.do(req{method: "POST", path: cockpitapi.RouteSession, body: loginBody(e.login), origin: e.cfg.PublicOrigin})
	if w.Code != http.StatusNoContent {
		e.t.Fatalf("sign-in: %d %s", w.Code, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == CookieName(e.cfg.PublicOrigin) {
			return c.Value
		}
	}
	e.t.Fatal("no session cookie set")
	return ""
}

// metaFull reports whether GET /v1/meta answered the full form.
func (e *env) metaFull(q req) bool {
	e.t.Helper()
	q.method, q.path = "GET", cockpitapi.RouteMeta
	w := e.do(q)
	if w.Code != http.StatusOK {
		e.t.Fatalf("meta: %d %s", w.Code, w.Body.String())
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		e.t.Fatal(err)
	}
	_, full := m["server_version"]
	return full
}

func errorBody(t *testing.T, w *httptest.ResponseRecorder) cockpitapi.ErrorBody {
	t.Helper()
	var b cockpitapi.ErrorBody
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil || b.Error == "" {
		t.Fatalf("status %d: not the error shape: %q", w.Code, w.Body.String())
	}
	return b
}

func newRouterForTest() *httpapi.Router {
	return httpapi.NewRouter(auth.Chain{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func depsForTest(db *store.DB, cfg config.Config, log io.Writer) feature.Deps {
	return feature.Deps{DB: db, Config: cfg, Logger: slog.New(slog.NewJSONHandler(log, nil))}
}
