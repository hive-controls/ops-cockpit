package webpush

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/webpush/wpcrypto"
)

// TestOffIsNothing: with --web-push off the lane registers nothing, is no
// notifier, derives no key and its notifier call does nothing.
func TestOffIsNothing(t *testing.T) {
	s := New(config.Config{Approvals: true}, &fakePusher{})
	f := s.Feature()
	if f.Register != nil {
		t.Fatal("the lane registers routes while off")
	}
	if f.Migrations == nil || f.Name != "webpush" {
		t.Fatal("the lane's table must exist either way")
	}
	if len(f.Capabilities()) != 0 {
		t.Fatal("the lane advertises a capability")
	}
	if s.Notifier() != nil {
		t.Fatal("the lane is a notifier while off")
	}
	s.ApprovalWaiting(strings.Repeat("a", 32), "m1", time.Now().Add(time.Minute))
	if len(s.queue) != 0 {
		t.Fatal("a notice was queued while off")
	}
	s.Close() // a no-op when off
	if s.key.priv != nil || s.ackKey != nil {
		t.Fatal("a key was derived while off")
	}
}

// TestServerKeyIsDerivedFromTheSessionKey: the same session key gives the
// same key and id, another gives another; the id is the first 8 hex digits
// of SHA-256 of the public key, which the key route publishes.
func TestServerKeyIsDerivedFromTheSessionKey(t *testing.T) {
	keyOf := func(seed string) KeyResponse {
		keys := &testKeys{seed: seed}
		e := newLaneEnvAt(t, t.TempDir(), keys, func(*clock) Pusher { return &fakePusher{} })
		w := e.do("GET", RouteKey, credRead, nil)
		e.want(w, http.StatusOK, "key")
		var k KeyResponse
		if err := json.Unmarshal(w.Body.Bytes(), &k); err != nil {
			t.Fatal(err)
		}
		if p := keys.purposes(); len(p) != 2 || p[0] != vapidPurpose || p[1] != ackPurpose {
			t.Fatalf("purposes asked: %q", p)
		}
		return k
	}
	a, b, c := keyOf("one"), keyOf("one"), keyOf("two")
	if a != b {
		t.Fatalf("one session key gave two server keys: %+v %+v", a, b)
	}
	if a.KeyID == c.KeyID || a.PublicKey == c.PublicKey {
		t.Fatal("another session key gave the same server key")
	}
	pub, err := base64.RawURLEncoding.DecodeString(a.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ecdh.P256().NewPublicKey(pub); err != nil || len(pub) != 65 {
		t.Fatalf("the public key is not an uncompressed P-256 point: %v", err)
	}
	sum := sha256.Sum256(pub)
	if a.KeyID != hex.EncodeToString(sum[:4]) {
		t.Fatalf("key id %s, want the first 8 hex digits of SHA-256 of the public key", a.KeyID)
	}
	// The scalar must be on the curve: the private key derives the published key.
	keys := &testKeys{seed: "one"}
	sk, err := deriveServerKey(keys)
	if err != nil || sk.public != a.PublicKey || sk.id != a.KeyID {
		t.Fatalf("derive: %v", err)
	}
}

// TestServerKeyIsDerivedAgainWhenNotAScalar: a value at or above the
// curve's order is not a key; the next purpose is used.
func TestServerKeyIsDerivedAgainWhenNotAScalar(t *testing.T) {
	ff := make([]byte, 32)
	for i := range ff {
		ff[i] = 0xff
	}
	keys := &testKeys{seed: "one", set: map[string][]byte{vapidPurpose: ff, vapidPurpose + "/1": make([]byte, 32)}}
	k, err := deriveServerKey(keys)
	if err != nil {
		t.Fatal(err)
	}
	if p := keys.purposes(); strings.Join(p, ",") != vapidPurpose+","+vapidPurpose+"/1,"+vapidPurpose+"/2" {
		t.Fatalf("purposes %q", p)
	}
	want, _ := deriveServerKey(&testKeys{seed: "one", set: map[string][]byte{vapidPurpose: (&testKeys{seed: "one"}).DeriveKey(vapidPurpose + "/2")}})
	if k.id != want.id {
		t.Fatal("the key is not the one of the third purpose")
	}
}

// TestPurgeAtStartRemovesAnotherKeysDevices: a row made with another server
// key is deleted when the lane starts; one of its own key stays.
func TestPurgeAtStartRemovesAnotherKeysDevices(t *testing.T) {
	dir := t.TempDir()
	e := newLaneEnvAt(t, dir, &testKeys{seed: "one"}, func(*clock) Pusher { return &fakePusher{} })
	mine := e.subscribe(e.newBrowser())
	other := e.newBrowser()
	if _, err := e.db.Unguarded().ExecContext(context.Background(), `INSERT INTO webpush_subscriptions
		(id, endpoint, p256dh, auth, key_id, created_at, created_ns) VALUES (?, ?, ?, ?, 'deadbeef', 'x', 0)`,
		strings.Repeat("b", 32), other.endpoint, other.priv.PublicKey().Bytes(), other.auth); err != nil {
		t.Fatal(err)
	}
	e.s.Close()
	_ = e.db.Close()
	e2 := newLaneEnvAt(t, dir, &testKeys{seed: "one"}, func(*clock) Pusher { return &fakePusher{} })
	if n := e2.rows(); n != 1 {
		t.Fatalf("%d rows after start, want 1", n)
	}
	if _, ok := e2.device(mine); !ok {
		t.Fatal("the device of the current key was removed")
	}
	if !strings.Contains(logText(e2.logs), `"msg":"web push: removed the devices of an earlier server key","devices":1`) {
		t.Fatalf("no purge line: %s", logText(e2.logs))
	}
	if !strings.Contains(logText(e2.logs), `"msg":"web push: on","key":"`+e2.keyID()+`","devices":1`) {
		t.Fatalf("no start-up line: %s", logText(e2.logs))
	}
	// A new session key: the earlier device goes too.
	e2.s.Close()
	_ = e2.db.Close()
	e3 := newLaneEnvAt(t, dir, &testKeys{seed: "two"}, func(*clock) Pusher { return &fakePusher{} })
	if n := e3.rows(); n != 0 {
		t.Fatalf("%d rows after the session key changed, want 0", n)
	}
}

// TestSubscribeAndTestPush: a new subscription is 201 with its device, gets
// one test push whose payload is well formed; the same PUT again is 200 and
// sends nothing.
func TestSubscribeAndTestPush(t *testing.T) {
	e := newLaneEnv(t)
	b := e.newBrowser()
	w := e.put(b, "")
	e.want(w, http.StatusCreated, "subscribe")
	var d Device
	_ = json.Unmarshal(w.Body.Bytes(), &d)
	if !validID(d.ID) || d.Host != "push.example.com" || d.KeyID != e.keyID() || d.State != StatePresentInert || d.CreatedAt == "" {
		t.Fatalf("device %+v", d)
	}
	e.waitSends(1)
	got := e.push.all()
	if len(got) != 1 {
		t.Fatalf("%d pushes, want the one test push", len(got))
	}
	p := payloadOf(t, got[0])
	if p.V != 1 || p.Kind != KindTest || p.SID != d.ID || p.N != 1 || p.RID != "" || p.MID != "" || p.Exp != "" {
		t.Fatalf("test payload %+v", p)
	}
	if !receiptValid(e.s.ackKey, d.ID, 1, p.Ack) {
		t.Fatal("the payload's receipt is not valid")
	}
	if got[0].msg.Topic != "" || !got[0].msg.Expires.Equal(e.clock.now().Add(testTTL)) {
		t.Fatalf("test message topic %q expires %v", got[0].msg.Topic, got[0].msg.Expires)
	}
	if s := got[0].sub; s.Endpoint != b.endpoint || string(s.Auth) != string(b.auth) || s.ID != d.ID {
		t.Fatal("the push went to another subscription")
	}
	if st := e.state(d.ID); st != StateArmed {
		t.Fatalf("after an accepted test push: %s, want armed", st)
	}
	again := e.put(b, "")
	e.want(again, http.StatusOK, "the same subscription again")
	if e.idOf(again) != d.ID {
		t.Fatal("the same subscription got another id")
	}
	if !e.quiet(200 * time.Millisecond) {
		t.Fatal("the same PUT again sent a push")
	}
}

// TestSubscribeRefusals: each rule is 400 (or 409, 413) and stores nothing;
// a refused endpoint is never echoed.
func TestSubscribeRefusals(t *testing.T) {
	e := newLaneEnv(t)
	b := e.newBrowser()
	ok := b.request(e.keyID(), "")
	long := "https://push.example.com/" + strings.Repeat("a", MaxEndpointBytes)
	enc := base64.RawURLEncoding
	offCurve := append([]byte{4}, make([]byte, 64)...)
	cases := []struct {
		name   string
		mod    func(r *SubscriptionRequest)
		raw    string
		status int
	}{
		{"http", func(r *SubscriptionRequest) { r.Endpoint = "http://push.example.com/secretA" }, "", 400},
		{"port 444", func(r *SubscriptionRequest) { r.Endpoint = "https://push.example.com:444/secretB" }, "", 400},
		{"IPv4 literal", func(r *SubscriptionRequest) { r.Endpoint = "https://1.2.3.4/secretC" }, "", 400},
		{"IPv6 literal", func(r *SubscriptionRequest) { r.Endpoint = "https://[2a01::1]/secretD" }, "", 400},
		{"user info", func(r *SubscriptionRequest) { r.Endpoint = "https://u:p@push.example.com/secretE" }, "", 400},
		{"fragment", func(r *SubscriptionRequest) { r.Endpoint = "https://push.example.com/secretF#x" }, "", 400},
		{"too long", func(r *SubscriptionRequest) { r.Endpoint = long }, "", 400},
		{"not absolute", func(r *SubscriptionRequest) { r.Endpoint = "/secretG" }, "", 400},
		{"empty endpoint", func(r *SubscriptionRequest) { r.Endpoint = "" }, "", 400},
		{"p256dh short", func(r *SubscriptionRequest) { r.P256dh = enc.EncodeToString(make([]byte, 64)) }, "", 400},
		{"p256dh off the curve", func(r *SubscriptionRequest) { r.P256dh = enc.EncodeToString(offCurve) }, "", 400},
		{"p256dh not base64", func(r *SubscriptionRequest) { r.P256dh = "!!" }, "", 400},
		{"auth 15 octets", func(r *SubscriptionRequest) { r.Auth = enc.EncodeToString(make([]byte, 15)) }, "", 400},
		{"auth 17 octets", func(r *SubscriptionRequest) { r.Auth = enc.EncodeToString(make([]byte, 17)) }, "", 400},
		{"replaces not an id", func(r *SubscriptionRequest) { r.Replaces = "XYZ" }, "", 400},
		{"another key", func(r *SubscriptionRequest) { r.KeyID = "00000000" }, "", 409},
		{"no key id", func(r *SubscriptionRequest) { r.KeyID = "" }, "", 409},
		{"not JSON", nil, "{", 400},
		{"an array", nil, "[]", 400},
		{"over-long body", nil, `{"endpoint":"` + strings.Repeat("a", maxSubscriptionBody) + `"}`, 413},
	}
	for _, c := range cases {
		var body any = c.raw
		if c.mod != nil {
			r := ok
			c.mod(&r)
			body = r
		}
		w := e.do("PUT", RouteSubscription, credPerson, body)
		if w.Code != c.status {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body.String(), c.status)
			continue
		}
		if c.status == 400 && c.mod != nil {
			for _, secret := range []string{"secretA", "secretB", "secretC", "secretD", "secretE", "secretF", "secretG", "secretPath", "push.example.com", "1.2.3.4", "2a01::1"} {
				if strings.Contains(w.Body.String(), secret) {
					t.Errorf("%s: the answer echoes %q: %s", c.name, secret, w.Body.String())
				}
			}
		}
		var eb struct{ Error string }
		if json.Unmarshal(w.Body.Bytes(), &eb) != nil || eb.Error == "" {
			t.Errorf("%s: not an ErrorBody: %s", c.name, w.Body.String())
		}
	}
	if n := e.rows(); n != 0 {
		t.Fatalf("%d rows stored by refused PUTs", n)
	}
	if !e.quiet(100 * time.Millisecond) {
		t.Fatal("a refused PUT sent a push")
	}
}

// TestEveryRouteRefusesTheWrongCaller: the person routes refuse every
// bearer (403) and no credential (401); the key route needs a credential;
// the receipt needs none. Wrong methods are 405.
func TestEveryRouteRefusesTheWrongCaller(t *testing.T) {
	e := newLaneEnv(t)
	id := e.subscribe(e.newBrowser())
	req := e.newBrowser().request(e.keyID(), "")
	person := []struct {
		method, path string
		body         any
	}{
		{"PUT", RouteSubscription, req},
		{"POST", RouteDevices, "{}"},
		{"POST", RouteSubscription + "/" + id + TestSuffix, "{}"},
		{"DELETE", RouteSubscription + "/" + id, nil},
	}
	for _, r := range person {
		for cred, want := range map[string]int{"": 401, credRead: 403, credMachine: 403, credAdmin: 403, "unknown": 401} {
			if w := e.do(r.method, r.path, cred, r.body); w.Code != want {
				t.Errorf("%s %s by %q: %d, want %d", r.method, r.path, cred, w.Code, want)
			}
		}
	}
	if w := e.do("GET", RouteKey, "", nil); w.Code != 401 {
		t.Errorf("key signed out: %d", w.Code)
	}
	for _, cred := range []string{credRead, credPerson, credMachine, credAdmin} {
		if w := e.do("GET", RouteKey, cred, nil); w.Code != 200 {
			t.Errorf("key by %q: %d", cred, w.Code)
		}
	}
	for _, m := range []struct{ method, path string }{
		{"POST", RouteKey}, {"GET", RouteSubscription}, {"POST", RouteSubscription}, {"GET", RouteDevices},
		{"GET", RouteSubscription + "/" + id + TestSuffix}, {"GET", RouteAck}, {"PUT", RouteAck},
	} {
		if w := e.do(m.method, m.path, credPerson, "{}"); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: %d, want 405", m.method, m.path, w.Code)
		}
	}
	if e.rows() != 1 {
		t.Fatal("a refused caller changed the table")
	}
}

// TestDevicesAndRemove: the device list, a test push's limit, removal.
func TestDevicesAndRemove(t *testing.T) {
	e := newLaneEnv(t)
	a := e.subscribe(e.newBrowser())
	e.clock.add(time.Second)
	b := e.subscribe(e.newBrowser())
	w := e.do("POST", RouteDevices, credPerson, "{}")
	e.want(w, http.StatusOK, "devices")
	list := decodeDevices(t, w.Body.Bytes())
	if len(list) != 2 || list[0].ID != a || list[1].ID != b {
		t.Fatalf("devices %+v, want a then b", list)
	}
	for _, body := range []string{"null", "[]", "1"} {
		if w := e.do("POST", RouteDevices, credPerson, body); w.Code != 400 {
			t.Errorf("devices with %s: %d", body, w.Code)
		}
	}
	if w := e.do("POST", RouteDevices, credPerson, `{"x":"`+strings.Repeat("a", maxSmallBody)+`"}`); w.Code != 413 {
		t.Errorf("devices with an over-long body: %d", w.Code)
	}
	// A test push: the PUT's own test counts; then one per testEvery.
	test := RouteSubscription + "/" + a + TestSuffix
	w = e.do("POST", test, credPerson, "{}")
	e.want(w, http.StatusTooManyRequests, "a test right after the PUT's")
	if ra, _ := strconv.Atoi(w.Header().Get("Retry-After")); ra < 1 || ra > 30 {
		t.Errorf("Retry-After %q", w.Header().Get("Retry-After"))
	}
	e.clock.add(testEvery)
	e.want(e.do("POST", test, credPerson, "{}"), http.StatusAccepted, "a test after 30 seconds")
	e.waitSends(1)
	e.want(e.do("POST", test, credPerson, "{}"), http.StatusTooManyRequests, "a second test")
	e.clock.add(testEvery - time.Second)
	e.want(e.do("POST", test, credPerson, "{}"), http.StatusTooManyRequests, "a test one second early")
	e.clock.add(time.Second)
	e.want(e.do("POST", test, credPerson, "{}"), http.StatusAccepted, "the next test")
	e.waitSends(1)
	if w := e.do("POST", test, credPerson, `{"x":"`+strings.Repeat("a", maxSmallBody)+`"}`); w.Code != 413 {
		t.Errorf("test with an over-long body: %d", w.Code)
	}
	unknown := strings.Repeat("c", 32)
	for _, id := range []string{unknown, "not-an-id", strings.ToUpper(a)} {
		if w := e.do("POST", RouteSubscription+"/"+id+TestSuffix, credPerson, "{}"); w.Code != 404 {
			t.Errorf("test of %q: %d, want 404", id, w.Code)
		}
		if w := e.do("DELETE", RouteSubscription+"/"+id, credPerson, nil); w.Code != 404 {
			t.Errorf("remove %q: %d, want 404", id, w.Code)
		}
	}
	e.want(e.do("DELETE", RouteSubscription+"/"+a, credPerson, nil), http.StatusNoContent, "remove")
	e.want(e.do("DELETE", RouteSubscription+"/"+a, credPerson, nil), http.StatusNotFound, "remove again")
	if _, ok := e.device(a); ok || e.rows() != 1 {
		t.Fatal("the removed device is still listed")
	}
}

// TestTenDevices: the eleventh device is 409 and stores nothing; one that
// replaces its own earlier subscription fits.
func TestTenDevices(t *testing.T) {
	e := newLaneEnv(t)
	var ids []string
	for range MaxDevices {
		ids = append(ids, e.subscribe(e.newBrowser()))
	}
	w := e.put(e.newBrowser(), "")
	e.want(w, http.StatusConflict, "the eleventh device")
	if e.rows() != MaxDevices {
		t.Fatal("the eleventh device was stored")
	}
	e.clock.add(testWindow) // the ten test pushes used the server's minute
	w = e.put(e.newBrowser(), ids[3])
	e.want(w, http.StatusCreated, "a device that replaces its earlier subscription")
	e.waitSends(1)
	if _, ok := e.device(ids[3]); ok || e.rows() != MaxDevices {
		t.Fatal("the replaced subscription is still there")
	}
	// The same endpoint with new keys is a new subscription in its place.
	b := e.newBrowser()
	e.want(e.do("DELETE", RouteSubscription+"/"+ids[0], credPerson, nil), http.StatusNoContent, "remove")
	first := e.subscribe(b)
	b2 := e.newBrowser()
	b2.endpoint = b.endpoint
	w = e.put(b2, "")
	e.want(w, http.StatusCreated, "the same endpoint with other keys")
	e.waitSends(1)
	if e.idOf(w) == first || e.rows() != MaxDevices {
		t.Fatal("the endpoint's new keys did not replace its row")
	}
}

// TestDeviceStates is the state machine of one device: present-inert until a
// send finishes, armed when the push service took the latest message, live
// when the device confirmed it, present-inert again after a failure, and
// gone after a 410.
func TestDeviceStates(t *testing.T) {
	e := newLaneEnv(t)
	gate := make(chan struct{})
	e.push.setAnswer(func(i int, _ Subscription) (Result, error) {
		if i == 0 {
			<-gate // the first send is under way until the test lets it end
		}
		return Result{Status: 201, Accepted: true, Attempts: 1}, nil
	})
	w := e.put(e.newBrowser(), "")
	e.want(w, http.StatusCreated, "subscribe")
	id := e.idOf(w)
	for e.push.all() == nil {
		time.Sleep(5 * time.Millisecond)
	}
	if st := e.state(id); st != StatePresentInert {
		t.Fatalf("while the first send is under way: %s", st)
	}
	close(gate)
	e.waitSends(1)
	if st := e.state(id); st != StateArmed {
		t.Fatalf("accepted: %s", st)
	}
	p := payloadOf(t, e.push.all()[0])
	e.ack(id, p.N, p.Ack)
	d, _ := e.device(id)
	if d.State != StateLive || d.LastDeliveredAt == "" || d.LastAcceptedAt == "" || e.record(id).LastStatus != 201 || d.LastFailure != "" {
		t.Fatalf("after the receipt: %+v", d)
	}
	// A failure after live.
	e.push.setAnswer(func(int, Subscription) (Result, error) {
		return Result{Status: 403, Failure: FailureAuth, Attempts: 1}, nil
	})
	e.clock.add(testEvery)
	e.want(e.do("POST", RouteSubscription+"/"+id+TestSuffix, credPerson, "{}"), http.StatusAccepted, "test")
	e.waitSends(1)
	d, _ = e.device(id)
	if d.State != StatePresentInert || d.LastFailure != "auth" || e.record(id).LastStatus != 403 {
		t.Fatalf("after a failure: %+v", d)
	}
	// Accepted again, not yet confirmed: armed, and the failure is cleared.
	e.push.setAnswer(nil)
	e.clock.add(testEvery)
	e.want(e.do("POST", RouteSubscription+"/"+id+TestSuffix, credPerson, "{}"), http.StatusAccepted, "test")
	e.waitSends(1)
	if d, _ = e.device(id); d.State != StateArmed || d.LastFailure != "" {
		t.Fatalf("accepted after a failure: %+v", d)
	}
	// Nothing sent (a stored row breaking a rule): refused, present-inert.
	e.push.setAnswer(func(int, Subscription) (Result, error) { return Result{}, ErrEndpoint })
	e.clock.add(testEvery)
	e.want(e.do("POST", RouteSubscription+"/"+id+TestSuffix, credPerson, "{}"), http.StatusAccepted, "test")
	e.waitSends(1)
	if d, _ = e.device(id); d.State != StatePresentInert || d.LastFailure != "refused" {
		t.Fatalf("not sent: %+v", d)
	}
	// Expired before it could be sent: nothing changes.
	e.push.setAnswer(func(int, Subscription) (Result, error) { return Result{}, ErrExpired })
	e.clock.add(testEvery)
	e.want(e.do("POST", RouteSubscription+"/"+id+TestSuffix, credPerson, "{}"), http.StatusAccepted, "test")
	e.waitSends(1)
	if d2, _ := e.device(id); d2 != d {
		t.Fatalf("an expired message changed the device: %+v", d2)
	}
	// Gone.
	e.push.setAnswer(func(int, Subscription) (Result, error) { return Result{Status: 410, Gone: true, Attempts: 1}, nil })
	e.clock.add(testEvery)
	e.want(e.do("POST", RouteSubscription+"/"+id+TestSuffix, credPerson, "{}"), http.StatusAccepted, "test")
	e.waitSends(1)
	if _, ok := e.device(id); ok || e.rows() != 0 {
		t.Fatal("a 410 did not remove the device")
	}
}

// TestReceipt: only the right receipt for the latest message, once, makes a
// device live; a forged, replayed, stale, unknown or malformed one changes
// nothing and is still 204.
func TestReceipt(t *testing.T) {
	e := newLaneEnv(t)
	id := e.subscribe(e.newBrowser())
	first := payloadOf(t, e.push.all()[0])
	other := e.subscribe(e.newBrowser())
	// A second message to id: the first one's receipt is now stale.
	e.clock.add(testEvery)
	e.want(e.do("POST", RouteSubscription+"/"+id+TestSuffix, credPerson, "{}"), http.StatusAccepted, "test")
	e.waitSends(1)
	second := payloadOf(t, e.push.all()[2])
	if second.N != 2 || second.SID != id {
		t.Fatalf("second message %+v", second)
	}
	before, _ := e.device(id)
	forged := []byte(second.Ack)
	forged[0] ^= 1
	for name, body := range map[string]any{
		"forged MAC":           AckRequest{SID: id, N: 2, Ack: string(forged)},
		"another device's MAC": AckRequest{SID: other, N: 2, Ack: second.Ack},
		"another n's MAC":      AckRequest{SID: id, N: 3, Ack: second.Ack},
		"stale (message 1)":    AckRequest{SID: id, N: 1, Ack: first.Ack},
		// The MAC covers n: message 1's receipt does not confirm message 2.
		"message 1's MAC as message 2": AckRequest{SID: id, N: 2, Ack: first.Ack},
		"unknown sid":                  AckRequest{SID: strings.Repeat("d", 32), N: 2, Ack: receipt(e.s.ackKey, strings.Repeat("d", 32), 2)},
		"n zero":                       AckRequest{SID: id, N: 0, Ack: receipt(e.s.ackKey, id, 0)},
		"n negative":                   AckRequest{SID: id, N: -1, Ack: receipt(e.s.ackKey, id, -1)},
		"short MAC":                    AckRequest{SID: id, N: 2, Ack: second.Ack[:21]},
		"not JSON":                     "{",
		"empty":                        "",
		"null":                         "null",
	} {
		w := e.do("POST", RouteAck, "", body)
		if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
			t.Errorf("%s: %d %q, want an empty 204", name, w.Code, w.Body.String())
		}
		if d, _ := e.device(id); d != before {
			t.Fatalf("%s changed the device: %+v", name, d)
		}
	}
	if w := e.do("POST", RouteAck, "", `{"sid":"`+strings.Repeat("a", MaxAckBody)+`"}`); w.Code != 413 {
		t.Errorf("an over-long receipt: %d, want 413", w.Code)
	}
	// The right one, with any credential or none.
	e.clock.add(time.Second)
	e.ack(id, 2, second.Ack)
	d, _ := e.device(id)
	if d.State != StateLive || d.LastDeliveredAt != stamp(e.clock.now()) {
		t.Fatalf("after the right receipt: %+v", d)
	}
	// Replayed later: last_delivered_at does not move.
	e.clock.add(time.Minute)
	e.ack(id, 2, second.Ack)
	if d2, _ := e.device(id); d2 != d {
		t.Fatalf("a replayed receipt changed the device: %+v", d2)
	}
	if o, _ := e.device(other); o.State != StateArmed {
		t.Fatalf("the other device moved: %+v", o)
	}
}

// TestApprovalPush: ApprovalWaiting sends one approval push to every device
// with the request's life end as its expiry and its id as the topic; the
// payload names the machine id and nothing else of the request.
func TestApprovalPush(t *testing.T) {
	e := newLaneEnv(t)
	a := e.subscribe(e.newBrowser())
	b := e.subscribe(e.newBrowser())
	rid := strings.Repeat("e", 32)
	end := e.clock.now().Add(5 * time.Minute)
	e.s.ApprovalWaiting(rid, "build.01", end)
	e.waitSends(2)
	got := e.push.all()[2:]
	if len(got) != 2 {
		t.Fatalf("%d approval pushes, want 2", len(got))
	}
	to := map[string]bool{}
	for _, g := range got {
		p := payloadOf(t, g)
		to[p.SID] = true
		if p.Kind != KindApproval || p.RID != rid || p.MID != "build.01" || p.MIDCut || p.Exp != expStamp(end) || p.N != 2 {
			t.Errorf("payload %+v", p)
		}
		if !receiptValid(e.s.ackKey, p.SID, p.N, p.Ack) {
			t.Error("bad receipt")
		}
		if g.msg.Topic != rid || !g.msg.Expires.Equal(end) {
			t.Errorf("topic %q expires %v", g.msg.Topic, g.msg.Expires)
		}
		if len(g.msg.Payload) > wpcrypto.MaxPlaintext {
			t.Errorf("payload of %d octets", len(g.msg.Payload))
		}
	}
	if !to[a] || !to[b] {
		t.Fatalf("pushed to %v, want both devices", to)
	}
	// A request id that is not one is not pushed.
	e.s.ApprovalWaiting("not-a-request-id", "m1", end)
	if !e.quiet(150 * time.Millisecond) {
		t.Fatal("a malformed request id was pushed")
	}
}

// TestPayloadMachineID: the machine id is cut to MaxPayloadMachineID with
// mid_cut, left out when it breaks the machine id rule, and the longest
// payload fits one message.
func TestPayloadMachineID(t *testing.T) {
	key := make([]byte, 32)
	rid, sid := strings.Repeat("a", 32), strings.Repeat("b", 32)
	end := time.Date(2026, 12, 21, 9, 15, 0, 0, time.UTC)
	build := func(mid string, n int64) payload {
		raw, err := buildPayload(key, notice{kind: KindApproval, requestID: rid, machineID: mid, lifeEnd: end}, sid, n)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > wpcrypto.MaxPlaintext {
			t.Fatalf("%d octets: %s", len(raw), raw)
		}
		var p payload
		_ = json.Unmarshal(raw, &p)
		return p
	}
	if p := build("m1", 1); p.MID != "m1" || p.MIDCut {
		t.Errorf("short id: %+v", p)
	}
	exact := strings.Repeat("x", MaxPayloadMachineID)
	if p := build(exact, 1); p.MID != exact || p.MIDCut {
		t.Errorf("an id of exactly the limit: %+v", p)
	}
	long := strings.Repeat("~", 128)
	if p := build(long, maxMessageN); len(p.MID) != MaxPayloadMachineID || !p.MIDCut || p.N != maxMessageN {
		t.Errorf("long id: %+v", p)
	}
	for _, bad := range []string{"", ".", "..", "a b", "a\"b", "<script>", "a b", strings.Repeat("y", 129), "ü"} {
		if p := build(bad, 1); p.MID != "" || p.MIDCut {
			t.Errorf("machine id %q carried: %+v", bad, p)
		}
	}
	// The worst case is pinned: the longest payload the lane makes.
	raw, _ := buildPayload(key, notice{kind: KindApproval, requestID: rid, machineID: long, lifeEnd: end}, sid, maxMessageN)
	if want := `{"v":1,"kind":"approval","rid":"` + rid + `","exp":"2026-12-21T09:15:00Z","sid":"` + sid +
		`","n":9007199254740991,"ack":"` + receipt(key, sid, maxMessageN) + `","mid":"` + strings.Repeat("~", 40) + `","mid_cut":true}`; string(raw) != want {
		t.Fatalf("payload\n%s\nwant\n%s", raw, want)
	}
	if len(raw) != 252 {
		t.Fatalf("the longest payload is %d octets", len(raw))
	}
}

// TestQueueFullDropsWithoutBlocking: with no worker taking notices, the
// 33rd is dropped at once with one warning naming its request id.
func TestQueueFullDropsWithoutBlocking(t *testing.T) {
	logs := &lockedWriter{w: new(bytes.Buffer)}
	s := New(config.Config{WebPush: true, Approvals: true, WebPushContact: testContact}, &fakePusher{})
	s.log = newLog(logs)
	id := func(i int) string { return fmt.Sprintf("%032x", i) }
	start := time.Now()
	for i := range queueSize + 1 {
		s.ApprovalWaiting(id(i), "m1", time.Now().Add(time.Minute))
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the calls took %v: they must not wait for the worker", took)
	}
	if len(s.queue) != queueSize {
		t.Fatalf("%d notices queued, want %d", len(s.queue), queueSize)
	}
	text := logText(logs)
	if strings.Count(text, "the queue is full") != 1 || !strings.Contains(text, `"request_id":"`+id(queueSize)+`"`) {
		t.Fatalf("want one warning naming the dropped request: %s", text)
	}
	if queueSize != 32 {
		t.Errorf("queueSize %d, want 32", queueSize)
	}
}

// TestLogsAndAnswersHoldNoSecrets runs the lane's paths and checks every
// log line and every answer body for the endpoint's path, the browser's
// keys, the receipts and the payloads.
func TestLogsAndAnswersHoldNoSecrets(t *testing.T) {
	e := newLaneEnv(t)
	b := e.newBrowser()
	id := e.subscribe(b)
	kept := e.subscribe(e.newBrowser())
	e.s.ApprovalWaiting(strings.Repeat("f", 32), "m1", e.clock.now().Add(time.Minute))
	e.waitSends(1)
	e.waitSends(1)
	all := e.push.all()
	var p payload
	for _, g := range all[2:] {
		if q := payloadOf(t, g); q.SID == id {
			p = q
		}
	}
	e.ack(id, p.N, p.Ack)
	e.ack(id, p.N, "A"+p.Ack[1:])
	e.push.setAnswer(func(int, Subscription) (Result, error) { return Result{Failure: FailureUnreachable, Attempts: 2}, nil })
	e.clock.add(testEvery)
	e.want(e.do("POST", RouteSubscription+"/"+id+TestSuffix, credPerson, "{}"), http.StatusAccepted, "test")
	e.waitSends(1)
	e.push.setAnswer(func(int, Subscription) (Result, error) { return Result{Status: 410, Gone: true}, nil })
	e.clock.add(testEvery)
	e.want(e.do("POST", RouteSubscription+"/"+id+TestSuffix, credPerson, "{}"), http.StatusAccepted, "test")
	e.waitSends(1)
	bad := b.request(e.keyID(), "")
	bad.Endpoint = "http://push.example.com/send/secretPathSegment-refused"
	e.do("PUT", RouteSubscription, credPerson, bad)
	e.want(e.do("DELETE", RouteSubscription+"/"+kept, credPerson, nil), http.StatusNoContent, "remove")

	enc, std := base64.RawURLEncoding, base64.StdEncoding
	secrets := []string{"secretPathSegment", "/send/", enc.EncodeToString(b.priv.PublicKey().Bytes()), enc.EncodeToString(b.auth),
		std.EncodeToString(b.priv.PublicKey().Bytes()), std.EncodeToString(b.auth), p.Ack, `"ack"`}
	for _, g := range all {
		secrets = append(secrets, payloadOf(t, g).Ack, string(g.msg.Payload))
	}
	text := logText(e.logs)
	e.mu.Lock()
	bodies := strings.Join(e.bodies, "\n")
	e.mu.Unlock()
	for _, s := range secrets {
		if strings.Contains(text, s) {
			t.Errorf("the log holds %q", s)
		}
		if strings.Contains(bodies, s) {
			t.Errorf("an answer holds %q", s)
		}
	}
	for _, want := range []string{`"subscription":"` + id + `"`, `"host":"push.example.com"`, "web push: device added", "web push: device removed"} {
		if !strings.Contains(text, want) {
			t.Errorf("the log lacks %s", want)
		}
	}
}
