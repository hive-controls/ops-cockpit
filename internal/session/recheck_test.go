package session

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
)

// recheck verifies a request the way an open stream re-verifies its own: the
// same headers, marked auth.WithRecheck.
func (e *env) recheck(bearer, cookie string) (auth.Principal, error) {
	e.t.Helper()
	r := httptest.NewRequest(http.MethodGet, cockpitRoute, nil).WithContext(auth.WithRecheck(context.Background()))
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: CookieName(e.cfg.PublicOrigin), Value: cookie})
	}
	return auth.Chain(e.svc.Verifiers()).Verify(r)
}

const cockpitRoute = "/v1/fleet-events/stream"

// TestARecheckSeesARevocationAndIsNotAUse: a re-verification answers what the
// database says now (a token revoked by the operator command, a session signed
// out or gone idle) and records no use: the token's last-used time and the
// session's idle clock are the person's and the machine's, not the stream's.
func TestARecheckSeesARevocationAndIsNotAUse(t *testing.T) {
	t.Run("machine token", func(t *testing.T) {
		e := newEnv(t)
		rec, tok, err := e.tokens.Issue(context.Background(), "m1")
		if err != nil {
			t.Fatal(err)
		}
		if p, err := e.recheck(tok, ""); err != nil || p.Kind != auth.KindMachine || p.MachineID != "m1" {
			t.Fatalf("recheck of a live token: %+v, %v", p, err)
		}
		if n := len(e.tokens.act.tokens); n != 0 {
			t.Fatalf("a recheck recorded %d token uses", n)
		}
		if _, err := e.tokens.Revoke(context.Background(), rec.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := e.recheck(tok, ""); err == nil || !isRefusal(err) {
			t.Fatalf("recheck of a revoked token: %v, want a refusal", err)
		}
	})
	t.Run("session signed out", func(t *testing.T) {
		e := newEnv(t)
		c := e.signIn()
		if p, err := e.recheck("", c); err != nil || p.Kind != auth.KindHuman {
			t.Fatalf("recheck of a live session: %+v, %v", p, err)
		}
		w := e.do(req{method: "DELETE", path: "/v1/session", cookie: c, origin: e.cfg.PublicOrigin})
		if w.Code != http.StatusNoContent {
			t.Fatalf("sign-out: %d", w.Code)
		}
		if _, err := e.recheck("", c); err == nil || !isRefusal(err) {
			t.Fatalf("recheck of a signed-out session: %v, want a refusal", err)
		}
	})
}

// TestAnOpenStreamKeepsItsSessionInUseUntilTheMaximumLifetime states the
// session rule (config, "Session lifetimes") with the stream's per-ping check
// standing for the open stream: a session with an open stream and no other
// request is still valid after more than the idle timeout and ends at the
// maximum lifetime in any case; a session with neither a request nor a stream
// ends at the idle timeout.
func TestAnOpenStreamKeepsItsSessionInUseUntilTheMaximumLifetime(t *testing.T) {
	step := config.DefaultSessionIdleTimeout / 2
	t.Run("a stream and no request: still valid past the idle timeout", func(t *testing.T) {
		e := newEnv(t)
		c := e.signIn()
		for i := 0; i < 5; i++ { // 2.5 idle timeouts, one ping check per step
			e.clock.Advance(step)
			if _, err := e.recheck("", c); err != nil {
				t.Fatalf("recheck %d after %v: %v; the open stream did not keep the session in use", i+1, time.Duration(i+1)*step, err)
			}
		}
		if !e.metaFull(req{cookie: c}) {
			t.Fatal("a request after the open stream's pings is refused")
		}
	})
	t.Run("the maximum lifetime ends it in any case", func(t *testing.T) {
		e := newEnv(t)
		start := e.clock.Now()
		c := e.signIn()
		for e.clock.Now().Before(start.Add(config.DefaultSessionMaxLifetime - step)) {
			e.clock.Advance(step)
			if _, err := e.recheck("", c); err != nil {
				t.Fatalf("recheck before the maximum lifetime: %v", err)
			}
		}
		e.clock.Advance(step + time.Second)
		if _, err := e.recheck("", c); err == nil || !isRefusal(err) {
			t.Fatalf("recheck past the maximum lifetime: %v, want a refusal", err)
		}
	})
	t.Run("no stream and no request: the idle timeout ends it", func(t *testing.T) {
		e := newEnv(t)
		c := e.signIn()
		e.clock.Advance(step)
		if _, err := e.recheck("", c); err != nil { // the last use, a ping check
			t.Fatal(err)
		}
		e.clock.Advance(config.DefaultSessionIdleTimeout + time.Second) // nothing since
		if e.metaFull(req{cookie: c}) {
			t.Fatal("an idle session with no stream is still valid")
		}
	})
	t.Run("a session recheck is memory only until the flush", func(t *testing.T) {
		e := newEnv(t)
		c := e.signIn()
		var before int64
		row := func() int64 {
			var ms int64
			if err := e.db.QueryRowContext(context.Background(), "SELECT max(last_seen_at) FROM session_human_sessions").Scan(&ms); err != nil {
				t.Fatal(err)
			}
			return ms
		}
		before = row()
		e.clock.Advance(step)
		if _, err := e.recheck("", c); err != nil {
			t.Fatal(err)
		}
		if got := row(); got != before {
			t.Fatalf("a recheck wrote last_seen_at (%d, was %d): the request path must not write", got, before)
		}
		if err := e.svc.act.flush(context.Background(), e.clock.Now()); err != nil {
			t.Fatal(err)
		}
		if got := row(); got <= before {
			t.Fatalf("the flush did not write the recheck's last-seen time (%d, was %d)", got, before)
		}
	})
}

func isRefusal(err error) bool {
	return err == auth.ErrNoCredential || err == auth.ErrInvalidCredential || err == auth.ErrUnrecognizedCredential
}
