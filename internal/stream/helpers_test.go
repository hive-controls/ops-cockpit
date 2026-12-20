package stream

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Credentials are generated at run time (AGENTS.md invariant 2).
var (
	readTok  = strings.Repeat("r", auth.MinTokenLength)
	machTok  = strings.Repeat("m", auth.MinTokenLength)
	adminTok = strings.Repeat("a", auth.MinTokenLength)
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// env is a Stream mounted on the real router and middleware chain behind an
// httptest server.
type env struct {
	st     *Stream
	srv    *httptest.Server
	base   context.Context
	cancel context.CancelFunc
	hc     *http.Client
}

// newEnv starts a server. tune adjusts the Stream before it serves;
// writeTimeout, if non-zero, is the http.Server's WriteTimeout.
func newEnv(t *testing.T, tune func(*Stream), writeTimeout time.Duration) *env {
	t.Helper()
	v, err := auth.NewStaticTokens(readTok, machTok, adminTok)
	if err != nil {
		t.Fatal(err)
	}
	return newEnvWith(t, tune, writeTimeout, auth.Chain{v})
}

// newEnvWith is newEnv with a chosen verifier.
func newEnvWith(t *testing.T, tune func(*Stream), writeTimeout time.Duration, v auth.Verifier) *env {
	t.Helper()
	st := New()
	if tune != nil {
		tune(st)
	}
	base, cancel := context.WithCancel(context.Background())
	rt := httpapi.NewRouter(v, quiet())
	st.Feature().Register(rt, feature.Deps{BaseContext: base, Logger: quiet(), Verifier: v})
	srv := httptest.NewUnstartedServer(httpapi.Chain(rt, httpapi.ChainOptions{Logger: quiet()}))
	srv.Config.WriteTimeout = writeTimeout
	srv.Start()
	e := &env{st: st, srv: srv, base: base, cancel: cancel,
		hc: &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}}
	t.Cleanup(func() {
		cancel()
		srv.CloseClientConnections()
		srv.Close()
	})
	return e
}

func (e *env) url() string { return e.srv.URL + cockpitapi.RouteFleetEventsStream }

// frame is one SSE block, parsed with the daemon's rules (see compat_test.go).
type frame struct {
	raw, id, event, data string
	hasData              bool
}

type sseClient struct {
	resp   *http.Response
	frames chan frame
	cancel context.CancelFunc
}

// request sends the daemon's request (compat_test.go cites its lines).
func (e *env) request(ctx context.Context, token, lastID string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.url(), nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "text/event-stream")
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	return e.hc.Do(req)
}

// open connects and requires a 200.
func (e *env) open(t *testing.T, token, lastID string) *sseClient {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	resp, err := e.request(ctx, token, lastID)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		cancel()
		t.Fatalf("stream status %d: %s", resp.StatusCode, b)
	}
	c := &sseClient{resp: resp, frames: make(chan frame, 1024), cancel: cancel}
	go c.pump()
	t.Cleanup(c.close)
	return c
}

func (c *sseClient) pump() {
	defer close(c.frames)
	br := bufio.NewReader(c.resp.Body)
	var f frame
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		f.raw += line
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if line == "" {
			c.frames <- f
			f = frame{}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, val, _ := strings.Cut(line, ":")
		val = strings.TrimPrefix(val, " ")
		switch field {
		case "id":
			f.id = val
		case "event":
			f.event = val
		case "data":
			f.hasData, f.data = true, val
		}
	}
}

func (c *sseClient) close() {
	c.cancel()
	c.resp.Body.Close()
}

// next returns the next frame or fails the test.
func (c *sseClient) next(t *testing.T) frame {
	t.Helper()
	f, ok, closed := c.try(5 * time.Second)
	if closed {
		t.Fatal("stream ended; wanted another frame")
	}
	if !ok {
		t.Fatal("timed out waiting for a frame")
	}
	return f
}

// try waits up to d for a frame.
func (c *sseClient) try(d time.Duration) (f frame, ok, closed bool) {
	select {
	case f, ok = <-c.frames:
		return f, ok, !ok
	case <-time.After(d):
		return frame{}, false, false
	}
}

// ended waits up to d for the stream to end, skipping any frames.
func (c *sseClient) ended(d time.Duration) bool {
	deadline := time.After(d)
	for {
		select {
		case _, ok := <-c.frames:
			if !ok {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

// streamGoroutines counts goroutines running this package's production code
// (the handler or the hub), by their stacks. Test helper goroutines are not
// counted: their frames are not methods of Stream or subscriber.
func streamGoroutines() int {
	buf := make([]byte, 4<<20)
	n := runtime.Stack(buf, true)
	count := 0
	for _, g := range strings.Split(string(buf[:n]), "\n\n") {
		if strings.Contains(g, "internal/stream.(*Stream)") || strings.Contains(g, "internal/stream.(*subscriber)") {
			count++
		}
	}
	return count
}

// eventually polls cond for up to 5 s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitSubscribers waits until n streams are registered.
func (e *env) waitSubscribers(t *testing.T, n int) {
	t.Helper()
	eventually(t, "subscriber count", func() bool { return e.st.subscribers() == n })
}

// boundVerifier issues principals that carry a machine id of their own, which
// static tier tokens do not: "Bearer bound-<id>" is machine <id>, "human-<id>"
// is a human session <id> and "shared" a read token without identity.
type boundVerifier struct{}

func (boundVerifier) Verify(r *http.Request) (auth.Principal, error) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if tok == "" {
		return auth.Principal{}, auth.ErrNoCredential
	}
	if id, ok := strings.CutPrefix(tok, "bound-"); ok {
		return auth.Principal{Kind: auth.KindMachine, MachineID: id}, nil
	}
	if id, ok := strings.CutPrefix(tok, "human-"); ok { // "human-" alone: no session id
		return auth.Principal{Kind: auth.KindHuman, SessionID: id}, nil
	}
	if tok == "shared" {
		return auth.Principal{Kind: auth.KindRead}, nil
	}
	return auth.Principal{}, auth.ErrInvalidCredential
}
