package webpush

import (
	"bytes"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// TestTestPushesAreBoundedForTheServer: a session that churns
// subscriptions (each PUT a new endpoint that replaces the last) gets at
// most testBound test pushes in testWindow. Every PUT is still 201 and
// stores its device; the rest get no test push and one log line each, with
// no endpoint in it. The test route answers 429 with Retry-After while the
// bound holds. An approval push is neither counted nor held back. After
// the window, test pushes are sent again. Each PUT waits for the worker (a
// test push queued for a device the next PUT replaces before it is sent is
// not sent at all), so every test push the lane queues reaches the sender.
func TestTestPushesAreBoundedForTheServer(t *testing.T) {
	e := newLaneEnv(t)
	start := e.clock.now()
	last := ""
	for i := range 20 {
		w := e.put(e.newBrowser(), last)
		e.want(w, http.StatusCreated, "a churned subscription")
		last = e.idOf(w)
		e.quiet(200 * time.Millisecond) // the worker sends this PUT's test push, if one was queued
		if i < 19 {
			e.clock.add(time.Second)
		}
	}
	if n := len(e.push.all()); n != testBound {
		t.Fatalf("%d test pushes for 20 churned subscriptions, want %d", n, testBound)
	}
	if e.rows() != 1 {
		t.Fatalf("%d rows, want the last device only", e.rows())
	}
	logs := logText(e.logs)
	if n := strings.Count(logs, "the test push limit is reached"); n != 20-testBound {
		t.Fatalf("%d limit lines in the log, want %d", n, 20-testBound)
	}
	if strings.Contains(logs, "secretPathSegment") {
		t.Fatal("the log holds an endpoint's path")
	}

	// The test route, past the device's own 30 s: the server's bound answers.
	e.clock.add(testEvery + time.Second) // 50 s after the first test push
	w := e.do("POST", RouteSubscription+"/"+last+TestSuffix, credPerson, "{}")
	e.want(w, http.StatusTooManyRequests, "a test over the server's bound")
	if ra := w.Header().Get("Retry-After"); ra != "10" || !strings.Contains(w.Body.String(), "test pushes a minute") {
		t.Fatalf("Retry-After %q, body %s", ra, w.Body.String())
	}

	// An approval push goes out at once while the bound holds.
	e.s.ApprovalWaiting(strings.Repeat("e", 32), "m1", e.clock.now().Add(10*time.Minute))
	e.waitSends(1)
	if p := payloadOf(t, e.push.all()[testBound]); p.Kind != KindApproval {
		t.Fatalf("the push after the bound is %+v, want the approval", p)
	}

	// When the window has passed every earlier test push, the test route
	// works again, and so does a new PUT's test.
	e.clock.add(start.Add(testWindow + testBound*time.Second).Sub(e.clock.now()))
	e.want(e.do("POST", RouteSubscription+"/"+last+TestSuffix, credPerson, "{}"), http.StatusAccepted, "a test after the window")
	e.waitSends(1)
	e.want(e.put(e.newBrowser(), ""), http.StatusCreated, "a new device after the window")
	e.waitSends(1)
	if n := len(e.push.all()); n != testBound+3 {
		t.Fatalf("%d pushes, want %d", n, testBound+3)
	}
}

// TestANewAuthIsANewSubscription: the same endpoint and browser key with a
// new authentication secret is a new subscription (201, a new id): keeping
// the old secret would encrypt every later push with it.
func TestANewAuthIsANewSubscription(t *testing.T) {
	e := newLaneEnv(t)
	b := e.newBrowser()
	first := e.subscribe(b)
	b2 := b
	b2.auth = bytes.Repeat([]byte{7}, 16)
	w := e.put(b2, "")
	e.want(w, http.StatusCreated, "the same endpoint and key with a new auth")
	if id := e.idOf(w); id == first || e.rows() != 1 {
		t.Fatalf("id %s (first %s), %d rows", id, first, e.rows())
	}
}

// TestOwnNetworkRefusalsHaveTheirOwnCauseWords: the log tells a refusal of
// the server's own networks, and an interface list that could not be read,
// apart from other refused addresses. Log only: the routes show
// "unreachable" for all (TestFailureCausesAreTheSameToEveryCaller).
func TestOwnNetworkRefusalsHaveTheirOwnCauseWords(t *testing.T) {
	own, _ := localFake([]net.Addr{ipNet(netip.MustParseAddr("2a02:1:2:3::5"), 64)}, nil)
	unread, _ := localFake(nil, errors.New("no list"))
	for _, c := range []struct {
		err  error
		word string
	}{
		{own.check(netip.MustParseAddr("2a02:1:2:3::9")), "own network"},
		{unread.check(netip.MustParseAddr("2a01:4f8::1")), "own networks unreadable"},
		{checkAddr(a4(127, 0, 0, 1)), "address refused"},
	} {
		if !errors.Is(c.err, errAddress) || netCause(c.err) != c.word {
			t.Errorf("%v: cause %q, want %q", c.err, netCause(c.err), c.word)
		}
	}
}

// TestAVeryWideInterfaceNetworkIsWarnedOnce: a read that holds a prefix
// shorter than /8 (IPv4) or /16 (IPv6) logs one warning, once per read,
// that pushes to addresses in it are refused. A narrower one logs nothing.
func TestAVeryWideInterfaceNetworkIsWarnedOnce(t *testing.T) {
	logs := &lockedWriter{w: &bytes.Buffer{}}
	at := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	l := &localNets{read: func() ([]net.Addr, error) {
		return []net.Addr{ipNet(a4(1, 2, 3, 4), 4), ipNet(netip.MustParseAddr("2a02::1"), 12), ipNet(a4(5, 6, 7, 8), 8)}, nil
	}, refresh: time.Minute, now: func() time.Time { return at }}
	l.log.Store(newLog(logs))
	for range 3 {
		if err := l.check(a4(1, 9, 9, 9)); !errors.Is(err, errOwnNetwork) {
			t.Fatalf("an address in the wide network: %v", err)
		}
	}
	text := logText(logs)
	if n := strings.Count(text, "pushes to addresses in it are refused"); n != 1 {
		t.Fatalf("%d warnings in one refresh, want 1: %s", n, text)
	}
	if !strings.Contains(text, "0.0.0.0/4") || !strings.Contains(text, "2a00::/12") || strings.Contains(text, "5.0.0.0/8") {
		t.Fatalf("the warning names the wrong networks: %s", text)
	}
	at = at.Add(time.Minute)
	_ = l.check(a4(1, 9, 9, 9))
	if n := strings.Count(logText(logs), "pushes to addresses in it are refused"); n != 2 {
		t.Fatalf("%d warnings after a second read, want 2", n)
	}

	narrow := &lockedWriter{w: &bytes.Buffer{}}
	n, _ := localFake([]net.Addr{ipNet(a4(5, 6, 7, 8), 8), ipNet(netip.MustParseAddr("2a02:1::1"), 16)}, nil)
	n.log.Store(newLog(narrow))
	_ = n.check(a4(9, 9, 9, 9))
	if logText(narrow) != "" {
		t.Fatalf("a /8 or /16 was warned: %s", logText(narrow))
	}
}
