package app

import (
	"bufio"
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// A stream does not outlive its credential: it ends within one ping interval
// of the credential becoming invalid. These tests run the real server (the
// real verifier chain over the real database) with a ping every 40 ms.

const testPing = 40 * time.Millisecond

type openStream struct {
	pings atomic.Int64
	done  chan struct{} // closed when the server ended the stream
	stop  context.CancelFunc
}

func (w *live) openStream(bearer string, cookie *http.Cookie) *openStream {
	w.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, w.origin+cockpitapi.RouteFleetEventsStream, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := w.client.Do(req)
	if err != nil {
		cancel()
		w.t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		cancel()
		w.t.Fatalf("stream: %d", resp.StatusCode)
	}
	s := &openStream{done: make(chan struct{}), stop: cancel}
	go func() {
		defer close(s.done)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if sc.Text() == "event: ping" {
				s.pings.Add(1)
			}
		}
	}()
	w.t.Cleanup(cancel)
	return s
}

// waitPings waits until the stream has received n pings.
func (s *openStream) waitPings(t *testing.T, n int64) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for s.pings.Load() < n {
		select {
		case <-s.done:
			t.Fatalf("the stream ended after %d pings, wanted %d", s.pings.Load(), n)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d pings", s.pings.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// endsWithin reports whether the server ended the stream in d.
func (s *openStream) endsWithin(d time.Duration) bool {
	select {
	case <-s.done:
		return true
	case <-time.After(d):
		return false
	}
}

func (w *live) signIn() *http.Cookie {
	w.t.Helper()
	a := w.do(http.MethodPost, cockpitapi.RouteSession, "", []byte(`{"login_secret":"`+w.login+`"}`), "Origin", w.origin)
	if a.status != http.StatusNoContent {
		w.t.Fatalf("sign-in: %d", a.status)
	}
	for _, c := range (&http.Response{Header: a.header}).Cookies() {
		if strings.HasPrefix(c.Name, session.CookieNameHTTPBase) {
			return c
		}
	}
	w.t.Fatal("no session cookie")
	return nil
}

func TestARevokedMachineTokenEndsItsOpenStream(t *testing.T) {
	w := startLiveWith(t, liveOpts{ping: testPing})
	revoked, keep := w.issue("m-revoked"), w.issue("m-kept")
	a, b := w.openStream(revoked.tok, nil), w.openStream(keep.tok, nil)
	a.waitPings(t, 3)
	b.waitPings(t, 3)
	if _, err := w.toks.Revoke(context.Background(), revoked.id); err != nil {
		t.Fatal(err)
	}
	if !a.endsWithin(2 * time.Second) {
		t.Fatal("the stream of a revoked machine token is still open")
	}
	if got := w.do(http.MethodGet, cockpitapi.RouteFleetEventsStream, revoked.tok, nil); got.status != http.StatusUnauthorized {
		t.Fatalf("the reconnect of the revoked token: %d, want 401", got.status)
	}
	// Another machine's stream, and the read token's, keep going across the same pings.
	n := b.pings.Load()
	c := w.openStream(w.read, nil)
	c.waitPings(t, 6)
	b.waitPings(t, n+3)
	if b.endsWithin(0) || c.endsWithin(0) {
		t.Fatal("a stream with a valid credential was dropped")
	}
}

func TestASignedOutSessionEndsItsOpenStream(t *testing.T) {
	w := startLiveWith(t, liveOpts{ping: testPing})
	out, stay := w.signIn(), w.signIn()
	a, b := w.openStream("", out), w.openStream("", stay)
	a.waitPings(t, 3)
	b.waitPings(t, 3)
	if got := w.do(http.MethodDelete, cockpitapi.RouteSession, "", nil, "Origin", w.origin, "Cookie", out.Name+"="+out.Value); got.status != http.StatusNoContent {
		t.Fatalf("sign-out: %d", got.status)
	}
	if !a.endsWithin(2 * time.Second) {
		t.Fatal("the stream of a signed-out session is still open")
	}
	n := b.pings.Load()
	b.waitPings(t, n+3)
	if b.endsWithin(0) {
		t.Fatal("another session's stream was dropped")
	}
}

// The session rule (config, "Session lifetimes"): an open stream counts as use.
// The idle timeout is 400 ms here and the pings are 40 ms apart.

// sessionIsFull reports whether the cookie still opens the full /v1/meta.
func (w *live) sessionIsFull(c *http.Cookie) bool {
	w.t.Helper()
	a := w.do(http.MethodGet, cockpitapi.RouteMeta, "", nil, "Cookie", c.Name+"="+c.Value)
	return a.status == http.StatusOK && strings.Contains(string(a.body), "server_version")
}

func TestAnOpenStreamKeepsItsSessionInUse(t *testing.T) {
	w := startLiveWith(t, liveOpts{ping: testPing, idle: 400 * time.Millisecond})
	c := w.signIn()
	s := w.openStream("", c)
	s.waitPings(t, 2)
	if s.endsWithin(1300 * time.Millisecond) { // more than three idle timeouts, with no other request
		t.Fatal("the stream of a session that only has its stream ended at the idle timeout")
	}
	if !w.sessionIsFull(c) {
		t.Fatal("the session ended at the idle timeout although its stream was open")
	}
}

func TestTheMaximumLifetimeEndsASessionWithAnOpenStream(t *testing.T) {
	w := startLiveWith(t, liveOpts{ping: testPing, idle: 400 * time.Millisecond, max: 900 * time.Millisecond})
	c := w.signIn()
	s := w.openStream("", c)
	s.waitPings(t, 2)
	if !s.endsWithin(3 * time.Second) {
		t.Fatal("the stream outlived the session's maximum lifetime")
	}
	if w.sessionIsFull(c) {
		t.Fatal("the session outlived its maximum lifetime")
	}
}

func TestASessionWithNoStreamAndNoRequestEndsAtTheIdleTimeout(t *testing.T) {
	w := startLiveWith(t, liveOpts{ping: testPing, idle: 400 * time.Millisecond})
	c := w.signIn()
	if !w.sessionIsFull(c) {
		t.Fatal("a fresh session is refused")
	}
	time.Sleep(700 * time.Millisecond)
	if w.sessionIsFull(c) {
		t.Fatal("an idle session with no stream is still valid")
	}
}
