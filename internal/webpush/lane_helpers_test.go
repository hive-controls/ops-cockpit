package webpush

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
)

// The lane's tests use a verifier of their own (the tiers are tested in
// package auth, the real chain and cookie in internal/app): a bearer names a
// principal, and the cookie "person" is a signed-in person.
const (
	credRead    = "read"
	credAdmin   = "admin"
	credMachine = "mach:m1"
	credPerson  = "person"
)

type laneVerifier struct{}

func (laneVerifier) Verify(r *http.Request) (auth.Principal, error) {
	if len(r.Header.Values("Authorization")) > 0 {
		tok, err := auth.Bearer(r)
		if err != nil {
			return auth.Principal{}, err
		}
		switch tok {
		case credRead:
			return auth.Principal{Kind: auth.KindRead}, nil
		case credAdmin:
			return auth.Principal{Kind: auth.KindAdmin}, nil
		case credMachine:
			return auth.Principal{Kind: auth.KindMachine, MachineID: "m1"}, nil
		}
		return auth.Principal{}, auth.ErrInvalidCredential
	}
	if c, err := r.Cookie("s"); err == nil && c.Value == credPerson {
		return auth.Principal{Kind: auth.KindHuman, SessionID: "s1"}, nil
	}
	return auth.Principal{}, auth.ErrNoCredential
}

// testKeys is a feature.Keys that records every purpose asked for. Each
// purpose gets the SHA-256 of seed and the purpose, unless set says otherwise.
type testKeys struct {
	mu    sync.Mutex
	seed  string
	set   map[string][]byte
	asked []string
}

func (k *testKeys) DeriveKey(purpose string) []byte {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.asked = append(k.asked, purpose)
	if b, ok := k.set[purpose]; ok {
		return b
	}
	sum := sha256.Sum256([]byte(k.seed + "\x00" + purpose))
	return sum[:]
}

func (k *testKeys) purposes() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.asked...)
}

// pushed is one message the fake sender was given.
type pushed struct {
	sub Subscription
	msg Message
}

// fakePusher is the lane's Pusher in a test. answer decides each result
// (nil: accepted).
type fakePusher struct {
	mu     sync.Mutex
	got    []pushed
	answer func(i int, sub Subscription) (Result, error)
}

func (f *fakePusher) Send(_ context.Context, sub Subscription, msg Message) (Result, error) {
	f.mu.Lock()
	i := len(f.got)
	f.got = append(f.got, pushed{sub: sub, msg: msg})
	answer := f.answer
	f.mu.Unlock()
	if answer != nil {
		return answer(i, sub)
	}
	return Result{Status: http.StatusCreated, Accepted: true, Attempts: 1}, nil
}

func (f *fakePusher) all() []pushed {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pushed(nil), f.got...)
}

func (f *fakePusher) setAnswer(a func(int, Subscription) (Result, error)) {
	f.mu.Lock()
	f.answer = a
	f.mu.Unlock()
}

func newLog(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func logText(l *lockedWriter) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.String()
}

type laneEnv struct {
	t     *testing.T
	s     *Service
	h     http.Handler
	db    *store.DB
	clock *clock
	push  *fakePusher // nil when the env was made with another Pusher
	keys  *testKeys
	logs  *lockedWriter
	done  chan struct{}
	// bodies are every answer body the env saw, for the log and echo checks.
	mu     sync.Mutex
	bodies []string
}

// newLaneEnv serves the lane, on, over a fresh database, with a fake sender
// that accepts every message.
func newLaneEnv(t *testing.T) *laneEnv {
	t.Helper()
	push := &fakePusher{}
	e := newLaneEnvWith(t, func(*clock) Pusher { return push })
	e.push = push
	return e
}

// newLaneEnvWith is newLaneEnv with the Pusher mk makes on the env's clock.
func newLaneEnvWith(t *testing.T, mk func(*clock) Pusher) *laneEnv {
	t.Helper()
	return newLaneEnvAt(t, t.TempDir(), &testKeys{seed: "one"}, mk)
}

func newLaneEnvAt(t *testing.T, dir string, keys *testKeys, mk func(*clock) Pusher) *laneEnv {
	t.Helper()
	e := &laneEnv{t: t, clock: &clock{t: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)}, keys: keys,
		logs: &lockedWriter{w: &bytes.Buffer{}}, done: make(chan struct{}, 256)}
	cfg := config.Config{WebPush: true, Approvals: true, WebPushContact: testContact}
	e.s = New(cfg, mk(e.clock))
	e.s.now = e.clock.now
	e.s.done = func() { e.done <- struct{}{} }
	f := e.s.Feature()
	e.db = storetest.Open(t, dir, store.MigrationSet{Owner: f.Name, FS: f.Migrations})
	t.Cleanup(func() { _ = e.db.Close() })
	log := newLog(e.logs)
	rt := httpapi.NewRouter(laneVerifier{}, log)
	f.Register(rt, feature.Deps{DB: e.db, Logger: log, Keys: keys, BaseContext: context.Background()})
	t.Cleanup(e.s.Close) // before the database closes
	e.h = httpapi.Chain(rt, httpapi.ChainOptions{Logger: log})
	return e
}

// do sends one request. cred is a bearer, credPerson (the cookie) or "".
func (e *laneEnv) do(method, path, cred string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	var r io.Reader = http.NoBody
	switch b := body.(type) {
	case nil:
	case string:
		r = strings.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		r = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, r)
	switch cred {
	case "":
	case credPerson:
		req.AddCookie(&http.Cookie{Name: "s", Value: credPerson})
	default:
		req.Header.Set("Authorization", "Bearer "+cred)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, req)
	e.mu.Lock()
	e.bodies = append(e.bodies, w.Body.String())
	e.mu.Unlock()
	return w
}

func (e *laneEnv) want(w *httptest.ResponseRecorder, status int, what string) {
	e.t.Helper()
	if w.Code != status {
		e.t.Fatalf("%s: %d %s, want %d", what, w.Code, w.Body.String(), status)
	}
}

// waitSends waits until n more sends have finished (answer recorded, or
// nothing sent).
func (e *laneEnv) waitSends(n int) {
	e.t.Helper()
	for range n {
		select {
		case <-e.done:
		case <-time.After(10 * time.Second):
			e.t.Fatal("a send did not finish")
		}
	}
}

// quiet reports that no send finishes within d.
func (e *laneEnv) quiet(d time.Duration) bool {
	select {
	case <-e.done:
		return false
	case <-time.After(d):
		return true
	}
}

// browser is a subscription a browser would make.
type browser struct {
	endpoint string
	priv     *ecdh.PrivateKey
	auth     []byte
}

var endpointSeq int

func (e *laneEnv) newBrowser() browser {
	e.t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		e.t.Fatal(err)
	}
	a := make([]byte, 16)
	_, _ = rand.Read(a)
	endpointSeq++
	return browser{endpoint: "https://push.example.com/send/secretPathSegment" + strings.Repeat("x", endpointSeq), priv: priv, auth: a}
}

func (b browser) request(keyID, replaces string) SubscriptionRequest {
	enc := base64.RawURLEncoding
	return SubscriptionRequest{Endpoint: b.endpoint, P256dh: enc.EncodeToString(b.priv.PublicKey().Bytes()),
		Auth: enc.EncodeToString(b.auth), KeyID: keyID, Replaces: replaces}
}

func (e *laneEnv) keyID() string { return e.s.key.id }

func (e *laneEnv) put(b browser, replaces string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do("PUT", RouteSubscription, credPerson, b.request(e.keyID(), replaces))
}

// subscribe stores b and waits for its test push; it returns the id.
func (e *laneEnv) subscribe(b browser) string {
	e.t.Helper()
	w := e.put(b, "")
	e.want(w, http.StatusCreated, "subscribe")
	e.waitSends(1)
	return e.idOf(w)
}

func (e *laneEnv) idOf(w *httptest.ResponseRecorder) string {
	e.t.Helper()
	var d Device
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || d.ID == "" {
		e.t.Fatalf("no device in %q: %v", w.Body.String(), err)
	}
	return d.ID
}

// device reads one device through the devices route.
func (e *laneEnv) device(id string) (Device, bool) {
	e.t.Helper()
	w := e.do("POST", RouteDevices, credPerson, "{}")
	e.want(w, http.StatusOK, "devices")
	if strings.Contains(w.Body.String(), "last_status") {
		e.t.Fatalf("the devices answer shows the push service's status: %s", w.Body.String())
	}
	for _, d := range decodeDevices(e.t, w.Body.Bytes()) {
		if d.ID == id {
			return d, true
		}
	}
	return Device{}, false
}

// record reads one device as the operator's list shows it (with the status).
func (e *laneEnv) record(id string) Record {
	e.t.Helper()
	list, err := List(context.Background(), e.s.db)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, r := range list {
		if r.ID == id {
			return r
		}
	}
	e.t.Fatalf("no record %s", id)
	return Record{}
}

func (e *laneEnv) state(id string) string {
	e.t.Helper()
	d, ok := e.device(id)
	if !ok {
		return "(gone)"
	}
	return d.State
}

// payloadOf decodes the payload of one push.
func payloadOf(t *testing.T, p pushed) payload {
	t.Helper()
	var v payload
	dec := json.NewDecoder(bytes.NewReader(p.msg.Payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("payload %s: %v", p.msg.Payload, err)
	}
	return v
}

// ack posts the receipt of message n to sid with mac.
func (e *laneEnv) ack(sid string, n int64, mac string) *httptest.ResponseRecorder {
	e.t.Helper()
	w := e.do("POST", RouteAck, "", AckRequest{SID: sid, N: n, Ack: mac})
	e.want(w, http.StatusNoContent, "ack")
	return w
}

func (e *laneEnv) rows() int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM webpush_subscriptions`).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}
