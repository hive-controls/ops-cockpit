package session

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/auth"
)

// humanPrincipal verifies a cookie through a Sessions verifier.
func humanPrincipal(t *testing.T, v auth.Verifier, e *env, cookie string) auth.Principal {
	t.Helper()
	r, _ := http.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: CookieName(e.cfg.PublicOrigin), Value: cookie})
	p, err := v.Verify(r)
	if err != nil {
		t.Fatal(err)
	}
	if p.Kind != auth.KindHuman {
		t.Fatalf("principal kind %q", p.Kind)
	}
	return p
}

// TestSessionIDIsStableDistinctAndNotTheCookie: the human principal carries
// an opaque per-session identifier. Two sessions differ; one session keeps
// its identifier across requests and across a restart; it is never the cookie
// value nor the id or signature inside it, and it does not marshal.
func TestSessionIDIsStableDistinctAndNotTheCookie(t *testing.T) {
	e := newEnv(t)
	sessions := e.svc.Verifiers()[1]
	a, b := e.signIn(), e.signIn()

	pa, pb := humanPrincipal(t, sessions, e, a), humanPrincipal(t, sessions, e, b)
	if pa.SessionID == "" || pb.SessionID == "" {
		t.Fatalf("a human principal has no session id: %q %q", pa.SessionID, pb.SessionID)
	}
	if pa.SessionID == pb.SessionID {
		t.Fatalf("two sessions share the id %q", pa.SessionID)
	}
	if again := humanPrincipal(t, sessions, e, a); again.SessionID != pa.SessionID {
		t.Fatalf("one session changed id between requests: %q then %q", pa.SessionID, again.SessionID)
	}

	// A restarted server (a new Service over the same database) agrees.
	vs, err := verifiers(e.db, e.cfg, e.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	if after := humanPrincipal(t, vs[1], e, a); after.SessionID != pa.SessionID {
		t.Fatalf("id changed across a restart: %q then %q", pa.SessionID, after.SessionID)
	}

	// Not the cookie, and not made of its parts.
	for _, cookie := range []string{a, b} {
		p := humanPrincipal(t, sessions, e, cookie)
		idPart, sigPart, _ := strings.Cut(cookie, ".")
		raw, _ := base64.RawURLEncoding.DecodeString(idPart)
		for name, secret := range map[string]string{
			"cookie": cookie, "id": idPart, "signature": sigPart, "id as hex": hex.EncodeToString(raw),
		} {
			if p.SessionID == secret || strings.Contains(secret, p.SessionID) || strings.Contains(p.SessionID, secret) {
				t.Fatalf("the session id and the %s overlap", name)
			}
		}
		if len(p.SessionID) != 2*sessionIDBytes {
			t.Fatalf("session id %q has an unexpected length", p.SessionID)
		}
	}

	// It never marshals, so no response or log line carries it by accident.
	if out, _ := json.Marshal(pa); strings.Contains(string(out), pa.SessionID) {
		t.Fatalf("principal JSON carries the session id: %s", out)
	}

}
