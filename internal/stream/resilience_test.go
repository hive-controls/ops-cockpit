package stream

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/server"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// writeSelfSigned makes a throwaway certificate and private key for the
// life of one test. Nothing is committed.
func writeSelfSigned(t *testing.T) (certFile, privFile string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "cockpit.example.com"},
		DNSNames:     []string{"cockpit.example.com"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	pb, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, privFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "priv.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(privFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: pb}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, privFile
}

// TestStreamSurvivesHTTP2 runs the production server constructor with
// built-in TLS and a client that negotiates h2. On h2 a write deadline is a
// timer that resets the stream when it fires, idle or not, so a deadline left
// armed after a write kills the stream when the gap to the next ping is
// longer than it. The production ratio (10 s deadline, 25 s pings) is kept
// at a smaller scale: 150 ms against 400 ms. (The server's own 60 s write
// timeout is a constant of package server and is not scaled; the stream
// clears it on entry, which the live check of the built binary covers.)
func TestStreamSurvivesHTTP2(t *testing.T) {
	certFile, privFile := writeSelfSigned(t)
	v, err := auth.NewStaticTokens(readTok, machTok, adminTok)
	if err != nil {
		t.Fatal(err)
	}
	st := New()
	st.pingInterval, st.stall = 400*time.Millisecond, 150*time.Millisecond
	srv, err := server.New(server.Options{
		Deps: feature.Deps{
			Verifier: auth.Chain{v},
			Logger:   quiet(),
			Config:   config.Config{Mode: cockpitapi.MetaModeFleet, TLSCertFile: certFile, TLSKeyFile: privFile},
		},
		Features: []feature.Feature{st.Feature()},
		Version:  "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { defer close(served); _ = srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		srv.Close() // the server's own stop: ends the base context its handlers wait on
		select {
		case <-served:
		case <-time.After(15 * time.Second):
			t.Error("server did not stop")
		}
	})

	client := &http.Client{Transport: &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, // throwaway self-signed test certificate
	}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+ln.Addr().String()+cockpitapi.RouteFleetEventsStream, nil)
	req.Header.Set("Authorization", "Bearer "+machTok)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusOK {
		t.Fatalf("got %s status %d, want HTTP/2 200", resp.Proto, resp.StatusCode)
	}

	br := bufio.NewReader(resp.Body)
	type result struct {
		pings int
		err   error
	}
	out := make(chan result, 1)
	go func() {
		pings := 0
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				out <- result{pings, err}
				return
			}
			if strings.TrimSpace(line) == "event: ping" {
				if pings++; pings == 5 { // 5 pings = 2 s = more than 13 deadlines
					out <- result{pings, nil}
					return
				}
			}
		}
	}()
	select {
	case r := <-out:
		if r.err != nil {
			t.Fatalf("the h2 stream was reset after %d pings: %v", r.pings, r.err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("five pings did not arrive")
	}
}

// TestPartlyDeliveredStaleResumeIsReplayed cuts a stale resume after its
// first frame and resumes with the cursor the client holds (the last "id:" it
// saw, per the SSE rules). Every type must arrive again, and only after the
// whole burst is delivered does the cursor become current.
func TestPartlyDeliveredStaleResumeIsReplayed(t *testing.T) {
	e := newEnv(t, func(s *Stream) { s.pingInterval = time.Hour }, 0)
	e.st.Publish(cockpitapi.StreamEventBus, "m")
	cur := e.st.cursor(e.st.seq)
	held := e.st.cursor(0) // the client's stale cursor

	c := e.open(t, machTok, held)
	first := c.next(t)
	if first.id != "" || first.event != wakeTypes[0] {
		t.Fatalf("first frame of the burst = %q; it must not carry an id", first.raw)
	}
	c.close() // the connection dies after one frame: held is unchanged

	c = e.open(t, machTok, held)
	var got []string
	var last frame
	for range wakeTypes {
		last = c.next(t)
		got = append(got, last.event)
	}
	if strings.Join(got, ",") != strings.Join(wakeTypes, ",") {
		t.Fatalf("replayed burst = %v, want every type %v", got, wakeTypes)
	}
	if last.id != cur {
		t.Fatalf("last frame of the burst has id %q, want the current cursor %q", last.id, cur)
	}
	c.close()

	// With the burst complete the client holds the current cursor: no more.
	c = e.open(t, machTok, last.id)
	c.close()
	if sub, _, _, _ := e.st.subscribe("", last.id); sub.pendingLen() != 0 {
		t.Fatal("a completed burst's cursor still resumes stale")
	} else {
		e.st.unsubscribe(sub)
	}
}

func TestBurstEntryMovedByAPublishStillEndsWithAnID(t *testing.T) {
	// A publish landing while a burst is queued re-appends its type's entry
	// with the new cursor; the burst's last frame must still carry an id.
	st := New()
	sub, _, _, _ := st.subscribe("", "stale")
	st.Publish(cockpitapi.StreamEventRelay, "")
	st.Publish(cockpitapi.StreamEventBus, "x")
	q := sub.take()
	if len(q) != len(wakeTypes) {
		t.Fatalf("queue = %+v", q)
	}
	if q[len(q)-1].bare {
		t.Fatalf("the last queued frame is bare: %+v", q)
	}
	for _, p := range q {
		if p.bare && p.seq != st.seq-2 {
			t.Fatalf("a moved entry kept bare: %+v", q)
		}
	}
}

func TestHeadAnswersHeadersAndHoldsNoSlot(t *testing.T) {
	e := newEnv(t, func(s *Stream) { s.lim = httpapi.NewLimiter(1, maxPerPrincipal) }, 0)
	req, _ := http.NewRequest(http.MethodHead, e.url(), nil)
	req.Header.Set("Authorization", "Bearer "+readTok)
	resp, err := e.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" ||
		!strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
		t.Fatalf("HEAD: %d %v", resp.StatusCode, resp.Header)
	}
	if e.st.subscribers() != 0 || e.st.seq != 0 {
		t.Fatalf("HEAD registered %d subscribers", e.st.subscribers())
	}
	e.open(t, readTok, "") // the only slot (maxSubs 1) is still free
	// HEAD still needs a credential.
	req, _ = http.NewRequest(http.MethodHead, e.url(), nil)
	resp, err = e.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous HEAD: %d", resp.StatusCode)
	}
}

func TestProxyBufferingHints(t *testing.T) {
	e := newEnv(t, nil, 0)
	h := e.open(t, readTok, "").resp.Header
	if h.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("X-Accel-Buffering = %q", h.Get("X-Accel-Buffering"))
	}
	if cc := h.Get("Cache-Control"); cc != "no-store, no-transform" {
		t.Fatalf("Cache-Control = %q", cc)
	}
}

// TestResumedHTTP2StreamClearsTheServersWriteTimeout: on h2 the server arms
// its WriteTimeout as a timer when the request starts and it fires on an idle
// stream too. A resumed stream at the current cursor writes nothing at first,
// so its first ping comes after the timer unless the handler cleared it. Here
// the server timeout (300 ms) and the per-write deadline (150 ms) are both
// shorter than the ping interval (400 ms).
func TestResumedHTTP2StreamClearsTheServersWriteTimeout(t *testing.T) {
	v, err := auth.NewStaticTokens(readTok, machTok, adminTok)
	if err != nil {
		t.Fatal(err)
	}
	st := New()
	st.pingInterval, st.stall = 400*time.Millisecond, 150*time.Millisecond
	base, cancel := context.WithCancel(context.Background())
	rt := httpapi.NewRouter(auth.Chain{v}, quiet())
	st.Feature().Register(rt, feature.Deps{BaseContext: base, Logger: quiet()})
	srv := httptest.NewUnstartedServer(rt)
	srv.EnableHTTP2 = true
	srv.Config.WriteTimeout = 300 * time.Millisecond
	srv.StartTLS()
	t.Cleanup(func() { cancel(); srv.CloseClientConnections(); srv.Close() })

	req, _ := http.NewRequest(http.MethodGet, srv.URL+cockpitapi.RouteFleetEventsStream, nil)
	req.Header.Set("Authorization", "Bearer "+machTok)
	req.Header.Set("Last-Event-ID", st.cursor(0)) // current: nothing to send yet
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.ProtoMajor != 2 {
		t.Fatalf("got %s, want HTTP/2", resp.Proto)
	}
	br := bufio.NewReader(resp.Body)
	done := make(chan error, 1)
	go func() {
		for pings := 0; pings < 3; {
			line, err := br.ReadString('\n')
			if err != nil {
				done <- err
				return
			}
			if strings.TrimSpace(line) == "event: ping" {
				pings++
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the resumed h2 stream was reset by the server's write timeout: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("three pings did not arrive")
	}
}

// TestPerSessionCapForHumans: the per-principal cap applies to one human
// session (16 in production, 2 here), so one browser session cannot take
// every slot; another session and a machine are unaffected.
func TestPerSessionCapForHumans(t *testing.T) {
	e := newEnvWith(t, func(s *Stream) { s.lim = httpapi.NewLimiter(100, 2) }, 0, boundVerifier{})
	e.open(t, "human-s1", "")
	e.open(t, "human-s1", "")
	resp := e.refused(t, "human-s1")
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("third stream of one session: %d Retry-After=%q, want 429 with Retry-After",
			resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	e.open(t, "human-s2", "") // a second session still connects
	e.open(t, "bound-m1", "") // and so does a machine
	e.open(t, "bound-s1", "") // a machine whose id equals a session id is another principal
	e.open(t, "bound-s1", "")
	if e.refused(t, "bound-s1").StatusCode != http.StatusTooManyRequests {
		t.Fatal("the machine cap no longer applies")
	}
}

// TestHumanWithoutSessionIDFallsBackToTheGlobalBound: a human principal with
// an empty SessionID has no identity, so only the global bound applies and
// nothing panics.
func TestHumanWithoutSessionIDFallsBackToTheGlobalBound(t *testing.T) {
	e := newEnvWith(t, func(s *Stream) { s.lim = httpapi.NewLimiter(5, 2) }, 0, boundVerifier{})
	for range 5 { // well past the per-principal cap of 2
		e.open(t, "human-", "")
	}
	if resp := e.refused(t, "human-"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("over the global bound: %d, want 503", resp.StatusCode)
	}
	n := e.st.lim.Keys()
	if n != 0 {
		t.Fatalf("%d per-principal counters for callers without an identity", n)
	}
}

// TestFirstPingIsImmediateThenOneIntervalApart: a browser dispatches nothing
// for the id-only cursor frame, so the first ping must come at once, and the
// next one a whole interval after it (never sooner).
func TestFirstPingIsImmediateThenOneIntervalApart(t *testing.T) {
	const iv = time.Second
	e := newEnv(t, func(s *Stream) { s.pingInterval = iv }, 0)
	start := time.Now()
	c := e.open(t, readTok, "")
	if f := c.next(t); f.event != "" || f.id == "" { // the cursor frame
		t.Fatalf("first frame = %q", f.raw)
	}
	f := c.next(t)
	first := time.Since(start)
	if f.event != cockpitapi.StreamEventPing {
		t.Fatalf("second frame = %q, want the immediate ping", f.raw)
	}
	if first > iv/2 {
		t.Fatalf("the first ping took %v with a %v interval: not immediate", first, iv)
	}
	if f = c.next(t); f.event != cockpitapi.StreamEventPing {
		t.Fatalf("third frame = %q", f.raw)
	}
	if gap := time.Since(start) - first; gap < iv*8/10 {
		t.Fatalf("second ping %v after the first, want a whole %v interval", gap, iv)
	}
}

// TestImmediatePingOrderOnEveryKindOfConnection: cursor, replay, then ping.
func TestImmediatePingOrderOnEveryKindOfConnection(t *testing.T) {
	e := newEnv(t, func(s *Stream) { s.pingInterval = time.Hour }, 0)
	e.st.Publish(cockpitapi.StreamEventBus, "m")

	// A stale resume: the four wakes, then the ping, and nothing else.
	c := e.open(t, machTok, e.st.cursor(0))
	for i, typ := range wakeTypes {
		if f := c.next(t); f.event != typ {
			t.Fatalf("frame %d = %q, want a %s wake before the ping", i, f.raw, typ)
		}
	}
	if f := c.next(t); f.event != cockpitapi.StreamEventPing {
		t.Fatalf("frame after the replay = %q, want the ping", f.raw)
	}
	if _, ok, _ := c.try(100 * time.Millisecond); ok {
		t.Fatal("an extra frame followed the ping")
	}

	// A resume at the current cursor has no cursor frame and no replay, but
	// still gets the ping at once.
	c = e.open(t, machTok, e.st.cursor(e.st.seq))
	if f := c.next(t); f.event != cockpitapi.StreamEventPing {
		t.Fatalf("current-cursor resume began with %q, want the ping", f.raw)
	}
}
