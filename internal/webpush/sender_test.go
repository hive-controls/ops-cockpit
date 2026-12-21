package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/webpush/wpcrypto"
)

const (
	testContact = "https://cockpit.example.com"
	// The httptest certificate names example.com, so the endpoints of the
	// tests use that name; the dial seam sends every connection to the
	// test server.
	testHost     = "example.com"
	testPath     = "/push/k7Qm2ZsecretPathSegmentXv9"
	testEndpoint = "https://" + testHost + testPath
	testPayload  = `{"v":1,"kind":"test","marker":"payload-text-never-logged"}`
)

// clock is the sender's time in a test.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// seen is one request the fake push service received.
type seen struct {
	path   string
	header http.Header
	body   []byte
}

type fixture struct {
	t      *testing.T
	s      *Sender
	srv    *httptest.Server
	clock  *clock
	logs   *bytes.Buffer
	browse *ecdh.PrivateKey
	auth   []byte
	sub    Subscription
	dial   dialFunc // every connection goes to the fake push service

	mu    sync.Mutex
	reqs  []seen
	waits []time.Duration
}

// newFixture starts a fake push service whose handler answers the n-th
// request (from 0) and a sender whose connections all go to it.
func newFixture(t *testing.T, answer func(n int, w http.ResponseWriter, r *http.Request)) *fixture {
	t.Helper()
	f := &fixture{t: t, clock: &clock{t: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)}, logs: &bytes.Buffer{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		n := len(f.reqs)
		f.reqs = append(f.reqs, seen{path: r.URL.Path, header: r.Header.Clone(), body: b})
		f.mu.Unlock()
		answer(n, w, r)
	}))
	t.Cleanup(f.srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(f.srv.Certificate())
	addr := f.srv.Listener.Addr().String()
	f.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewJSONHandler(&lockedWriter{w: f.logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f.s, err = newSender(key, testContact, log, f.dial, pool)
	if err != nil {
		t.Fatal(err)
	}
	f.s.now = f.clock.now
	f.s.wait = func(ctx context.Context, d time.Duration) error {
		f.mu.Lock()
		f.waits = append(f.waits, d)
		f.mu.Unlock()
		f.clock.add(d)
		return nil
	}
	f.browse, _ = ecdh.P256().GenerateKey(rand.Reader)
	f.auth = make([]byte, 16)
	rand.Read(f.auth)
	f.sub = Subscription{ID: "sub-0001", Endpoint: testEndpoint, P256dh: f.browse.PublicKey().Bytes(), Auth: f.auth}
	return f
}

type lockedWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func (f *fixture) send(ttl time.Duration) Result {
	f.t.Helper()
	r, err := f.s.Send(context.Background(), f.sub, Message{Payload: []byte(testPayload), Expires: f.clock.now().Add(ttl), Topic: "req-0001"})
	if err != nil {
		f.t.Fatalf("Send: %v", err)
	}
	return r
}

func (f *fixture) requests() []seen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]seen(nil), f.reqs...)
}

func (f *fixture) waited() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Duration(nil), f.waits...)
}

func status(codes ...int) func(int, http.ResponseWriter, *http.Request) {
	return func(n int, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(codes[min(n, len(codes)-1)])
	}
}

// open decrypts a request body as the browser does (RFC 8291), with code of
// its own.
func (f *fixture) open(body []byte) []byte {
	f.t.Helper()
	if len(body) != 86+wpcrypto.PaddedSize+16 {
		f.t.Fatalf("the body is %d octets", len(body))
	}
	salt, keyID := body[:16], body[21:86]
	as, err := ecdh.P256().NewPublicKey(keyID)
	if err != nil {
		f.t.Fatal(err)
	}
	secret, _ := f.browse.ECDH(as)
	mac := func(k, d []byte) []byte { m := hmac.New(sha256.New, k); m.Write(d); return m.Sum(nil) }
	info := append(append(append([]byte("WebPush: info\x00"), f.browse.PublicKey().Bytes()...), keyID...), 1)
	prk := mac(salt, mac(mac(f.auth, secret), info))
	block, _ := aes.NewCipher(mac(prk, []byte("Content-Encoding: aes128gcm\x00\x01"))[:16])
	gcm, _ := cipher.NewGCM(block)
	pt, err := gcm.Open(nil, mac(prk, []byte("Content-Encoding: nonce\x00\x01"))[:12], body[86:], nil)
	if err != nil {
		f.t.Fatalf("the browser cannot decrypt the body: %v", err)
	}
	return pt
}

// claimsOf verifies the Authorization header's token against the sender's
// key and returns its claims.
func (f *fixture) claimsOf(auth string) (map[string]any, string) {
	f.t.Helper()
	rest, ok := strings.CutPrefix(auth, "vapid t=")
	if !ok {
		f.t.Fatalf("Authorization %q is not the vapid scheme", auth)
	}
	tok, k, ok := strings.Cut(rest, ", k=")
	if !ok {
		f.t.Fatalf("Authorization has no k=")
	}
	pub, _ := f.s.key.PublicKey.Bytes()
	if k != base64.RawURLEncoding.EncodeToString(pub) {
		f.t.Errorf("k= is not the sender's public key")
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		f.t.Fatalf("the token has %d parts", len(parts))
	}
	dec := func(s string) []byte { b, _ := base64.RawURLEncoding.DecodeString(s); return b }
	sig := dec(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(sig) != 64 || !ecdsa.Verify(&f.s.key.PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		f.t.Fatal("the token does not verify with the sender's key")
	}
	if string(dec(parts[0])) != `{"typ":"JWT","alg":"ES256"}` {
		f.t.Errorf("header %s", dec(parts[0]))
	}
	var c map[string]any
	if err := json.Unmarshal(dec(parts[1]), &c); err != nil {
		f.t.Fatal(err)
	}
	return c, tok
}

func TestSendRequest(t *testing.T) {
	f := newFixture(t, status(http.StatusCreated))
	r := f.send(60 * time.Second)
	if !r.Accepted || r.Gone || r.Failure != "" || r.Status != 201 || r.Attempts != 1 {
		t.Fatalf("result %+v", r)
	}
	reqs := f.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	q := reqs[0]
	if q.path != testPath {
		t.Errorf("path %q", q.path)
	}
	sum := sha256.Sum256([]byte("req-0001"))
	for h, want := range map[string]string{
		"Content-Encoding": "aes128gcm",
		"Content-Type":     "application/octet-stream",
		"Ttl":              "60",
		"Urgency":          "high",
		"Topic":            base64.RawURLEncoding.EncodeToString(sum[:])[:32],
	} {
		if got := q.header.Get(h); got != want {
			t.Errorf("%s: %q, want %q", h, got, want)
		}
	}
	if len(q.header.Get("Topic")) != 32 {
		t.Errorf("Topic is %d characters", len(q.header.Get("Topic")))
	}
	pt := f.open(q.body)
	if !bytes.Equal(pt[:len(testPayload)], []byte(testPayload)) || pt[len(testPayload)] != 2 || len(bytes.Trim(pt[len(testPayload)+1:], "\x00")) != 0 {
		t.Errorf("the record is not the payload, 0x02 and zeros")
	}

	c, _ := f.claimsOf(q.header.Get("Authorization"))
	if c["aud"] != "https://"+testHost {
		t.Errorf("aud %v, want the endpoint's origin", c["aud"])
	}
	if c["sub"] != testContact {
		t.Errorf("sub %v", c["sub"])
	}
	exp := time.Unix(int64(c["exp"].(float64)), 0)
	if left := exp.Sub(f.clock.now()); left != 12*time.Hour || left > 24*time.Hour {
		t.Errorf("exp is %v ahead, want 12h (at most 24h)", left)
	}
}

func TestSendAudIsTheOriginWithoutPort(t *testing.T) {
	f := newFixture(t, status(http.StatusCreated))
	f.sub.Endpoint = "https://EXAMPLE.com:443" + testPath
	f.send(time.Minute)
	c, _ := f.claimsOf(f.requests()[0].header.Get("Authorization"))
	if c["aud"] != "https://example.com" {
		t.Errorf("aud %v", c["aud"])
	}
}

func TestSendAnswers(t *testing.T) {
	for _, c := range []struct {
		code     int
		accepted bool
		gone     bool
		failure  Failure
	}{
		{201, true, false, ""},
		{404, false, true, ""},
		{410, false, true, ""},
		{401, false, false, FailureAuth},
		{403, false, false, FailureAuth},
		{413, false, false, FailureTooLarge},
		{400, false, false, FailureRefused},
		{418, false, false, FailureRefused},
		{200, false, false, FailureRefused},
		{202, false, false, FailureRefused},
	} {
		t.Run(strconv.Itoa(c.code), func(t *testing.T) {
			f := newFixture(t, status(c.code))
			r := f.send(time.Minute)
			if r.Accepted != c.accepted || r.Gone != c.gone || r.Failure != c.failure || r.Status != c.code || r.Attempts != 1 {
				t.Fatalf("result %+v", r)
			}
			if n := len(f.requests()); n != 1 {
				t.Fatalf("%d requests: a final answer was retried", n)
			}
		})
	}
}

func TestSendTooLargeIsLoggedAsAnError(t *testing.T) {
	f := newFixture(t, status(413))
	f.send(time.Minute)
	if !strings.Contains(f.logs.String(), `"level":"ERROR"`) {
		t.Fatalf("413 not logged as an error: %s", f.logs)
	}
}

func TestSendDoesNotFollowARedirect(t *testing.T) {
	f := newFixture(t, func(n int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			w.WriteHeader(201)
			return
		}
		http.Redirect(w, r, "https://"+testHost+"/elsewhere", http.StatusFound)
	})
	r := f.send(time.Minute)
	if r.Failure != FailureRefused || r.Status != 302 || r.Attempts != 1 {
		t.Fatalf("result %+v", r)
	}
	for _, q := range f.requests() {
		if q.path == "/elsewhere" {
			t.Fatal("the redirect was followed")
		}
	}
}

func TestSendRetriesA5xxOnce(t *testing.T) {
	f := newFixture(t, status(503, 201))
	r := f.send(time.Minute)
	if !r.Accepted || r.Attempts != 2 {
		t.Fatalf("result %+v", r)
	}
	if w := f.waited(); len(w) != 1 || w[0] != 2*time.Second {
		t.Fatalf("waits %v, want one of 2s", w)
	}
	// The retry's TTL is what is left.
	if ttl := f.requests()[1].header.Get("TTL"); ttl != "58" {
		t.Errorf("retry TTL %s, want 58", ttl)
	}

	f = newFixture(t, status(500))
	r = f.send(time.Minute)
	if r.Failure != FailureUnreachable || r.Status != 500 || r.Attempts != 2 || len(f.requests()) != 2 {
		t.Fatalf("result %+v after %d requests, want unreachable after 2", r, len(f.requests()))
	}
}

func TestSendNoRetryPastTheTTL(t *testing.T) {
	f := newFixture(t, status(503, 201))
	r := f.send(10 * time.Second) // not more than 10 seconds left
	if r.Failure != FailureUnreachable || r.Attempts != 1 || len(f.requests()) != 1 || len(f.waited()) != 0 {
		t.Fatalf("result %+v, %d requests: retried with 10 seconds of TTL", r, len(f.requests()))
	}
	f = newFixture(t, status(503, 201))
	if r := f.send(11 * time.Second); r.Attempts != 2 {
		t.Fatalf("result %+v: no retry with 11 seconds of TTL", r)
	}
}

func TestSendRetriesA429AfterRetryAfter(t *testing.T) {
	retryAfter := func(v string, codes ...int) func(int, http.ResponseWriter, *http.Request) {
		return func(n int, w http.ResponseWriter, _ *http.Request) {
			code := codes[min(n, len(codes)-1)]
			if code == 429 && v != "" {
				w.Header().Set("Retry-After", v)
			}
			w.WriteHeader(code)
		}
	}
	for _, c := range []struct {
		name     string
		header   string
		ttl      time.Duration
		codes    []int
		attempts int
		wait     time.Duration
		failure  Failure
	}{
		{"seconds", "5", time.Minute, []int{429, 201}, 2, 5 * time.Second, ""},
		{"at the limit", "30", time.Minute, []int{429, 201}, 2, 30 * time.Second, ""},
		{"over the limit", "31", time.Minute, []int{429, 201}, 1, 0, FailureRateLimited},
		{"no header", "", time.Minute, []int{429, 201}, 1, 0, FailureRateLimited},
		{"not a number", "soon", time.Minute, []int{429, 201}, 1, 0, FailureRateLimited},
		{"negative", "-1", time.Minute, []int{429, 201}, 1, 0, FailureRateLimited},
		{"past the TTL", "20", 15 * time.Second, []int{429, 201}, 1, 0, FailureRateLimited},
		{"twice", "1", time.Minute, []int{429}, 2, time.Second, FailureRateLimited},
		{"an HTTP date", time.Date(2026, 12, 21, 9, 0, 7, 0, time.UTC).Format(http.TimeFormat), time.Minute, []int{429, 201}, 2, 7 * time.Second, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, retryAfter(c.header, c.codes...))
			r := f.send(c.ttl)
			if r.Attempts != c.attempts || r.Failure != c.failure || r.Accepted != (c.failure == "") {
				t.Fatalf("result %+v", r)
			}
			w := f.waited()
			if c.wait == 0 && len(w) != 0 || c.wait != 0 && (len(w) != 1 || w[0] != c.wait) {
				t.Fatalf("waits %v, want %v", w, c.wait)
			}
		})
	}
}

func TestSendTimeoutIsUnreachableAndRetried(t *testing.T) {
	f := newFixture(t, func(n int, w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			// Close without an answer: a handler that returns gets an implicit
			// 200, which can race the client's own close at its deadline.
			panic(http.ErrAbortHandler)
		case <-time.After(5 * time.Second):
		}
	})
	f.s.attemptTimeout = 200 * time.Millisecond
	r := f.send(time.Minute)
	if r.Failure != FailureUnreachable || r.Status != 0 || r.Attempts != 2 {
		t.Fatalf("result %+v", r)
	}
	if !strings.Contains(f.logs.String(), `"cause":"timeout"`) {
		t.Errorf("the timeout is not named in the log: %s", f.logs)
	}
}

func TestSendNetworkErrorIsUnreachable(t *testing.T) {
	f := newFixture(t, status(201))
	f.srv.Close()
	r := f.send(time.Minute)
	if r.Failure != FailureUnreachable || r.Status != 0 || r.Attempts != 2 {
		t.Fatalf("result %+v", r)
	}
}

func TestSendReadsABoundedAnswer(t *testing.T) {
	f := newFixture(t, func(n int, w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		chunk := bytes.Repeat([]byte("x"), 32<<10)
		for {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			if r.Context().Err() != nil {
				return
			}
		}
	})
	f.s.attemptTimeout = 3 * time.Second
	start := time.Now()
	r := f.send(time.Minute)
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Fatalf("Send took %v on an endless answer: the read is not bounded", took)
	}
	if !r.Accepted {
		t.Fatalf("result %+v", r)
	}
}

func TestSendKeepsOneTokenPerHostAndRenewsIt(t *testing.T) {
	f := newFixture(t, status(201))
	token := func() string {
		f.send(time.Minute)
		reqs := f.requests()
		_, tok := f.claimsOf(reqs[len(reqs)-1].header.Get("Authorization"))
		return tok
	}
	first := token()
	if again := token(); again != first {
		t.Fatal("a second send made a new token")
	}
	f.clock.add(11 * time.Hour) // exactly one hour left
	if kept := token(); kept != first {
		t.Fatal("renewed with one hour left")
	}
	f.clock.add(time.Second) // less than one hour left
	renewed := token()
	if renewed == first {
		t.Fatal("not renewed with less than one hour left")
	}
	reqs := f.requests()
	c, _ := f.claimsOf(reqs[len(reqs)-1].header.Get("Authorization"))
	if exp := time.Unix(int64(c["exp"].(float64)), 0); !exp.Equal(f.clock.now().Add(12 * time.Hour)) {
		t.Errorf("renewed exp %v", exp)
	}

	// Another push service gets a token of its own, with its own aud.
	other, err := f.s.authorization("https://push.example.net")
	if err != nil {
		t.Fatal(err)
	}
	c, tok := f.claimsOf(other)
	if tok == renewed || c["aud"] != "https://push.example.net" {
		t.Fatalf("the other host's token: aud %v, same token %v", c["aud"], tok == renewed)
	}
}

func TestSendRefusesWithoutSending(t *testing.T) {
	f := newFixture(t, status(201))
	exp := f.clock.now().Add(time.Minute)
	bad := func(mut func(*Subscription, *Message)) error {
		sub, msg := f.sub, Message{Payload: []byte(testPayload), Expires: exp}
		mut(&sub, &msg)
		_, err := f.s.Send(context.Background(), sub, msg)
		return err
	}
	cases := map[string]func(*Subscription, *Message){
		"http endpoint":   func(s *Subscription, _ *Message) { s.Endpoint = "http://" + testHost + testPath },
		"IP literal":      func(s *Subscription, _ *Message) { s.Endpoint = "https://203.0.113.7" + testPath },
		"port 8443":       func(s *Subscription, _ *Message) { s.Endpoint = "https://" + testHost + ":8443" + testPath },
		"off-curve key":   func(s *Subscription, _ *Message) { k := bytes.Clone(s.P256dh); k[64] ^= 1; s.P256dh = k },
		"short secret":    func(s *Subscription, _ *Message) { s.Auth = s.Auth[:15] },
		"large payload":   func(_ *Subscription, m *Message) { m.Payload = make([]byte, wpcrypto.MaxPlaintext+1) },
		"expired":         func(_ *Subscription, m *Message) { m.Expires = exp.Add(-time.Minute) },
		"under a second":  func(_ *Subscription, m *Message) { m.Expires = exp.Add(-time.Minute + 500*time.Millisecond) },
		"zero expiry":     func(_ *Subscription, m *Message) { m.Expires = time.Time{} },
		"endpoint absent": func(s *Subscription, _ *Message) { s.Endpoint = "" },
	}
	for name, mut := range cases {
		if err := bad(mut); err == nil {
			t.Errorf("%s: sent", name)
		}
	}
	if err := bad(func(_ *Subscription, m *Message) { m.Expires = exp.Add(-time.Minute) }); !errors.Is(err, ErrExpired) {
		t.Errorf("expired: %v", err)
	}
	if n := len(f.requests()); n != 0 {
		t.Fatalf("%d requests were made", n)
	}
}

func TestNewSenderChecksKeyAndContact(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	for _, c := range []string{"https://cockpit.example.com", "mailto:ops@example.com"} {
		if _, err := NewSender(key, c, nil); err != nil {
			t.Errorf("%q refused: %v", c, err)
		}
	}
	for _, c := range []string{"", "cockpit.example.com", "http://cockpit.example.com", "mailto:", "mailto:nobody", "https://", "ftp://cockpit.example.com"} {
		if _, err := NewSender(key, c, nil); err == nil {
			t.Errorf("contact %q accepted", c)
		}
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if _, err := NewSender(p384, testContact, nil); err == nil {
		t.Error("a P-384 key accepted")
	}
}

// TestNewSenderConnectsOnlyThroughTheGuard: the sender NewSender returns
// (no test seam) refuses a name that resolves to loopback when it connects.
func TestNewSenderConnectsOnlyThroughTheGuard(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	var logs bytes.Buffer
	s, err := NewSender(key, testContact, slog.New(slog.NewJSONHandler(&lockedWriter{w: &logs}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	sub := Subscription{ID: "sub-local", Endpoint: "https://localhost/push/x", P256dh: ua.PublicKey().Bytes(), Auth: make([]byte, 16)}
	// Ten seconds of TTL: no retry, so no real wait.
	r, err := s.Send(context.Background(), sub, Message{Payload: []byte("{}"), Expires: time.Now().Add(10 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if r.Failure != FailureUnreachable || r.Attempts != 1 {
		t.Fatalf("result %+v", r)
	}
	if !strings.Contains(logs.String(), `"cause":"address refused"`) {
		t.Fatalf("not refused by the address rule: %s", logs.String())
	}
}

// TestLogNeverHoldsTheSecrets runs every kind of answer and checks the log
// for the endpoint's path, the browser's keys, the token, the payload and
// the body.
func TestLogNeverHoldsTheSecrets(t *testing.T) {
	var all bytes.Buffer
	var secrets []string
	run := func(answer func(int, http.ResponseWriter, *http.Request), closed bool) {
		f := newFixture(t, answer)
		f.s.attemptTimeout = 300 * time.Millisecond
		if closed {
			f.srv.Close()
		}
		f.send(time.Minute)
		all.Write(f.logs.Bytes())
		enc := base64.RawURLEncoding
		secrets = append(secrets, testPath, strings.TrimPrefix(testPath, "/push/"), testEndpoint,
			enc.EncodeToString(f.sub.P256dh), enc.EncodeToString(f.sub.Auth),
			base64.StdEncoding.EncodeToString(f.sub.P256dh), base64.StdEncoding.EncodeToString(f.sub.Auth),
			"payload-text-never-logged")
		for _, q := range f.requests() {
			_, tok := f.claimsOf(q.header.Get("Authorization"))
			secrets = append(secrets, tok, strings.Split(tok, ".")[2], enc.EncodeToString(q.body), base64.StdEncoding.EncodeToString(q.body))
		}
	}
	body := func(code int, b string) func(int, http.ResponseWriter, *http.Request) {
		return func(_ int, w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			io.WriteString(w, b)
		}
	}
	run(status(201), false)
	run(status(404), false)
	run(status(403), false)
	run(status(413), false)
	run(status(503), false)
	run(body(410, `{"reason":"Unregistered"}`), false)
	run(body(400, `{"reason":"`+testPath+`"}`), false)
	run(body(429, `{"reason":"Too<b>Many"}`), false)
	run(body(400, `{"reason":"`+strings.Repeat("A", 41)+`"}`), false)
	run(func(_ int, w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, testEndpoint+"/next", http.StatusFound)
	}, false)
	run(func(_ int, w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		panic(http.ErrAbortHandler) // no implicit 200 (TestSendTimeoutIsUnreachableAndRetried)
	}, false)
	run(status(201), true)

	out := all.String()
	for _, s := range secrets {
		if s != "" && strings.Contains(out, s) {
			t.Errorf("the log holds %q", s)
		}
	}
	for _, want := range []string{`"host":"example.com"`, `"subscription":"sub-0001"`, `"reason":"Unregistered"`, `"attempt":2`, `"status":503`, `"failure":"auth"`} {
		if !strings.Contains(out, want) {
			t.Errorf("the log lacks %s", want)
		}
	}
	if strings.Contains(out, "Too<b>Many") || strings.Contains(out, "Too\\u003cb\\u003eMany") {
		t.Error("a reason that is not letters was logged")
	}
	if strings.Contains(out, strings.Repeat("A", 41)) {
		t.Error("a reason of 41 letters was logged")
	}
}

// TestSendUsesAFreshSaltAndKeyPerMessage: with a repeated salt and one-time
// key, two messages to one subscription would share the content key and the
// nonce (AES-GCM nonce reuse).
func TestSendUsesAFreshSaltAndKeyPerMessage(t *testing.T) {
	f := newFixture(t, status(201))
	f.send(time.Minute)
	f.send(time.Minute)
	reqs := f.requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests", len(reqs))
	}
	a, b := reqs[0].body, reqs[1].body
	for i, body := range [][]byte{a, b} {
		if len(body) != 86+wpcrypto.PaddedSize+16 {
			t.Fatalf("body %d is %d octets, want 358", i, len(body))
		}
		if bytes.Equal(body[0:16], make([]byte, 16)) {
			t.Errorf("body %d: the salt is all zero", i)
		}
	}
	if bytes.Equal(a[0:16], b[0:16]) {
		t.Error("two messages share the salt")
	}
	if bytes.Equal(a[21:86], b[21:86]) {
		t.Error("two messages share the one-time key")
	}
}

// TestSendVerifiesTheServerCertificate: on the system's roots the test
// server's certificate is not trusted, so nothing reaches the server.
func TestSendVerifiesTheServerCertificate(t *testing.T) {
	f := newFixture(t, status(201))
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := newSender(signer, testContact, slog.New(slog.DiscardHandler), f.dial, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Ten seconds of TTL: no retry, so no real wait.
	r, err := s.Send(context.Background(), f.sub, Message{Payload: []byte("{}"), Expires: time.Now().Add(10 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if r.Accepted || r.Failure != FailureUnreachable {
		t.Fatalf("result %+v, want unreachable on an untrusted certificate", r)
	}
	if n := len(f.requests()); n != 0 {
		t.Fatalf("the server saw %d requests", n)
	}
}

// TestSendHonoursTheCallersCancel: the caller's context ends both the wait
// before a retry and an attempt in progress, with the real wait.
func TestSendHonoursTheCallersCancel(t *testing.T) {
	block := func(_ int, _ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			panic(http.ErrAbortHandler) // no implicit 200 (TestSendTimeoutIsUnreachableAndRetried)
		case <-time.After(5 * time.Second):
		}
	}
	for name, answer := range map[string]func(int, http.ResponseWriter, *http.Request){
		"the wait before the retry": status(503),
		"an attempt":                block,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, answer)
			f.s.wait = sleep
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			start := time.Now()
			if _, err := f.s.Send(ctx, f.sub, Message{Payload: []byte("{}"), Expires: f.clock.now().Add(time.Minute)}); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(start); took > time.Second {
				t.Fatalf("Send took %v after a caller deadline of 150ms", took)
			}
		})
	}
}
