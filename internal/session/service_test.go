package session

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestServicesShareNothing: two Services on two databases in one process
// share no sessions, keys, tokens or activity. Any package-level state
// (a registry, a cached key, one activity set) would let one leak into the
// other.
func TestServicesShareNothing(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	if a.svc.act == b.svc.act || a.svc.sessions == b.svc.sessions || a.svc.tokens == b.svc.tokens {
		t.Fatal("services share state")
	}
	if bytes.Equal(a.svc.sessions.key, b.svc.sessions.key) {
		t.Fatal("services share a session key")
	}
	if bytes.Equal(a.svc.tokens.pepper, b.svc.tokens.pepper) {
		t.Fatal("services share a token pepper")
	}

	// A's cookie and A's machine token are no credential at B.
	c := a.signIn()
	_, tok := a.issue("m-1")
	if !a.metaFull(req{cookie: c}) || !a.metaFull(req{bearer: tok}) {
		t.Fatal("A refuses its own credentials")
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: CookieName(testOrigin), Value: c})
	if p, err := b.svc.Verifiers()[1].Verify(r); err == nil {
		t.Fatalf("A's cookie verified at B: %v", p)
	}
	if b.metaFull(req{cookie: c}) {
		t.Fatal("A's cookie accepted by B")
	}
	r = httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	if p, err := b.svc.Verifiers()[0].Verify(r); err == nil {
		t.Fatalf("A's machine token verified at B: %v", p)
	}

	// A's use is recorded only in A's activity; B's flush does not take it.
	b.svc.act.mu.Lock()
	leaked := len(b.svc.act.tokens) + len(b.svc.act.sessions)
	b.svc.act.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("A's use recorded in B's activity (%d records)", leaked)
	}
	if err := b.svc.act.flush(context.Background(), b.clock.Now()); err != nil {
		t.Fatal(err)
	}
	a.svc.act.mu.Lock()
	kept := len(a.svc.act.tokens)
	a.svc.act.mu.Unlock()
	if kept != 1 {
		t.Fatalf("B's flush took A's records: %d left", kept)
	}
}

// TestServiceCloseWaitsForFinalFlush: the flusher started by Register ends
// with the base context, and Close returns only after its final flush has
// written the in-memory use.
func TestServiceCloseWaitsForFinalFlush(t *testing.T) {
	e := newEnv(t)
	_, tok := e.issue("m-1")
	svc := newService(e.cfg, e.clock.Now)
	if err := svc.Open(e.db); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := depsForTest(e.db, e.cfg, &syncBuffer{})
	d.BaseContext = ctx
	svc.Feature().Register(newRouterForTest(), d)
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	if _, err := svc.Verifiers()[0].Verify(r); err != nil {
		t.Fatal(err)
	}
	cancel()
	svc.Close()
	var used *int64
	if err := e.db.QueryRow("SELECT last_used_at FROM session_machine_tokens").Scan(&used); err != nil {
		t.Fatal(err)
	}
	if used == nil || *used != e.clock.Now().UnixMilli() {
		t.Fatalf("last_used_at %v after Close, want %d", used, e.clock.Now().UnixMilli())
	}
}

// TestServiceOpenOnce: a Service opens once, and Register needs Open first
// (there is no second, lazy way to open).
func TestServiceOpenOnce(t *testing.T) {
	e := newEnv(t)
	if err := e.svc.Open(e.db); err == nil {
		t.Fatal("opened twice")
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("Register before Open did not refuse")
			}
		}()
		newService(e.cfg, time.Now).Feature().Register(newRouterForTest(), depsForTest(e.db, e.cfg, &syncBuffer{}))
	}()
	cfg := config.Config{}
	if err := newService(cfg, time.Now).Open(nil); err == nil {
		t.Fatal("opened without a database")
	}
}

// TestSessionWritesUnderHeldLock: while another writer holds the database
// lock, sign-in and sign-out answer 503 with Retry-After in the error shape
// within the bounded wait, not 500 after the store's busy timeout.
func TestSessionWritesUnderHeldLock(t *testing.T) {
	e := newEnv(t)
	c := e.signIn()
	other := openDB(t, e.cfg.DataDir)
	conn, err := other.Unguarded().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), "ROLLBACK") }()

	for name, q := range map[string]req{
		"sign-in":  signInReqFrom(e.login, "203.0.113.30:1"),
		"sign-out": {method: "DELETE", path: cockpitapi.RouteSession, cookie: c, origin: testOrigin},
	} {
		start := time.Now()
		w := e.do(q)
		took := time.Since(start)
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
			t.Errorf("%s under a held lock: %d Retry-After %q, want 503 with Retry-After", name, w.Code, w.Header().Get("Retry-After"))
		}
		if eb := errorBody(t, w); eb.Error != "the server's database is busy" || eb.Hint != "try again in a moment" ||
			w.Header().Get("Retry-After") != strconv.Itoa(httpapi.BusyRetryAfterSeconds) {
			t.Errorf("%s: the busy answer is not the shared one: %+v Retry-After %q", name, eb, w.Header().Get("Retry-After"))
		}
		if took > store.WriteTimeout+time.Second {
			t.Errorf("%s took %v, bound %v", name, took, store.WriteTimeout)
		}
	}
}

// TestDeriveKeyIsOneKeyPerPurpose: a purpose gets the same key from the same
// session key (after a restart too), another purpose another key, and neither is
// the session key itself.
func TestDeriveKeyIsOneKeyPerPurpose(t *testing.T) {
	e := newEnv(t)
	a, b := e.svc.DeriveKey("purpose one"), e.svc.DeriveKey("purpose two")
	if len(a) != 32 || bytes.Equal(a, b) || !bytes.Equal(a, e.svc.DeriveKey("purpose one")) {
		t.Fatalf("keys %x %x", a, b)
	}
	key, _, _, err := resolveSecret(e.cfg.DataDir, SessionKeyFile, "", "", false)
	if err != nil || bytes.Equal(a, []byte(key)) {
		t.Fatalf("the derived key is the session key (%v)", err)
	}
	again := newService(e.cfg, e.clock.Now)
	if err := again.Open(e.db); err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if !bytes.Equal(a, again.DeriveKey("purpose one")) {
		t.Fatal("the same session key derived another key")
	}
}
