package stream

// SPECIFICATION SNAPSHOT, not a conformance check. This file reimplements the
// rules of the existing ops-kit daemon client, which this server must serve
// unchanged, from ops-kit internal/daemon/stream.go as of ops-kit commit
// 20e5d81f95e1 (the version pinned in go.mod; the line numbers below refer to
// that file at that commit). A copy cannot notice the real client changing:
// if that file moves on, this test keeps passing against the old rules. The
// authoritative check is the conformance suite run from the ops-kit side
// against a live ops-cockpit server; when it and this file disagree, the
// suite wins and this file is updated.
//
// The rules, reimplemented from that file:
//
//   - request (lines 106-111): GET <stream_url>; "Authorization: Bearer
//     <token>", "Accept: text/event-stream", and "Last-Event-ID: <last id>"
//     only once it has one. The path is cockpitapi.RouteFleetEventsStream
//     (buildStreamURL, lines 18-31). No client timeout (line 85).
//   - status (126-150): 401 refreshes the token once, then stops using the
//     stream; 404 stops; any other non-2xx retries with backoff. Only 2xx is
//     read as a stream; the content type is not checked.
//   - parser (parseSSEStream, lines 169-220): a bufio.Scanner over lines
//     (1 MiB max); a trailing "\r" is trimmed; ":" lines are comments; the
//     first ":" splits field from value and one leading space is dropped;
//     fields id (ignored if it holds NUL), event and data (only its presence
//     is read; the payload is ignored). On a blank line, if the block had
//     data, an event name or an id: the id, if non-empty, becomes the new
//     Last-Event-ID, and the daemon is woken iff isWakeSSEEvent.
//   - isWakeSSEEvent (222-229): ping, heartbeat and keepalive (trimmed,
//     case-insensitive) never wake; anything else wakes if it has data or a
//     non-blank event name. A block with only an id sets the cursor and does
//     not wake.

import (
	"bufio"
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// daemonParse is parseSSEStream (stream.go:169-220) reduced to its effect:
// it records each wake and the last event id, and stops at EOF.
func daemonParse(r *bufio.Scanner, lastEventID *lastID, onWake func(eventType string)) {
	var (
		eventID, eventType string
		hasData            bool
	)
	for r.Scan() {
		line := strings.TrimSuffix(r.Text(), "\r")
		if line == "" {
			if hasData || eventType != "" || eventID != "" {
				if eventID != "" {
					lastEventID.set(eventID)
				}
				if daemonIsWake(eventType, hasData) {
					onWake(eventType)
				}
			}
			eventID, eventType, hasData = "", "", false
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, val, found := strings.Cut(line, ":")
		if !found {
			field, val = line, ""
		} else {
			val = strings.TrimPrefix(val, " ")
		}
		switch field {
		case "id":
			if !strings.ContainsRune(val, '\x00') {
				eventID = val
			}
		case "event":
			eventType = val
		case "data":
			hasData = true
		}
	}
}

// daemonIsWake is isWakeSSEEvent (stream.go:222-229).
func daemonIsWake(eventType string, hasData bool) bool {
	switch strings.ToLower(strings.TrimSpace(eventType)) {
	case cockpitapi.StreamEventPing, cockpitapi.StreamEventHeartbeat, cockpitapi.StreamEventKeepalive:
		return false
	default:
		return hasData || strings.TrimSpace(eventType) != ""
	}
}

// lastID is the daemon's lastEventID variable, guarded for the test.
type lastID struct {
	mu sync.Mutex
	v  string
}

func (l *lastID) get() string  { l.mu.Lock(); defer l.mu.Unlock(); return l.v }
func (l *lastID) set(v string) { l.mu.Lock(); defer l.mu.Unlock(); l.v = v }

type daemonSession struct {
	wakes  chan string
	last   *lastID
	cancel context.CancelFunc
	resp   *http.Response
}

// daemonConnect makes the daemon's request and parses the body its way.
func daemonConnect(t *testing.T, e *env, token string, lastEvt *lastID) *daemonSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	resp, err := e.request(ctx, token, lastEvt.get()) // headers as stream.go:106-111
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		cancel()
		t.Fatalf("daemon would not read this as a stream: HTTP %d", resp.StatusCode)
	}
	s := &daemonSession{wakes: make(chan string, 256), last: lastEvt, cancel: cancel, resp: resp}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 16*1024), 1<<20)
	go func() {
		defer close(s.wakes)
		daemonParse(sc, lastEvt, func(typ string) { s.wakes <- typ })
	}()
	t.Cleanup(func() { cancel(); resp.Body.Close() })
	return s
}

func (s *daemonSession) wait(t *testing.T) string {
	t.Helper()
	select {
	case w, ok := <-s.wakes:
		if !ok {
			t.Fatal("stream ended")
		}
		return w
	case <-time.After(5 * time.Second):
		t.Fatal("no wake")
	}
	return ""
}

func (s *daemonSession) none(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case w := <-s.wakes:
		t.Fatalf("unexpected wake %q", w)
	case <-time.After(d):
	}
}

func TestDaemonClientRules(t *testing.T) {
	e := newEnv(t, func(s *Stream) { s.pingInterval = 20 * time.Millisecond }, 0)
	var last lastID

	// The daemon connects with the machine token (ADR-0007 Decision 5.3).
	s := daemonConnect(t, e, machTok, &last)
	eventually(t, "the connect cursor is recorded", func() bool { return last.get() == e.st.cursor(0) })
	s.none(t, 100*time.Millisecond) // pings and the id-only frame never wake it

	e.st.Publish(cockpitapi.StreamEventRelay, "")
	if w := s.wait(t); w != cockpitapi.StreamEventRelay {
		t.Fatalf("wake = %q", w)
	}
	e.st.Publish(cockpitapi.StreamEventBus, "m1") // named types it does not own still wake today's client
	if w := s.wait(t); w != cockpitapi.StreamEventBus {
		t.Fatalf("wake = %q", w)
	}
	eventually(t, "Last-Event-ID tracks the stream", func() bool { return last.get() == e.st.cursor(2) })
	s.cancel()
	s.resp.Body.Close()
	e.waitSubscribers(t, 0)

	// While it was away: wakes. It reconnects with its Last-Event-ID, the
	// way the loop at stream.go:107-111 does, and is woken for what it missed.
	e.st.Publish(cockpitapi.StreamEventFleetIndex, "")
	s = daemonConnect(t, e, machTok, &last)
	got := map[string]bool{}
	for range wakeTypes {
		got[s.wait(t)] = true
	}
	for _, typ := range wakeTypes {
		if !got[typ] {
			t.Fatalf("daemon was not woken for %s after reconnecting stale", typ)
		}
	}
	eventually(t, "cursor caught up", func() bool { return last.get() == e.st.cursor(3) })
	s.cancel()
	s.resp.Body.Close()
	e.waitSubscribers(t, 0)

	// Caught up, it reconnects without a spurious wake.
	s = daemonConnect(t, e, machTok, &last)
	s.none(t, 150*time.Millisecond)
}

func TestDaemonStatusHandling(t *testing.T) {
	e := newEnv(t, nil, 0)
	// stream.go:126-139: a 401 makes the daemon refresh once then stop; the
	// server must give 401 (not 403 or 404) for a bad or missing token.
	for _, tok := range []string{"", strings.Repeat("q", len(machTok))} {
		resp, err := e.request(context.Background(), tok, "")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("bad token: %d", resp.StatusCode)
		}
	}
	// And a path under the stream route that is not the route is a 404, which
	// the daemon reads as "no stream here".
	resp, err := e.hc.Get(e.srv.URL + cockpitapi.RouteFleetEventsStream + "/x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("sub-path: %d", resp.StatusCode)
	}
}
