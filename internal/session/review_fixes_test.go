package session

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// holdWriteLock takes the database's write lock through another handle, as
// a long writer (the admin command, a migration) would, until cleanup.
func holdWriteLock(t *testing.T, dir string) {
	t.Helper()
	other := openDB(t, dir)
	tx, err := other.Unguarded().BeginTx(context.Background(), nil) // BEGIN IMMEDIATE (store DSN)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("UPDATE session_settings SET value = value"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
}

// TestVerifyNeverWaitsOnAWriteLock (item 1): with the write lock held
// elsewhere, verifying a machine token and a session cookie still returns in
// milliseconds, including the first use of a token and a session due for a
// last-seen refresh.
func TestVerifyNeverWaitsOnAWriteLock(t *testing.T) {
	e := newEnv(t)
	_, tok := e.issue("m-1")
	c := e.signIn()
	e.clock.Advance(5 * time.Minute)
	holdWriteLock(t, e.cfg.DataDir)
	for name, q := range map[string]req{"machine token": {bearer: tok}, "session cookie": {cookie: c}} {
		start := time.Now()
		full := e.metaFull(q)
		if d := time.Since(start); d > 500*time.Millisecond || !full {
			t.Errorf("%s: full=%v after %v with the write lock held", name, full, d)
		}
	}
}

// TestIdleDecidedFromMemoryFirst: a session used recently stays valid even
// though nothing was flushed, and the flush then records it.
func TestIdleDecidedFromMemoryFirst(t *testing.T) {
	e := newEnv(t)
	c := e.signIn()
	half := config.DefaultSessionIdleTimeout * 2 / 3
	e.clock.Advance(half)
	if !e.metaFull(req{cookie: c}) {
		t.Fatal("ended early")
	}
	e.clock.Advance(half) // past the idle timeout measured from the stored time
	if !e.metaFull(req{cookie: c}) {
		t.Fatal("in-memory use ignored: idle decided from the database alone")
	}
	act := e.svc.act
	if err := act.flush(context.Background(), e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	var seen int64
	if err := e.db.QueryRow("SELECT last_seen_at FROM session_human_sessions").Scan(&seen); err != nil || seen != e.clock.Now().UnixMilli() {
		t.Fatalf("flushed last_seen %d %v, want %d", seen, err, e.clock.Now().UnixMilli())
	}
}

// TestFlushSweepsAndFlusherStopsWithFinalFlush: closing the server stops
// the flusher, and Service.Close makes the final flush, which writes last
// used times and deletes ended and expired sessions.
func TestFlushSweepsAndFlusherStopsWithFinalFlush(t *testing.T) {
	e := newEnv(t)
	_, tok := e.issue("m-1")
	c := e.signIn()
	e.clock.Advance(config.DefaultSessionIdleTimeout + time.Second)
	if e.metaFull(req{cookie: c}) {
		t.Fatal("idle session valid")
	}
	e.metaFull(req{bearer: tok})
	e.srv.Close()
	select {
	case <-e.svc.flushDone:
	case <-time.After(5 * time.Second):
		t.Fatal("flusher did not stop with the server")
	}
	var n int
	_ = e.db.QueryRow("SELECT count(*) FROM session_human_sessions").Scan(&n)
	if n != 1 {
		t.Fatalf("%d sessions before the final flush, want 1 (nothing flushed yet)", n)
	}
	e.svc.Close()
	_ = e.db.QueryRow("SELECT count(*) FROM session_human_sessions").Scan(&n)
	if n != 0 {
		t.Fatalf("%d expired sessions left", n)
	}
	l, _ := e.tokens.List(context.Background())
	if l[0].LastUsedAt.IsZero() {
		t.Fatal("final flush did not write last used")
	}
}

func mustTokenID(t *testing.T, e *env) string {
	t.Helper()
	l, err := e.tokens.List(context.Background())
	if err != nil || len(l) == 0 {
		t.Fatal(err)
	}
	return l[0].ID
}

// TestFailedFlushKeepsRecords: a flush that cannot write keeps the records
// for the next one.
func TestFailedFlushKeepsRecords(t *testing.T) {
	e := newEnv(t)
	_, tok := e.issue("m-1")
	e.metaFull(req{bearer: tok})
	act := e.svc.act
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := act.flush(ctx, e.clock.Now()); err == nil {
		t.Fatal("flush with a cancelled context succeeded")
	}
	if err := act.flush(context.Background(), e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	l, _ := e.tokens.List(context.Background())
	if l[0].LastUsedAt.IsZero() {
		t.Fatal("record lost by a failed flush")
	}
}

// TestLostPepperRecovery: on a database restored without its pepper file
// (or a lost file), a new pepper is generated only when no active token
// exists. With an active token start-up is refused with the recovery named,
// no pepper is generated, list and revoke work without a pepper, and revoke
// --all lets a new pepper be adopted.
func TestLostPepperRecovery(t *testing.T) {
	for _, tokens := range []string{"none", "revoked", "active"} {
		t.Run(tokens, func(t *testing.T) {
			e := newEnv(t)
			if tokens != "none" {
				rec, _ := e.issue("m-1")
				if tokens == "revoked" {
					if _, err := e.tokens.Revoke(context.Background(), rec.ID); err != nil {
						t.Fatal(err)
					}
				}
			}
			// Restore the database alone into a new data directory. Its
			// pepper fingerprint is recorded in every case.
			restored := t.TempDir()
			if _, err := e.db.Unguarded().Exec("VACUUM INTO ?", filepath.Join(restored, store.FileName)); err != nil {
				t.Fatal(err)
			}
			db := openDB(t, restored)
			if fp, err := readFingerprint(context.Background(), db); err != nil || fp == nil {
				t.Fatalf("restored database has no pepper record: %v", err)
			}
			cfg := e.cfg
			cfg.DataDir = restored
			vs, err := verifiers(db, cfg, e.clock.Now)
			if tokens != "active" {
				if err != nil {
					t.Fatalf("no active token, lost pepper: %v", err)
				}
				if vs[0].(*Tokens).source != sourceGenerated {
					t.Fatal("new pepper not generated")
				}
				return
			}
			if !errors.Is(err, ErrPepperMissing) || !strings.Contains(err.Error(), RecoveryCommand) {
				t.Fatalf("restored without pepper: %v", err)
			}
			if _, err := os.Stat(filepath.Join(restored, TokenPepperFile)); !os.IsNotExist(err) {
				t.Fatal("a pepper was generated over the recorded one")
			}
			admin := NewTokenStore(db)
			if l, err := admin.List(context.Background()); err != nil || len(l) != 1 {
				t.Fatalf("list without pepper: %v %v", l, err)
			}
			if n, err := admin.RevokeAll(context.Background()); err != nil || n != 1 {
				t.Fatalf("revoke --all: %d %v", n, err)
			}
			vs, err = verifiers(db, cfg, e.clock.Now)
			if err != nil {
				t.Fatalf("after revoke --all: %v", err)
			}
			if vs[0].(*Tokens).source != sourceGenerated {
				t.Fatal("new pepper not generated after recovery")
			}
		})
	}
}

// TestCookieNameCarriesPort (item 6): two http loopback servers on one
// machine use different cookie names; https uses __Host-.
func TestCookieNameCarriesPort(t *testing.T) {
	for origin, want := range map[string]string{
		"http://127.0.0.1:8740":       "ops-cockpit-session-8740",
		"http://127.0.0.1:8741":       "ops-cockpit-session-8741",
		"http://localhost":            "ops-cockpit-session-80",
		"http://[::1]:9000":           "ops-cockpit-session-9000",
		"https://cockpit.example.com": CookieNameHTTPS,
		"https://127.0.0.1:8443":      CookieNameHTTPS,
	} {
		if got := CookieName(origin); got != want {
			t.Errorf("%s: %q, want %q", origin, got, want)
		}
	}
	a, b := newEnv(t), newEnv(t, withOrigin("http://127.0.0.1:8741"))
	ca, cb := a.signIn(), b.signIn()
	// A browser holds both; each server reads only its own.
	r := httptest.NewRequest("GET", cockpitapi.RouteMeta, nil)
	r.Host = "127.0.0.1:8740"
	r.AddCookie(&http.Cookie{Name: CookieName(a.cfg.PublicOrigin), Value: ca})
	r.AddCookie(&http.Cookie{Name: CookieName(b.cfg.PublicOrigin), Value: cb})
	w := httptest.NewRecorder()
	a.h.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), "server_version") {
		t.Fatalf("server A with both cookies: %s", w.Body.String())
	}
	if !cookieSecure("http://127.0.0.1:8740") || !cookieSecure("https://cockpit.example.com") {
		t.Fatal("Secure is not set as ADR-0007 decides")
	}
}

// TestStartupLogsEverySecretSource (item 8): the start-up line names where
// each secret came from, with distinct words for generated and reused, and
// never a value.
func TestStartupLogsEverySecretSource(t *testing.T) {
	e := newEnv(t)
	line := startupLine(t, e.log.String())
	for _, want := range []string{`"login_secret":"environment"`, `"session_key":"generated"`, `"token_pepper":"generated"`,
		`"read_token":"absent"`, `"machine_token":"absent"`, `"admin_token":"absent"`} {
		if !strings.Contains(line, want) {
			t.Errorf("start-up line lacks %s: %s", want, line)
		}
	}
	// A second start over the same data directory reuses both files.
	cfg := e.cfg
	cfg.Sources = map[string]string{"LOGIN_SECRET": config.SourceFile, "READ_TOKEN": config.SourceEnvironment}
	db := openDB(t, cfg.DataDir)
	var buf syncBuffer
	svc := newService(cfg, e.clock.Now)
	if err := svc.Open(db); err != nil {
		t.Fatal(err)
	}
	f := svc.Feature()
	rt := newRouterForTest()
	f.Register(rt, depsForTest(db, cfg, &buf))
	line = startupLine(t, buf.String())
	for _, want := range []string{`"login_secret":"file"`, `"read_token":"environment"`, `"session_key":"reused"`, `"token_pepper":"reused"`} {
		if !strings.Contains(line, want) {
			t.Errorf("restart line lacks %s: %s", want, line)
		}
	}
	if strings.Contains(line, e.login) {
		t.Fatal("start-up line holds the login secret")
	}
}

func startupLine(t *testing.T, log string) string {
	t.Helper()
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, `"msg":"sessions"`) {
			return l
		}
	}
	t.Fatalf("no start-up line in %q", log)
	return ""
}

// TestLoginCompareCoversFullDigest (item 10): a wrong secret whose digest
// shares its first two bytes with the right one is still refused.
func TestLoginCompareCoversFullDigest(t *testing.T) {
	e := newEnv(t)
	want := sha256.Sum256([]byte(e.login))
	var near string
	for i := 0; ; i++ {
		cand := fmt.Sprintf("wrong-%d", i)
		if d := sha256.Sum256([]byte(cand)); d[0] == want[0] && d[1] == want[1] {
			near = cand
			break
		}
	}
	if w := e.do(signInReqFrom(near, "192.0.2.77:1")); w.Code != http.StatusUnauthorized {
		t.Fatalf("near-collision secret: %d", w.Code)
	}
}

// TestNonPrefixedBearerIsUnrecognized (item 10): the machine-token profile
// declines a bearer it did not issue, whatever profiles come before it.
func TestNonPrefixedBearerIsUnrecognized(t *testing.T) {
	e := newEnv(t)
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+randSecret(t))
	if _, err := e.tokens.Verify(r); !errors.Is(err, auth.ErrUnrecognizedCredential) {
		t.Fatalf("non-prefixed bearer: %v", err)
	}
	r.Header.Set("Authorization", "Bearer "+MachineTokenPrefix+randSecret(t))
	if _, err := e.tokens.Verify(r); !errors.Is(err, auth.ErrInvalidCredential) {
		t.Fatalf("unknown prefixed bearer: %v", err)
	}
}

// TestLooseSecretFileTightened (item 10): an existing data-directory secret
// file readable by others is restricted to 0600 (Unix only).
func TestLooseSecretFileTightened(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows file modes do not express this")
	}
	dir := t.TempDir()
	db := openDB(t, dir)
	for _, name := range []string{TokenPepperFile, SessionKeyFile} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(randSecret(t)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := newEnv(t).cfg
	cfg.DataDir = dir
	svc := newService(cfg, time.Now)
	if err := svc.Open(db); err != nil {
		t.Fatal(err)
	}
	var buf syncBuffer
	svc.Feature().Register(newRouterForTest(), depsForTest(db, cfg, &buf))
	for _, name := range []string{TokenPepperFile, SessionKeyFile} {
		path := filepath.Join(dir, name)
		st, err := os.Stat(path)
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v %v", name, st.Mode().Perm(), err)
		}
		if !strings.Contains(buf.String(), strconv.Quote(path)) {
			t.Errorf("no warning names %s: %s", path, buf.String())
		}
	}
	if strings.Count(buf.String(), "restricted it to 0600") != 2 {
		t.Errorf("want one warning per file: %s", buf.String())
	}
}

// TestTightenedSecretWarning: a tightened secret file is reported once at
// Register, by path, never by value (the portable half of the test above).
func TestTightenedSecretWarning(t *testing.T) {
	e := newEnv(t)
	svc := newService(e.cfg, e.clock.Now)
	db := openDB(t, e.cfg.DataDir)
	if err := svc.Open(db); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(e.cfg.DataDir, TokenPepperFile)
	svc.tokens.tightened = path
	var buf syncBuffer
	svc.Feature().Register(newRouterForTest(), depsForTest(db, e.cfg, &buf))
	out := buf.String()
	if strings.Count(out, "restricted it to 0600") != 1 || !strings.Contains(out, strconv.Quote(path)) {
		t.Fatalf("warning: %s", out)
	}
	for _, v := range [][]byte{svc.tokens.pepper, svc.sessions.key} {
		if strings.Contains(out, string(v)) {
			t.Fatal("a secret value in the log")
		}
	}
}

// TestFewAddressesCannotLockOutOperator (item 2): four addresses guessing at
// their full per-address rate for ten minutes do not keep the operator's
// address out.
func TestFewAddressesCannotLockOutOperator(t *testing.T) {
	e := newEnv(t)
	for tick := 0; tick < 50; tick++ { // 50 x 12 s = 10 minutes
		for a := 1; a <= 4; a++ {
			for i := 0; i < addrBurst; i++ {
				e.do(signInReqFrom("wrong", fmt.Sprintf("203.0.113.%d:1", a)))
			}
		}
		if tick%10 == 9 { // the operator tries right after the attackers' attempts
			if w := e.do(signInReqFrom(e.login, fmt.Sprintf("198.51.100.%d:1", 200+tick/10))); w.Code != http.StatusNoContent {
				t.Fatalf("operator locked out at tick %d: %d", tick, w.Code)
			}
		}
		e.clock.Advance(addrInterval)
	}
}

// TestEndedSessionStaysEnded: once found expired, a session stays ended even
// if the clock steps back and the database holds a recent last-seen time.
func TestEndedSessionStaysEnded(t *testing.T) {
	e := newEnv(t)
	c := e.signIn()
	e.clock.Advance(time.Minute)
	if !e.metaFull(req{cookie: c}) {
		t.Fatal("fresh session invalid")
	}
	if err := e.svc.act.flush(context.Background(), e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(config.DefaultSessionIdleTimeout)
	if e.metaFull(req{cookie: c}) {
		t.Fatal("idle session valid")
	}
	e.clock.Advance(-config.DefaultSessionIdleTimeout)
	if e.metaFull(req{cookie: c}) {
		t.Fatal("ended session revived by a clock step back")
	}
}
