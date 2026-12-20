package session

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/auth"
)

// TestOriginMustMatchExactly: a cookie write is admitted only with an Origin
// that is the public origin byte for byte (contract 1.9 says "exactly"). The
// same origin in another case, another scheme, another port, the default port
// written out, no port, or with a trailing dot or slash is 403. A test fails
// if the comparison is made case-blind or parses the origin instead.
func TestOriginMustMatchExactly(t *testing.T) {
	for _, c := range []struct {
		public string
		others []string
	}{
		{testOrigin, []string{
			"HTTP://127.0.0.1:8740", "Http://127.0.0.1:8740", // the scheme's case
			"https://127.0.0.1:8740",                    // another scheme
			"http://127.0.0.1:8741", "http://127.0.0.1", // another port, no port
			"http://127.0.0.1:08740", "http://localhost:8740", // the port or the host written otherwise
		}},
		{"https://cockpit.example.com", []string{
			"https://Cockpit.example.com", "https://COCKPIT.EXAMPLE.COM", "HTTPS://cockpit.example.com", // case
			"http://cockpit.example.com",                                          // another scheme
			"https://cockpit.example.com:443", "https://cockpit.example.com:8443", // the default port written out, another port
			"https://cockpit.example.com.", "https://cockpit.example.com/", // a trailing dot or slash
		}},
	} {
		t.Run(c.public, func(t *testing.T) {
			e := newEnv(t, withOrigin(c.public))
			cookie := e.signIn()
			sessions := e.svc.Verifiers()[1]
			verify := func(origin string) error {
				r := httptest.NewRequest("POST", "/v1/anything", nil)
				r.Header.Set("Cookie", CookieName(c.public)+"="+cookie)
				r.Header.Set("Origin", origin)
				_, err := sessions.Verify(r)
				return err
			}
			if err := verify(c.public); err != nil {
				t.Fatalf("the exact origin: %v", err)
			}
			for _, o := range c.others {
				if err := verify(o); !errors.Is(err, auth.ErrForbidden) {
					t.Errorf("Origin %q against %q: %v, want ErrForbidden", o, c.public, err)
				}
			}
		})
	}
}
