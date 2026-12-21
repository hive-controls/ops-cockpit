package app

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/webpush"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// pushService is the fake sender of the web push tests: the lane hands it
// every message, and answer decides what the push service said.
type pushService struct {
	mu     sync.Mutex
	got    chan pushedMsg
	answer webpush.Result
}

type pushedMsg struct {
	sub webpush.Subscription
	msg webpush.Message
}

func newPushService() *pushService {
	return &pushService{got: make(chan pushedMsg, 64), answer: webpush.Result{Status: 201, Accepted: true, Attempts: 1}}
}

func (p *pushService) Send(_ context.Context, sub webpush.Subscription, msg webpush.Message) (webpush.Result, error) {
	p.mu.Lock()
	a := p.answer
	p.mu.Unlock()
	p.got <- pushedMsg{sub: sub, msg: msg}
	return a, nil
}

func (p *pushService) answerWith(r webpush.Result) {
	p.mu.Lock()
	p.answer = r
	p.mu.Unlock()
}

// next is the next message the lane sent; it fails after 10 seconds.
func (p *pushService) next(t *testing.T) (pushedMsg, map[string]any) {
	t.Helper()
	select {
	case m := <-p.got:
		var v map[string]any
		if err := json.Unmarshal(m.msg.Payload, &v); err != nil {
			t.Fatalf("payload %s: %v", m.msg.Payload, err)
		}
		return m, v
	case <-time.After(10 * time.Second):
		t.Fatal("no push arrived")
		return pushedMsg{}, nil
	}
}

// TestWebPushThroughTheRealWiring is the integration test of web push: the
// real wiring, sign-in and verifier chain, a machine's real upload. One push
// per new machine upload; none for an admin upload, a retry, an answer, a
// status or a request about to expire; a forged, replayed or stale receipt
// does not make the device live, the right one does; a 410 removes it.
func TestWebPushThroughTheRealWiring(t *testing.T) {
	ps := newPushService()
	w := startLiveWith(t, liveOpts{approvals: true, tiers: true, push: ps})
	cookie := w.signIn()
	asPerson := []string{"Cookie", cookie.Name + "=" + cookie.Value, "Origin", w.origin}

	k := w.do("GET", webpush.RouteKey, "", nil, "Cookie", cookie.Name+"="+cookie.Value)
	if k.status != 200 {
		t.Fatalf("key: %d %s", k.status, k.body)
	}
	var key webpush.KeyResponse
	_ = json.Unmarshal(k.body, &key)

	browserKey, _ := ecdh.P256().GenerateKey(rand.Reader)
	secret := make([]byte, 16)
	_, _ = rand.Read(secret)
	enc := base64.RawURLEncoding
	sub := webpush.SubscriptionRequest{Endpoint: "https://push.example.com/send/a1b2c3", P256dh: enc.EncodeToString(browserKey.PublicKey().Bytes()),
		Auth: enc.EncodeToString(secret), KeyID: key.KeyID}
	put := w.do("PUT", webpush.RouteSubscription, "", mustMarshal(t, sub), asPerson...)
	if put.status != http.StatusCreated {
		t.Fatalf("subscribe: %d %s", put.status, put.body)
	}
	var dev webpush.Device
	_ = json.Unmarshal(put.body, &dev)
	// A bearer may not subscribe, the admin token included.
	if a := w.do("PUT", webpush.RouteSubscription, w.admin, mustMarshal(t, sub)); a.status != http.StatusForbidden {
		t.Fatalf("admin subscribe: %d", a.status)
	}

	devices := func() []webpush.Device {
		t.Helper()
		a := w.do("POST", webpush.RouteDevices, "", []byte(`{}`), asPerson...)
		if a.status != 200 {
			t.Fatalf("devices: %d %s", a.status, a.body)
		}
		var d webpush.DevicesResponse
		_ = json.Unmarshal(a.body, &d)
		return d.Devices
	}
	ack := func(p map[string]any) {
		t.Helper()
		body, _ := json.Marshal(p)
		if a := w.do("POST", webpush.RouteAck, "", body); a.status != http.StatusNoContent {
			t.Fatalf("ack: %d %s", a.status, a.body)
		}
	}
	stateIs := func(want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			d := devices()
			if len(d) == 1 && d[0].State == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("devices %+v, want one %s", d, want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	// The test push of the new subscription, and its receipt.
	m, p := ps.next(t)
	if p["kind"] != "test" || p["sid"] != dev.ID || m.sub.Endpoint != sub.Endpoint {
		t.Fatalf("test push %v", p)
	}
	stateIs(webpush.StateArmed)
	testReceipt := map[string]any{"sid": p["sid"], "n": p["n"], "ack": p["ack"]}
	ack(testReceipt)
	stateIs(webpush.StateLive)

	// A machine's new upload: exactly one push, carrying the machine id and
	// nothing else of the request.
	m1, m2, m3 := w.token("m1"), w.token("m2"), w.token("m3")
	up := liveUpload(t, "m1")
	if a := w.do("POST", cockpitapi.RouteApprovals, m1, mustMarshal(t, up)); a.status != http.StatusCreated {
		t.Fatalf("upload: %d %s", a.status, a.body)
	}
	m, p = ps.next(t)
	if p["kind"] != "approval" || p["rid"] != up.RequestID || p["mid"] != "m1" || p["sid"] != dev.ID {
		t.Fatalf("approval push %v", p)
	}
	for field := range p {
		switch field {
		case "v", "kind", "rid", "exp", "sid", "n", "ack", "mid":
		default:
			t.Errorf("the payload has a field %q", field)
		}
	}
	for _, text := range []string{up.CommandText, up.RepoName, up.Folder, up.ApprovalCode, up.SessionHint, up.Harness} {
		if strings.Contains(string(m.msg.Payload), text) {
			t.Errorf("the payload holds %q", text)
		}
	}
	if m.msg.Topic != up.RequestID || m.msg.Expires.Format(time.RFC3339) != up.ExpiresAt {
		t.Errorf("topic %q, expires %v; want the request id and its expiry", m.msg.Topic, m.msg.Expires)
	}
	stateIs(webpush.StateArmed) // accepted, not yet confirmed
	approval := map[string]any{"sid": p["sid"], "n": p["n"], "ack": p["ack"]}

	// None of these pushes: a retry, an admin upload (an id with no token),
	// a request about to expire, an answer, a machine's status.
	if a := w.do("POST", cockpitapi.RouteApprovals, m1, mustMarshal(t, up)); a.status != http.StatusOK {
		t.Fatalf("retry: %d", a.status)
	}
	if a := w.do("POST", cockpitapi.RouteApprovals, w.admin, mustMarshal(t, liveUpload(t, "m9"))); a.status != http.StatusCreated {
		t.Fatalf("admin upload: %d %s", a.status, a.body)
	}
	short := liveUpload(t, "m2")
	short.ExpiresAt = time.Now().UTC().Add(4 * time.Second).Format(time.RFC3339)
	if a := w.do("POST", cockpitapi.RouteApprovals, m2, mustMarshal(t, short)); a.status != http.StatusCreated {
		t.Fatalf("short upload: %d %s", a.status, a.body)
	}
	if a := w.do("POST", cockpitapi.RouteApprovals+"/"+up.RequestID+cockpitapi.ApprovalsDenySuffix, "", []byte(`{}`), asPerson...); a.status != http.StatusOK {
		t.Fatalf("deny: %d %s", a.status, a.body)
	}
	st := cockpitapi.ApprovalStatus{At: time.Now().UTC().Format(time.RFC3339), State: cockpitapi.ApprovalStateDenied}
	if a := w.do("POST", cockpitapi.RouteApprovals+"/"+up.RequestID+cockpitapi.ApprovalsStatusSuffix, m1, mustMarshal(t, st)); a.status != http.StatusNoContent {
		t.Fatalf("status: %d %s", a.status, a.body)
	}
	// The next push must be this one: the worker takes notices in order, so
	// any push of the steps above would have come first.
	sentinel := liveUpload(t, "m3")
	if a := w.do("POST", cockpitapi.RouteApprovals, m3, mustMarshal(t, sentinel)); a.status != http.StatusCreated {
		t.Fatalf("upload: %d", a.status)
	}
	_, p = ps.next(t)
	if p["rid"] != sentinel.RequestID {
		t.Fatalf("the next push is for %v, want the m3 request: a retry, an admin upload, a short request, an answer or a status was pushed", p["rid"])
	}
	stateIs(webpush.StateArmed)

	// Receipts: forged, replayed, stale (an earlier message's), then right.
	forged := map[string]any{"sid": p["sid"], "n": p["n"], "ack": "A" + p["ack"].(string)[1:]}
	if forged["ack"] == p["ack"] {
		forged["ack"] = "B" + p["ack"].(string)[1:]
	}
	ack(forged)
	ack(testReceipt) // replayed
	ack(approval)    // stale: message 2, and message 3 has been sent
	time.Sleep(100 * time.Millisecond)
	stateIs(webpush.StateArmed)
	ack(map[string]any{"sid": p["sid"], "n": p["n"], "ack": p["ack"]})
	stateIs(webpush.StateLive)

	// A 410 removes the subscription.
	ps.answerWith(webpush.Result{Status: 410, Gone: true, Attempts: 1})
	if a := w.do("POST", cockpitapi.RouteApprovals, m2, mustMarshal(t, liveUpload(t, "m2"))); a.status != http.StatusCreated {
		t.Fatalf("upload: %d %s", a.status, a.body)
	}
	ps.next(t)
	deadline := time.Now().Add(5 * time.Second)
	for len(devices()) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("a 410 did not remove the device")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestWebPushOffServesNothingAndTouchesNothing: with web push off (the
// default, also with approvals on) every route is the API's 404, the
// notifier is nil, and a stored subscription of another key is left alone
// (no start-up purge ran).
func TestWebPushOffServesNothingAndTouchesNothing(t *testing.T) {
	dir := t.TempDir()
	db, err := openStore(context.Background(), dir, offFeatures(), slog.New(slog.NewTextHandler(io.Discard, nil)), true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Unguarded().ExecContext(context.Background(), `INSERT INTO webpush_subscriptions
		(id, endpoint, p256dh, auth, key_id, created_at, created_ns) VALUES (?, 'https://push.example.com/x', zeroblob(65), zeroblob(16), 'deadbeef', 'x', 0)`,
		strings.Repeat("a", 32)); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	w := startLiveWith(t, liveOpts{approvals: true, tiers: true, dir: dir})
	cookie := w.signIn()
	asPerson := []string{"Cookie", cookie.Name + "=" + cookie.Value, "Origin", w.origin}
	for _, r := range []struct{ method, path string }{
		{"GET", webpush.RouteKey}, {"PUT", webpush.RouteSubscription}, {"POST", webpush.RouteDevices},
		{"POST", webpush.RouteSubscription + "/" + strings.Repeat("a", 32) + webpush.TestSuffix},
		{"DELETE", webpush.RouteSubscription + "/" + strings.Repeat("a", 32)}, {"POST", webpush.RouteAck},
	} {
		a := w.do(r.method, r.path, "", []byte(`{}`), asPerson...)
		var eb cockpitapi.ErrorBody
		if a.status != http.StatusNotFound || json.Unmarshal(a.body, &eb) != nil || eb.Error == "" {
			t.Errorf("%s %s: %d %s, want the API's 404", r.method, r.path, a.status, a.body)
		}
	}
	// A machine's upload is stored as ever, and nothing is told.
	m1 := w.token("m1")
	if a := w.do("POST", cockpitapi.RouteApprovals, m1, mustMarshal(t, liveUpload(t, "m1"))); a.status != http.StatusCreated {
		t.Fatalf("upload: %d", a.status)
	}
	var n int
	if err := w.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM webpush_subscriptions WHERE key_id = 'deadbeef'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the stored row: %d, %v; want it left alone", n, err)
	}
	if webpush.New(config.Config{Approvals: true}, nil).Notifier() != nil {
		t.Fatal("the lane is a notifier while off")
	}
}
