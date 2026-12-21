package approvals

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// The test credentials. The lane's tests use a verifier of their own (the
// tiers themselves are tested in package auth, and the real chain with the
// real session cookie in internal/app): a bearer names a principal, and the
// cookie "person" is a signed-in person (the real session profile has already
// checked the Origin when it yields one).
const (
	tokRead   = "read"
	tokAdmin  = "admin"
	tokShared = "shared"  // the shared machine token: machine tier, bound to no machine
	tokM1     = "mach:m1" // the per-machine token of machine m1; "mach:<id>" is any machine's
	tokM2     = "mach:m2"
	person    = "person"
)

type testVerifier struct{}

func (testVerifier) Verify(r *http.Request) (auth.Principal, error) {
	if len(r.Header.Values("Authorization")) > 0 {
		tok, err := auth.Bearer(r)
		if err != nil {
			return auth.Principal{}, err
		}
		switch tok {
		case tokRead:
			return auth.Principal{Kind: auth.KindRead}, nil
		case tokAdmin:
			return auth.Principal{Kind: auth.KindAdmin}, nil
		case tokShared:
			return auth.Principal{Kind: auth.KindMachine}, nil
		}
		if id, ok := strings.CutPrefix(tok, "mach:"); ok {
			return auth.Principal{Kind: auth.KindMachine, MachineID: id}, nil
		}
		return auth.Principal{}, auth.ErrInvalidCredential
	}
	if c, err := r.Cookie("s"); err == nil && c.Value == person {
		return auth.Principal{Kind: auth.KindHuman, SessionID: "s1"}, nil
	}
	return auth.Principal{}, auth.ErrNoCredential
}

// clock is the server's injected clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// wakes records the wake events the lane publishes.
type wakes struct {
	mu     sync.Mutex
	events []string // "type:id"
}

func (w *wakes) Publish(eventType, id string) {
	w.mu.Lock()
	w.events = append(w.events, eventType+":"+id)
	w.mu.Unlock()
}

func (w *wakes) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.events
	w.events = nil
	return out
}

// holders is a feature.MachineTokens whose answer a test sets.
type holders struct {
	mu   sync.Mutex
	ids  map[string]bool
	fail bool
}

func (h *holders) HoldsMachineToken(_ context.Context, id string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fail {
		return false, errors.New("token table unreadable")
	}
	return h.ids[id], nil
}

func (h *holders) issue(id string) {
	h.mu.Lock()
	h.ids[id] = true
	h.mu.Unlock()
}

// notices records what the lane tells its feature.Notifier.
type notices struct {
	mu  sync.Mutex
	got []string // "request_id machine_id life_end"
}

func (n *notices) ApprovalWaiting(requestID, machineID string, lifeEnd time.Time) {
	n.mu.Lock()
	n.got = append(n.got, requestID+" "+machineID+" "+lifeEnd.UTC().Format(time.RFC3339Nano))
	n.mu.Unlock()
}

func (n *notices) take() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := n.got
	n.got = nil
	return out
}

type env struct {
	t     *testing.T
	h     http.Handler
	clock *clock
	wakes *wakes
	notes *notices
	hold  *holders
	db    *store.DB
	logs  *bytes.Buffer
}

// newEnv serves the lane, on, over a fresh database, with machines m1 and m2
// holding tokens.
func newEnv(t *testing.T) *env {
	t.Helper()
	return newEnvAt(t, t.TempDir())
}

// newEnvAt is newEnv over the database in dir, made if it is not there.
func newEnvAt(t *testing.T, dir string) *env {
	t.Helper()
	e := &env{t: t, clock: &clock{now: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}, wakes: &wakes{}, notes: &notices{},
		hold: &holders{ids: map[string]bool{"m1": true, "m2": true}}, logs: &bytes.Buffer{}}
	f := newFeature(true, e.clock.Now)
	e.db = storetest.Open(t, dir, store.MigrationSet{Owner: f.Name, FS: f.Migrations})
	t.Cleanup(func() { _ = e.db.Close() })
	log := slog.New(slog.NewTextHandler(&lockedWriter{w: e.logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rt := httpapi.NewRouter(testVerifier{}, log)
	f.Register(rt, feature.Deps{DB: e.db, Logger: log, Publisher: e.wakes, MachineTokens: e.hold, Notifier: e.notes, BaseContext: context.Background()})
	e.h = rt
	return e
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// do sends one request. cred is a bearer, person (the cookie) or "".
func (e *env) do(method, path, cred string, body any) *httptest.ResponseRecorder {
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
	case person:
		req.AddCookie(&http.Cookie{Name: "s", Value: person})
	default:
		req.Header.Set("Authorization", "Bearer "+cred)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, req)
	return w
}

func (e *env) want(w *httptest.ResponseRecorder, status int, what string) {
	e.t.Helper()
	if w.Code != status {
		e.t.Fatalf("%s: %d %s, want %d", what, w.Code, w.Body.String(), status)
	}
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
	return v
}

func randHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func randB64(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// upload is a valid upload for machine, made now by the server's clock and
// living ttl.
func (e *env) upload(machine string, ttl time.Duration) cockpitapi.ApprovalUpload {
	now := e.clock.Now()
	return cockpitapi.ApprovalUpload{
		ApprovalCode:  randHex(e.t, 4),
		Challenge:     randB64(e.t, cockpitapi.ApprovalChallengeBytes),
		CommandDigest: randHex(e.t, 32),
		CommandText:   "git push --force origin topic-secret-text",
		CreatedAt:     now.Format(time.RFC3339),
		CredentialIDs: []string{randB64(e.t, 16), randB64(e.t, 32)},
		ExpiresAt:     now.Add(ttl).Format(time.RFC3339),
		Folder:        "folder-secret/sub",
		Harness:       "claude",
		MachineID:     machine,
		RepoName:      "repo-secret",
		RequestID:     randHex(e.t, 16),
		RPID:          "rp-secret.example.com",
		Rules:         []cockpitapi.ApprovalRule{{RuleID: "git-force-push", Words: "force push"}},
		SessionHint:   "abcd1234",
	}
}

func (e *env) intent(machine string, ttl time.Duration) cockpitapi.EnrolmentIntent {
	now := e.clock.Now()
	return cockpitapi.EnrolmentIntent{
		CreatedAt:    now.Format(time.RFC3339),
		EnrolmentID:  randHex(e.t, 16),
		ExpiresAt:    now.Add(ttl).Format(time.RFC3339),
		Label:        "label-secret",
		MachineID:    machine,
		PopChallenge: randB64(e.t, cockpitapi.ApprovalChallengeBytes),
		RegChallenge: randB64(e.t, cockpitapi.ApprovalChallengeBytes),
		RPID:         "cockpit.example.com",
	}
}

func (e *env) assertion() cockpitapi.ApprovalAssertion {
	return cockpitapi.ApprovalAssertion{
		AuthenticatorData: randB64(e.t, 37),
		ClientDataJSON:    randB64(e.t, 120),
		CredentialID:      randB64(e.t, 16),
		Signature:         randB64(e.t, 70),
		UserHandle:        randB64(e.t, 8),
	}
}

func path(id, suffix string) string { return cockpitapi.RouteApprovals + "/" + id + suffix }
