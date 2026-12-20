package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

func signInReq(secret string) req {
	return req{method: "POST", path: cockpitapi.RouteSession, body: loginBody(secret)}
}

func TestSignInWireShape(t *testing.T) {
	e := newEnv(t)
	w := e.do(signInReq(e.login))
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Fatalf("sign-in: %d %q", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("sign-in response is cacheable")
	}
	sc := w.Header().Values("Set-Cookie")
	if len(sc) != 1 {
		t.Fatalf("Set-Cookie %q", sc)
	}
	// Exact attributes, in Go's order.
	name, rest, _ := strings.Cut(sc[0], "=")
	_, attrs, _ := strings.Cut(rest, ";")
	if name != "ops-cockpit-session-8740" || strings.TrimSpace(attrs) != "Path=/; Max-Age=43200; HttpOnly; Secure; SameSite=Strict" {
		t.Fatalf("cookie %q", sc[0])
	}
	if strings.Contains(strings.ToLower(sc[0]), "domain") {
		t.Fatal("cookie has a Domain")
	}
}

func TestHTTPSOriginUsesHostPrefix(t *testing.T) {
	e := newEnv(t, withOrigin("https://cockpit.example.com"))
	w := e.do(req{method: "POST", path: cockpitapi.RouteSession, body: loginBody(e.login), origin: "https://cockpit.example.com"})
	sc := w.Header().Get("Set-Cookie")
	if w.Code != 204 || !strings.HasPrefix(sc, CookieNameHTTPS+"=") || !strings.Contains(sc, "; Path=/;") || !strings.Contains(sc, "Secure") {
		t.Fatalf("%d %q", w.Code, sc)
	}
}

func TestSignInRefusals(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		name string
		q    req
		want int
	}{
		{"wrong secret", signInReq(randSecret(t)), 401},
		{"secret with a byte changed", signInReq(e.login[:len(e.login)-1] + "!"), 401},
		{"empty body", req{method: "POST", path: cockpitapi.RouteSession}, 400},
		{"not JSON", req{method: "POST", path: cockpitapi.RouteSession, body: "login_secret=" + e.login}, 400},
		{"empty secret", signInReq(""), 401},
		{"missing secret", req{method: "POST", path: cockpitapi.RouteSession, body: `{}`}, 401},
		{"null secret", req{method: "POST", path: cockpitapi.RouteSession, body: `{"login_secret":null}`}, 401},
		{"array body", req{method: "POST", path: cockpitapi.RouteSession, body: `[]`}, 400},
		{"wrong type", req{method: "POST", path: cockpitapi.RouteSession, body: `{"login_secret":5}`}, 400},
		{"unknown field, wrong secret", req{method: "POST", path: cockpitapi.RouteSession, body: `{"login_secret":"x","admin":true}`}, 401},
		{"trailing data", req{method: "POST", path: cockpitapi.RouteSession, body: loginBody(e.login) + "{}"}, 400},
		{"oversize", req{method: "POST", path: cockpitapi.RouteSession, body: loginBody(strings.Repeat("x", 5000))}, 400},
		{"foreign origin", req{method: "POST", path: cockpitapi.RouteSession, body: loginBody(e.login), origin: "https://evil.example.com"}, 403},
	}
	for i, c := range cases {
		c.q.remote = fmt.Sprintf("192.0.2.%d:1234", i+1) // stay under the per-address limit
		w := e.do(c.q)
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d", c.name, w.Code, c.want)
			continue
		}
		b := errorBody(t, w)
		if strings.Contains(w.Body.String(), e.login) || len(w.Header().Values("Set-Cookie")) != 0 {
			t.Errorf("%s: leaked the secret or set a cookie: %+v", c.name, b)
		}
	}
}

// TestSignInIgnoresUnknownFields: the contract grows additively, so a body
// from a newer client (an extra field) signs in.
func TestSignInIgnoresUnknownFields(t *testing.T) {
	e := newEnv(t)
	body, _ := json.Marshal(map[string]any{"login_secret": e.login, "remember_me": true, "client": map[string]string{"v": "1.3"}})
	w := e.do(req{method: "POST", path: cockpitapi.RouteSession, body: string(body)})
	if w.Code != http.StatusNoContent || len(w.Header().Values("Set-Cookie")) == 0 {
		t.Fatalf("sign-in with an extra field: %d %s", w.Code, w.Body.String())
	}
}

// TestEmptySecretIsAWrongGuess: a missing, null or empty secret is answered
// 401 like any wrong secret and spends the address's budget like one.
func TestEmptySecretIsAWrongGuess(t *testing.T) {
	e := newEnv(t)
	bodies := []string{`{}`, `{"login_secret":null}`, `{"login_secret":""}`, `{"login_secret":"","x":1}`, `{}`}
	for _, b := range bodies {
		if w := e.do(req{method: "POST", path: cockpitapi.RouteSession, body: b, remote: "192.0.2.9:1"}); w.Code != http.StatusUnauthorized {
			t.Fatalf("%s: %d, want 401", b, w.Code)
		}
	}
	if w := e.do(req{method: "POST", path: cockpitapi.RouteSession, body: loginBody(e.login), remote: "192.0.2.9:1"}); w.Code != http.StatusTooManyRequests {
		t.Fatalf("after %d empty guesses: %d, want 429", len(bodies), w.Code)
	}
}

// TestBearerCannotCreateSession: holding any bearer gives no human session.
func TestBearerCannotCreateSession(t *testing.T) {
	e := newEnv(t)
	_, mtok := e.issue("m-1")
	for i, bearer := range []string{e.admin, e.mach, e.read, mtok} {
		remote := fmt.Sprintf("192.0.2.%d:1", i+1)
		// The bearer alone, and the bearer value offered as the login secret.
		if w := e.do(req{method: "POST", path: cockpitapi.RouteSession, bearer: bearer, remote: remote}); w.Code != 400 {
			t.Errorf("bearer %d alone: %d", i, w.Code)
		}
		w := e.do(req{method: "POST", path: cockpitapi.RouteSession, bearer: bearer, body: loginBody(bearer), remote: remote})
		if w.Code != 401 || len(w.Header().Values("Set-Cookie")) != 0 {
			t.Errorf("bearer %d as login secret: %d", i, w.Code)
		}
	}
}

func TestNoLoginSecretMeansNoSignIn(t *testing.T) {
	e := newEnv(t, withoutLogin())
	w := e.do(signInReq(randSecret(t)))
	if w.Code != http.StatusNotImplemented || !strings.Contains(errorBody(t, w).Error, "not configured") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(e.log.String(), `"sign_in":"absent"`) {
		t.Fatalf("start-up log does not say sign-in is absent: %s", e.log.String())
	}
	// Sign-out still answers.
	if w := e.do(req{method: "DELETE", path: cockpitapi.RouteSession}); w.Code != 204 {
		t.Fatalf("sign-out: %d", w.Code)
	}
}

func TestSessionReadsAndNothingHigher(t *testing.T) {
	e := newEnv(t)
	c := e.signIn()
	if !e.metaFull(req{cookie: c}) {
		t.Fatal("valid cookie: short meta form")
	}
	if w := e.do(req{method: "GET", path: "/v1/probe/read", cookie: c}); w.Code != 200 || !strings.Contains(w.Body.String(), `"human"`) {
		t.Fatalf("read route: %d %s", w.Code, w.Body.String())
	}
	if w := e.do(req{method: "GET", path: "/v1/probe/admin", cookie: c}); w.Code != http.StatusForbidden {
		t.Fatalf("admin route with a session: %d, want 403", w.Code)
	}
	if w := e.do(req{method: "POST", path: "/v1/probe/write", cookie: c, origin: testOrigin, body: `{}`}); w.Code != http.StatusForbidden {
		t.Fatalf("machine route with a session: %d, want 403", w.Code)
	}
}

func TestBadCookiesAreNoCredential(t *testing.T) {
	e := newEnv(t)
	good := e.signIn()
	id, sig, _ := strings.Cut(good, ".")
	flip := func(s string) string {
		b := []byte(s)
		if b[0] == 'A' {
			b[0] = 'B'
		} else {
			b[0] = 'A'
		}
		return string(b)
	}
	other := newEnv(t)
	foreign := other.signIn() // signed with another server's key
	for name, c := range map[string]string{
		"tampered signature": id + "." + flip(sig),
		"tampered id":        flip(id) + "." + sig,
		"no signature":       id,
		"garbage":            "not-a-cookie",
		"another key":        foreign,
	} {
		if e.metaFull(req{cookie: c}) {
			t.Errorf("%s: full meta form", name)
		}
		// On a route that needs a credential it is a 401 (none presented).
		if w := e.do(req{method: "GET", path: "/v1/probe/read", cookie: c}); w.Code != 401 {
			t.Errorf("%s: read route %d, want 401", name, w.Code)
		}
	}
	if !e.metaFull(req{cookie: good}) {
		t.Fatal("positive control: the good cookie stopped working")
	}
}

func TestSessionExpiry(t *testing.T) {
	t.Run("idle", func(t *testing.T) {
		e := newEnv(t)
		c := e.signIn()
		e.clock.Advance(config.DefaultSessionIdleTimeout - time.Minute - time.Second)
		if !e.metaFull(req{cookie: c}) {
			t.Fatal("ended before the idle timeout")
		}
		// That request refreshed it: another nearly-idle period is fine.
		e.clock.Advance(config.DefaultSessionIdleTimeout - time.Minute - time.Second)
		if !e.metaFull(req{cookie: c}) {
			t.Fatal("activity did not extend the session")
		}
		e.clock.Advance(config.DefaultSessionIdleTimeout)
		if e.metaFull(req{cookie: c}) {
			t.Fatal("idle session still valid")
		}
		e.clock.Advance(-config.DefaultSessionIdleTimeout) // a clock going back cannot revive it
		if e.metaFull(req{cookie: c}) {
			t.Fatal("expired session revived")
		}
	})
	t.Run("absolute", func(t *testing.T) {
		e := newEnv(t)
		c := e.signIn()
		step := config.DefaultSessionIdleTimeout / 2
		for elapsed := time.Duration(0); elapsed+step < config.DefaultSessionMaxLifetime; elapsed += step {
			e.clock.Advance(step)
			if !e.metaFull(req{cookie: c}) {
				t.Fatalf("ended early at %v", elapsed+step)
			}
		}
		e.clock.Advance(step)
		if e.metaFull(req{cookie: c}) {
			t.Fatal("active session outlived its maximum lifetime")
		}
	})
}

func TestSignOutRevokes(t *testing.T) {
	e := newEnv(t)
	c := e.signIn()
	// A cookie-bearing sign-out needs the public origin.
	if w := e.do(req{method: "DELETE", path: cockpitapi.RouteSession, cookie: c}); w.Code != 403 {
		t.Fatalf("sign-out without Origin: %d", w.Code)
	}
	if w := e.do(req{method: "DELETE", path: cockpitapi.RouteSession, cookie: c, origin: "https://evil.example.com"}); w.Code != 403 {
		t.Fatalf("sign-out with foreign Origin: %d", w.Code)
	}
	if !e.metaFull(req{cookie: c}) {
		t.Fatal("refused sign-out still revoked the session")
	}
	w := e.do(req{method: "DELETE", path: cockpitapi.RouteSession, cookie: c, origin: testOrigin})
	cleared := w.Header().Values("Set-Cookie")
	want := []string{
		"ops-cockpit-session-8740=; Path=/; Max-Age=0; HttpOnly; Secure; SameSite=Strict",
	}
	if w.Code != 204 || strings.Join(cleared, "|") != strings.Join(want, "|") {
		t.Fatalf("sign-out: %d %q", w.Code, cleared)
	}
	if e.metaFull(req{cookie: c}) {
		t.Fatal("cookie still works after sign-out (a stolen copy must stop working)")
	}
	// No session: still 204 and the cookie is cleared.
	w = e.do(req{method: "DELETE", path: cockpitapi.RouteSession})
	if w.Code != 204 || !strings.Contains(w.Header().Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("sign-out without session: %d %q", w.Code, w.Header().Get("Set-Cookie"))
	}
}

func TestSignInReplacesPriorSession(t *testing.T) {
	e := newEnv(t)
	old := e.signIn()
	w := e.do(req{method: "POST", path: cockpitapi.RouteSession, body: loginBody(e.login), cookie: old, remote: "192.0.2.9:1"})
	if w.Code != 204 {
		t.Fatal(w.Code)
	}
	if e.metaFull(req{cookie: old}) {
		t.Fatal("prior session survived a new sign-in")
	}
}

// TestCSRFOriginRule: the session profile itself refuses a state-changing
// cookie request without the public Origin (403), whatever the route; no
// route lets a human change state yet, so it is checked at the verifier.
func TestCSRFOriginRule(t *testing.T) {
	e := newEnv(t)
	c := e.signIn()
	sessions := e.svc.Verifiers()[1]
	verify := func(method, origin string) error {
		r := httptest.NewRequest(method, "/v1/anything", nil)
		r.AddCookie(&http.Cookie{Name: CookieName(testOrigin), Value: c})
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		_, err := sessions.Verify(r)
		return err
	}
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		for _, o := range []string{"", "https://evil.example.com", "null", testOrigin + "/"} {
			if err := verify(m, o); !errors.Is(err, auth.ErrForbidden) {
				t.Errorf("cookie %s, Origin %q: %v, want ErrForbidden", m, o, err)
			}
		}
		if err := verify(m, testOrigin); err != nil {
			t.Errorf("cookie %s, matching Origin: %v", m, err)
		}
	}
	// Through the router: the Origin refusal comes first...
	post := func(q req) int {
		q.method, q.path, q.body = "POST", "/v1/probe/read", "{}"
		return e.do(q).Code
	}
	if code := post(req{cookie: c}); code != 403 {
		t.Errorf("cookie, no Origin: %d", code)
	}
	// Bearer requests are not subject to the Origin rule.
	if code := post(req{bearer: e.read}); code != 200 {
		t.Errorf("bearer, no Origin: %d", code)
	}
	if code := post(req{bearer: e.read, origin: "https://evil.example.com"}); code != 200 {
		t.Errorf("bearer, wrong Origin: %d", code)
	}
	// A bad bearer next to a good cookie is a bearer request: 401.
	if code := post(req{bearer: randSecret(t), cookie: c, origin: testOrigin}); code != 401 {
		t.Errorf("bad bearer with cookie: %d", code)
	}
	// Safe methods need no Origin.
	if w := e.do(req{method: "GET", path: "/v1/probe/read", cookie: c}); w.Code != 200 {
		t.Errorf("GET with cookie, no Origin: %d", w.Code)
	}
}

func TestRateLimitPerAddress(t *testing.T) {
	e := newEnv(t)
	a := req{method: "POST", path: cockpitapi.RouteSession, body: loginBody("wrong-" + randSecret(t)), remote: "192.0.2.1:1000"}
	for i := 0; i < addrBurst; i++ {
		if w := e.do(a); w.Code != 401 {
			t.Fatalf("attempt %d: %d", i+1, w.Code)
		}
	}
	w := e.do(a)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("over the limit: %d", w.Code)
	}
	ra, err := strconv.Atoi(w.Header().Get("Retry-After"))
	if err != nil || ra < 1 || ra > int(addrInterval/time.Second) {
		t.Fatalf("Retry-After %q", w.Header().Get("Retry-After"))
	}
	errorBody(t, w)
	// The right secret is refused too while limited (no oracle).
	if w := e.do(req{method: "POST", path: cockpitapi.RouteSession, body: loginBody(e.login), remote: "192.0.2.1:2000"}); w.Code != 429 {
		t.Fatalf("right secret while limited: %d", w.Code)
	}
	// Another address is unaffected; the same /64 is the same client.
	if w := e.do(signInReqFrom(e.login, "192.0.2.2:1")); w.Code != 204 {
		t.Fatalf("other address: %d", w.Code)
	}
	e.clock.Advance(time.Duration(ra) * time.Second)
	if w := e.do(a); w.Code != 401 {
		t.Fatalf("after Retry-After: %d", w.Code)
	}
}

func signInReqFrom(secret, remote string) req {
	q := signInReq(secret)
	q.remote = remote
	return q
}

// TestNoSharedSignInBudget: many IPv6 /64 prefixes, each guessing within
// its own limit, do not stop a fresh address with the right secret.
func TestNoSharedSignInBudget(t *testing.T) {
	e := newEnv(t)
	for p := 0; p < 130; p++ {
		for i := 0; i < addrBurst; i++ {
			remote := fmt.Sprintf("[2001:db8:%x::%x]:1", p, i+1) // one /64 per prefix
			if w := e.do(signInReqFrom("wrong", remote)); w.Code != 401 {
				t.Fatalf("prefix %d attempt %d: %d", p, i+1, w.Code)
			}
		}
	}
	if w := e.do(signInReqFrom(e.login, "203.0.113.7:1")); w.Code != http.StatusNoContent {
		t.Fatalf("operator from a fresh address after 650 guesses over 130 prefixes: %d", w.Code)
	}
}

// TestLimiterMemoryBound: the table never exceeds its cap, and a full table
// admits a new address (by evicting) rather than refuse it.
func TestLimiterMemoryBound(t *testing.T) {
	c := newClock()
	l := newLimiter()
	l.maxEntries = 100
	for i := 0; i < 5000; i++ {
		if ok, _ := l.allow(fmt.Sprintf("addr-%d", i), c.Now()); !ok {
			t.Fatalf("new address %d refused by a full table", i)
		}
		if n := l.entries(); n > l.maxEntries {
			t.Fatalf("%d entries over the cap %d", n, l.maxEntries)
		}
	}
	// A limited address stays limited while it is in the table.
	for i := 0; i < addrBurst; i++ {
		l.allow("busy", c.Now())
	}
	if ok, _ := l.allow("busy", c.Now()); ok {
		t.Fatal("over the per-address limit admitted")
	}
}

func TestClientAddr(t *testing.T) {
	mk := func(remote, xff string) *http.Request {
		r, _ := http.NewRequest("POST", "/", nil)
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return r
	}
	cases := []struct {
		remote, xff string
		proxy       bool
		want        string
	}{
		{"192.0.2.1:5", "", false, "192.0.2.1"},
		{"192.0.2.1:5", "203.0.113.9", false, "192.0.2.1"}, // header not trusted
		{"127.0.0.1:5", "203.0.113.9", true, "203.0.113.9"},
		{"127.0.0.1:5", "198.51.100.1, 203.0.113.9", true, "203.0.113.9"}, // right-most only
		{"127.0.0.1:5", "garbage", true, "127.0.0.1"},
		{"127.0.0.1:5", "", true, "127.0.0.1"},
		{"[2001:db8:1:2:3:4:5:6]:5", "", false, "2001:db8:1:2::/64"},
		{"[2001:db8:1:2:ffff::1]:5", "", false, "2001:db8:1:2::/64"},
		{"[::ffff:192.0.2.1]:5", "", false, "192.0.2.1"},
	}
	for _, c := range cases {
		if got := clientAddr(mk(c.remote, c.xff), c.proxy); got != c.want {
			t.Errorf("%s xff=%q proxy=%v: %q, want %q", c.remote, c.xff, c.proxy, got, c.want)
		}
	}
	// Behind the proxy, a spoofed left-hand entry cannot dodge the limit.
	e := newEnv(t, withBehindProxy(), withOrigin("https://cockpit.example.com"))
	for i := 0; i < addrBurst; i++ {
		e.do(req{method: "POST", path: cockpitapi.RouteSession, body: `{"login_secret":"x"}`, remote: "127.0.0.1:1",
			headers: map[string]string{"X-Forwarded-For": fmt.Sprintf("198.51.100.%d, 203.0.113.9", i+1)}})
	}
	w := e.do(req{method: "POST", path: cockpitapi.RouteSession, body: `{"login_secret":"x"}`, remote: "127.0.0.1:1",
		headers: map[string]string{"X-Forwarded-For": "198.51.100.99, 203.0.113.9"}})
	if w.Code != 429 {
		t.Fatalf("spoofed left-hand X-Forwarded-For dodged the limit: %d", w.Code)
	}
}

// TestSecretsNeverLogged runs every flow and searches the server log.
func TestSecretsNeverLogged(t *testing.T) {
	e := newEnv(t)
	_, tok := e.issue("m-1")
	c := e.signIn()
	e.metaFull(req{cookie: c})
	e.metaFull(req{bearer: tok})
	e.do(signInReqFrom(e.login+"x", "192.0.2.50:1"))
	e.do(req{method: "DELETE", path: cockpitapi.RouteSession, cookie: c, origin: testOrigin})
	log := e.log.String()
	if !strings.Contains(log, `"msg":"request"`) {
		t.Fatal("captured no request log; the check is blind")
	}
	id, sig, _ := strings.Cut(c, ".")
	for name, v := range map[string]string{"login secret": e.login, "machine token": tok, "cookie id": id, "cookie signature": sig} {
		if strings.Contains(log, v) {
			t.Errorf("%s in the log", name)
		}
	}
	key, _, _, _ := resolveSecret(e.cfg.DataDir, SessionKeyFile, "", "", false)
	if strings.Contains(log, string(key)) {
		t.Error("session key in the log")
	}
}

func TestSessionKeyGeneratedOnceAndStable(t *testing.T) {
	e := newEnv(t)
	c := e.signIn()
	// A second server over the same data directory (a restart) accepts it.
	vs, err := verifiers(e.db, e.cfg, e.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := http.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: CookieName(testOrigin), Value: c})
	if p, err := vs[1].Verify(r); err != nil || p.Kind != "human" {
		t.Fatalf("after restart: %v %v", p, err)
	}
	// A supplied key that differs makes old cookies no credential.
	cfg := e.cfg
	cfg.SessionKey = config.Secret(randSecret(t))
	s, err := newSessions(e.db, cfg, e.clock.Now, newActivity(e.db))
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.valid(context.Background(), c); ok {
		t.Fatal("cookie verified under another key")
	}
}

// TestSessionOriginRuleIsOneRuleForBothMethods pins every row of the
// cross-origin rule of /v1/session (contract 1.4): an Origin that is present
// and is not the public origin is 403 on POST and on DELETE, with a cookie or
// without, before anything else is looked at (a wrong secret, a malformed body
// and an unconfigured sign-in are all 403, not 401, 400 or 501); a DELETE with
// the session cookie and no Origin is 403 and leaves the session; with no
// cookie and no Origin it is 204; with the public origin it is the sign-out
// itself. Every refusal is application/json with a non-empty error.
func TestSessionOriginRuleIsOneRuleForBothMethods(t *testing.T) {
	e := newEnv(t)
	cookie := e.signIn()
	foreign := "https://evil.example.com"
	refused := func(name string, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403 (%s)", name, w.Code, w.Body.String())
			return
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") || errorBody(t, w).Error == "" {
			t.Errorf("%s: 403 body %q (%s)", name, w.Body.String(), ct)
		}
		if len(w.Header().Values("Set-Cookie")) != 0 {
			t.Errorf("%s: a refused request set a cookie: %q", name, w.Header().Values("Set-Cookie"))
		}
	}
	del := func(c, origin string) *httptest.ResponseRecorder {
		return e.do(req{method: "DELETE", path: cockpitapi.RouteSession, cookie: c, origin: origin})
	}
	post := func(body, origin string) *httptest.ResponseRecorder {
		return e.do(req{method: "POST", path: cockpitapi.RouteSession, body: body, origin: origin})
	}

	// A foreign Origin: POST and DELETE, with and without a cookie.
	refused("DELETE foreign origin, cookie", del(cookie, foreign))
	refused("DELETE foreign origin, no cookie", del("", foreign))
	refused("POST foreign origin, right secret", post(loginBody(e.login), foreign))
	refused("POST foreign origin, wrong secret (403, not 401)", post(loginBody("wrong"), foreign))
	refused("POST foreign origin, malformed body (403, not 400)", post(`{`, foreign))
	// No Origin at all: a DELETE with the cookie is refused and the session stays.
	refused("DELETE cookie, no origin", del(cookie, ""))
	if !e.metaFull(req{cookie: cookie}) {
		t.Error("a refused sign-out revoked the session")
	}
	// ... without a cookie it is the harmless sign-out of nobody.
	if w := del("", ""); w.Code != http.StatusNoContent {
		t.Errorf("DELETE no cookie, no origin: %d, want 204", w.Code)
	}
	// ... and a POST needs no Origin (the contract refuses only a present, foreign one).
	if w := post(loginBody(e.login), ""); w.Code != http.StatusNoContent {
		t.Errorf("POST no origin: %d, want 204", w.Code)
	}
	// The public origin passes.
	if w := post(loginBody(e.login), testOrigin); w.Code != http.StatusNoContent {
		t.Errorf("POST public origin: %d, want 204", w.Code)
	}
	if w := del(cookie, testOrigin); w.Code != http.StatusNoContent {
		t.Errorf("DELETE public origin: %d, want 204", w.Code)
	}

	// The origin rule comes before "sign-in is not configured".
	n := newEnv(t, withoutLogin())
	if w := n.do(req{method: "POST", path: cockpitapi.RouteSession, body: loginBody("x"), origin: foreign}); w.Code != http.StatusForbidden {
		t.Errorf("POST foreign origin on a server with no login secret: %d, want 403 (not 501)", w.Code)
	}
	if w := n.do(req{method: "POST", path: cockpitapi.RouteSession, body: loginBody("x")}); w.Code != http.StatusNotImplemented {
		t.Errorf("POST no origin on a server with no login secret: %d, want 501", w.Code)
	}
}
