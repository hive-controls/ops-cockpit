package app

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/server"
	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-cockpit/internal/stream"
	"github.com/hive-controls/ops-cockpit/internal/webpush"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestHumanSessionReachesTheStream signs in with the login secret, then opens
// the wake stream with the session cookie alone (an EventSource cannot set
// headers) through the real wiring: the app's feature list, the verifier
// chain built as Run builds it, the router's method-aware tier check and the
// loopback Host guard. A typed event published after the connection arrives.
func TestHumanSessionReachesTheStream(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://" + ln.Addr().String()
	login := strings.Repeat("l", auth.MinTokenLength)
	dir := t.TempDir()
	cfg := config.Config{Mode: cockpitapi.MetaModeFleet, DataDir: dir, Listen: ln.Addr().String(),
		LoginSecret: config.Secret(login), PublicOrigin: origin,
		Sources:            map[string]string{"LOGIN_SECRET": config.SourceEnvironment},
		SessionIdleTimeout: config.DefaultSessionIdleTimeout, SessionMaxLifetime: config.DefaultSessionMaxLifetime}

	st := stream.New()
	sess := session.New(cfg)
	feats := features(cfg, st, sess, webpush.New(cfg, nil))
	db, err := openStore(context.Background(), dir, feats, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sess.Open(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sess.Close)
	read := strings.Repeat("r", auth.MinTokenLength)
	static, err := auth.NewStaticTokens(read, "", "")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := server.New(server.Options{
		Deps:     feature.Deps{DB: db, Verifier: append(auth.Chain{static}, sess.Verifiers()...), Logger: quiet, Config: cfg, Publisher: st},
		Features: feats,
		Version:  "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close) // before sess.Close and the store's close
	hs := &httptest.Server{Listener: ln, Config: &http.Server{Handler: srv.Handler()}}
	hs.Start()
	t.Cleanup(func() { srv.Close(); hs.CloseClientConnections(); hs.Close() })
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

	// Sign in.
	body, _ := json.Marshal(map[string]string{"login_secret": login})
	req, _ := http.NewRequest(http.MethodPost, origin+cockpitapi.RouteSession, strings.NewReader(string(body)))
	req.Header.Set("Origin", origin)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || len(resp.Cookies()) == 0 {
		t.Fatalf("sign-in: %d, %d cookies", resp.StatusCode, len(resp.Cookies()))
	}
	cookie := resp.Cookies()[0]

	streamReq := func(method string, withCookie bool) *http.Request {
		r, _ := http.NewRequest(method, origin+cockpitapi.RouteFleetEventsStream, nil)
		if withCookie {
			r.AddCookie(cookie)
		}
		return r
	}

	// Without the cookie: 401. A cookie on a state-changing method: refused
	// (the stream is GET only: 405 before any tier question).
	for name, r := range map[string]*http.Request{"anonymous": streamReq(http.MethodGet, false), "cookie POST": streamReq(http.MethodPost, true)} {
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		want := http.StatusUnauthorized
		if name == "cookie POST" {
			want = http.StatusMethodNotAllowed
		}
		if resp.StatusCode != want {
			t.Fatalf("%s: %d, want %d", name, resp.StatusCode, want)
		}
	}

	// With the cookie: the stream opens and delivers a typed event.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, err = client.Do(streamReq(http.MethodGet, true).WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream with a session cookie: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	next := func() string {
		t.Helper()
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatal("stream ended")
			}
			return l
		case <-time.After(5 * time.Second):
			t.Fatal("timed out")
		}
		return ""
	}
	if l := next(); !strings.HasPrefix(l, "id: ") { // the connect cursor
		t.Fatalf("first line %q", l)
	}
	next()                               // blank line ending the cursor frame
	if l := next(); l != "event: ping" { // the immediate ping
		t.Fatalf("frame after the cursor = %q, want the immediate ping", l)
	}
	next() // data: {}
	next() // blank line
	st.Publish(cockpitapi.StreamEventBus, "m1")
	var got []string
	for len(got) < 3 {
		got = append(got, next())
	}
	if !strings.HasPrefix(got[0], "id: ") || got[1] != "event: bus" || got[2] != `data: {"id":"m1"}` {
		t.Fatalf("typed event = %q", got)
	}

	// One session holds at most 16 streams (one is open already): the 17th
	// is refused with 429 and Retry-After, and a second sign-in still connects.
	url := origin + cockpitapi.RouteFleetEventsStream
	over := holdStreams(t, ctx, client, url, cookie, 15)
	over.Body.Close()
	if over.StatusCode != http.StatusTooManyRequests || over.Header.Get("Retry-After") == "" {
		t.Fatalf("17th stream of one session: %d Retry-After=%q", over.StatusCode, over.Header.Get("Retry-After"))
	}
	req, _ = http.NewRequest(http.MethodPost, origin+cockpitapi.RouteSession, strings.NewReader(string(body)))
	req.Header.Set("Origin", origin)
	resp2, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	second := holdStreams(t, ctx, client, url, resp2.Cookies()[0], 0)
	defer second.Body.Close()
	if second.StatusCode != http.StatusOK {
		t.Fatalf("a second session's stream: %d", second.StatusCode)
	}
}

// holdStreams opens n streams with the cookie and returns the response of
// one more request (the caller closes everything through ctx).
func holdStreams(t *testing.T, ctx context.Context, client *http.Client, url string, c *http.Cookie, n int) *http.Response {
	t.Helper()
	for i := 0; i < n; i++ {
		r, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		r.AddCookie(c)
		resp, err := client.Do(r)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("stream %d of %d: %v %v", i+1, n, err, resp)
		}
		t.Cleanup(func() { resp.Body.Close() })
	}
	r, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	r.AddCookie(c)
	resp, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}
