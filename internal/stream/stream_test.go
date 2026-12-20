package stream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// --- framing ---------------------------------------------------------------

func TestFramingExactBytes(t *testing.T) {
	e := newEnv(t, func(s *Stream) { s.pingInterval = 40 * time.Millisecond }, 0)
	c := e.open(t, readTok, "")

	// A fresh connection gets one id-only frame carrying the cursor.
	f := c.next(t)
	if want := "id: " + e.st.epoch + "-0\n\n"; f.raw != want {
		t.Fatalf("cursor frame = %q, want %q", f.raw, want)
	}
	// Then one ping at once, so a browser has something to dispatch.
	if f = c.next(t); f.raw != "event: ping\ndata: {}\n\n" {
		t.Fatalf("frame after the cursor = %q, want an immediate ping", f.raw)
	}

	e.st.Publish(cockpitapi.StreamEventBus, "m1")
	f = c.next(t)
	want := "id: " + e.st.epoch + "-1\nevent: bus\ndata: {\"id\":\"m1\"}\n\n"
	if f.raw != want {
		t.Fatalf("typed event with a resource id = %q, want %q", f.raw, want)
	}
	if f.event != "bus" || f.data != `{"id":"m1"}` || f.id != e.st.epoch+"-1" {
		t.Fatalf("parsed = %+v", f)
	}

	e.st.Publish(cockpitapi.StreamEventRelay, "")
	f = c.next(t)
	want = "id: " + e.st.epoch + "-2\nevent: relay\ndata: {}\n\n"
	if f.raw != want {
		t.Fatalf("typed event without a resource id = %q, want %q", f.raw, want)
	}

	// The next frame is the keep-alive: exact bytes, no id.
	f = c.next(t)
	if want := "event: ping\ndata: {}\n\n"; f.raw != want {
		t.Fatalf("ping = %q, want %q", f.raw, want)
	}
	if f.id != "" {
		t.Fatalf("ping carries an id %q", f.id)
	}
}

func TestEventDataIsStreamEventDataAndNeverContent(t *testing.T) {
	for _, id := range []string{"", "m1", "id with \"quotes\"\nand a newline", strings.Repeat("x", 300)} {
		e := newEnv(t, nil, 0)
		c := e.open(t, machTok, "")
		c.next(t) // cursor frame
		c.next(t) // the immediate ping
		e.st.Publish(cockpitapi.StreamEventFleetNodes, id)
		f := c.next(t)
		if strings.Count(f.raw, "\n") != 4 {
			t.Fatalf("frame has extra lines (an id must not break framing): %q", f.raw)
		}
		var d map[string]string
		if err := json.Unmarshal([]byte(f.data), &d); err != nil {
			t.Fatalf("data %q is not a JSON object: %v", f.data, err)
		}
		wantID := id
		if len(id) > maxIDLen {
			wantID = "" // oversized hint degrades to a type-wide wake
		}
		if len(d) > 1 || d["id"] != wantID {
			t.Fatalf("data = %q for id %q", f.data, id)
		}
	}
}

func TestResponseHeaders(t *testing.T) {
	e := newEnv(t, nil, 0)
	c := e.open(t, readTok, "")
	h := c.resp.Header
	if ct := h.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if cc := h.Get("Cache-Control"); !strings.Contains(cc, "no-store") || !strings.Contains(cc, "no-transform") {
		t.Fatalf("Cache-Control = %q", cc)
	}
	if ce := h.Get("Content-Encoding"); ce != "" {
		t.Fatalf("Content-Encoding = %q", ce)
	}
}

func TestCapabilityIsAdvertised(t *testing.T) {
	caps := New().Feature().Capabilities()
	if len(caps) != 1 || caps[0] != cockpitapi.CapabilityStreamTyped {
		t.Fatalf("capabilities = %v", caps)
	}
	if New().Feature().Name != "stream" {
		t.Fatal("feature name")
	}
}

// --- tiers -----------------------------------------------------------------

func TestTiers(t *testing.T) {
	e := newEnv(t, nil, 0)

	// No credential and a wrong credential: 401 in the contract's error shape.
	for name, tok := range map[string]string{"none": "", "wrong": strings.Repeat("z", len(readTok))} {
		resp, err := e.request(context.Background(), tok, "")
		if err != nil {
			t.Fatal(err)
		}
		var body cockpitapi.ErrorBody
		_ = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || body.Error == "" {
			t.Fatalf("%s credential: status %d body %+v", name, resp.StatusCode, body)
		}
		if strings.Contains(fmt.Sprint(body), tok) && tok != "" {
			t.Fatal("error body echoes the credential")
		}
	}

	// Read, machine and admin tokens are accepted.
	for name, tok := range map[string]string{"read": readTok, "machine": machTok, "admin": adminTok} {
		c := e.open(t, tok, "")
		if f := c.next(t); f.id == "" {
			t.Fatalf("%s: first frame %+v", name, f)
		}
		c.close()
	}

	// Another method: 405 with Allow, error shape.
	req, _ := http.NewRequest(http.MethodPost, e.url(), nil)
	req.Header.Set("Authorization", "Bearer "+readTok)
	resp, err := e.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed || !strings.Contains(resp.Header.Get("Allow"), "GET") {
		t.Fatalf("POST: %d Allow=%q", resp.StatusCode, resp.Header.Get("Allow"))
	}

}

// --- Publish ---------------------------------------------------------------

func TestPublishNeverBlocks(t *testing.T) {
	e := newEnv(t, nil, 0)

	// A subscriber nothing ever drains, plus a real client that never reads.
	stalled, _, _, _ := e.st.subscribe("stalled", "")
	defer e.st.unsubscribe(stalled)
	raw, err := net.Dial("tcp", e.srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close() // a real socket that sends its request and never reads
	fmt.Fprintf(raw, "GET %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\n\r\n", cockpitapi.RouteFleetEventsStream, readTok)
	e.waitSubscribers(t, 2)

	start := time.Now()
	for i := 0; i < 10000; i++ {
		e.st.Publish(wakeTypes[i%len(wakeTypes)], "id-"+strconv.Itoa(i)+strings.Repeat("p", 200))
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("10,000 publishes took %v with stalled subscribers", d)
	}
	if n := stalled.pendingLen(); n > len(wakeTypes)*maxIDsPerType {
		t.Fatalf("stalled subscriber holds %d entries", n)
	}
}

func TestPublishUnknownTypeIsRejected(t *testing.T) {
	st := New()
	st.log = quiet()
	sub, _, _, _ := st.subscribe("k", "")
	if err := st.publish("bogus", "x"); !errors.Is(err, errUnknownEventType) {
		t.Fatalf("publish error = %v", err)
	}
	for _, typ := range []string{"", "ping", "heartbeat", "keepalive", "ROOMS", "BUS"} {
		st.Publish(typ, "x")
	}
	if st.rejections() != 6 {
		t.Fatalf("Rejected = %d, want 6", st.rejections())
	}
	if sub.pendingLen() != 0 || st.seq != 0 {
		t.Fatalf("an unknown type reached a subscriber or moved the cursor: pending %d seq %d", sub.pendingLen(), st.seq)
	}
	st.Publish(cockpitapi.StreamEventBus, "ok")
	if st.rejections() != 6 || sub.pendingLen() != 1 {
		t.Fatal("a declared type was refused")
	}
}

func TestWakeTypesAreTheContractsNames(t *testing.T) {
	want := []string{cockpitapi.StreamEventRelay, cockpitapi.StreamEventFleetIndex,
		cockpitapi.StreamEventFleetNodes, cockpitapi.StreamEventBus, cockpitapi.StreamEventRooms, cockpitapi.StreamEventApprovals}
	if !slices.Equal(wakeTypes, want) {
		t.Fatalf("wakeTypes = %v", wakeTypes)
	}
	for _, k := range []string{cockpitapi.StreamEventPing, cockpitapi.StreamEventHeartbeat, cockpitapi.StreamEventKeepalive} {
		if slices.Contains(wakeTypes, k) {
			t.Fatalf("keep-alive name %q must never be a wake type", k)
		}
	}
}

// --- coalescing ------------------------------------------------------------

func TestCoalesceRules(t *testing.T) {
	var q []pending
	seq := uint64(0)
	add := func(typ, id string) { seq++; q = coalesce(q, typ, id, seq) }

	add("bus", "a")
	add("bus", "b")
	add("bus", "a") // repeat: moved to the back with the newer cursor
	if len(q) != 2 || q[1].id != "a" || q[1].seq != 3 || q[0].id != "b" {
		t.Fatalf("repeat handling: %+v", q)
	}
	add("relay", "")
	add("relay", "")
	add("relay", "ignored") // covered by the type-wide entry
	if n := count(q, "relay"); n != 1 || find(q, "relay", "") < 0 {
		t.Fatalf("type-wide entry: %+v", q)
	}
	add("bus", "") // type-wide replaces the ids
	if count(q, "bus") != 1 || find(q, "bus", "") < 0 {
		t.Fatalf("empty id must collapse the type: %+v", q)
	}
	for i := 0; i < 50; i++ {
		add("fleet-nodes", "m"+strconv.Itoa(i))
		if n := count(q, "fleet-nodes"); n > maxIDsPerType {
			t.Fatalf("%d ids pending for one type", n)
		}
	}
	if find(q, "fleet-nodes", "") < 0 || count(q, "fleet-nodes") != 1 {
		t.Fatalf("past the per-type bound the type must be one type-wide entry: %+v", q)
	}
	// The cursors in the list only increase, and the last publish is last.
	for i := 1; i < len(q); i++ {
		if q[i].seq <= q[i-1].seq {
			t.Fatalf("cursors not increasing: %+v", q)
		}
	}
	if q[len(q)-1].seq != seq {
		t.Fatalf("the latest publish is not at the back: %+v", q)
	}
}

func count(q []pending, typ string) (n int) {
	for _, p := range q {
		if p.typ == typ {
			n++
		}
	}
	return n
}

func find(q []pending, typ, id string) int {
	return slices.IndexFunc(q, func(p pending) bool { return p.typ == typ && p.id == id })
}

func TestCoalesceInvariantsRandom(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	var q []pending
	last := map[string]uint64{}
	for seq := uint64(1); seq <= 20000; seq++ {
		typ := wakeTypes[rng.Intn(len(wakeTypes))]
		id := ""
		if rng.Intn(10) != 0 {
			id = "i" + strconv.Itoa(rng.Intn(30))
		}
		q = coalesce(q, typ, id, seq)
		last[typ] = seq
		if len(q) > len(wakeTypes)*maxIDsPerType {
			t.Fatalf("queue grew to %d", len(q))
		}
		seen := map[[2]string]bool{}
		for _, p := range q {
			k := [2]string{p.typ, p.id}
			if seen[k] {
				t.Fatalf("duplicate pending entry %v", k)
			}
			seen[k] = true
			if p.id != "" && find(q, p.typ, "") >= 0 {
				t.Fatalf("id entry beside a type-wide entry for %s", p.typ)
			}
		}
		// The most recent publish of every type is pending (never lost).
		for typ, s := range last {
			i := slices.IndexFunc(q, func(p pending) bool { return p.typ == typ && p.seq == s })
			if i < 0 {
				t.Fatalf("the last wake of %s (cursor %d) was lost", typ, s)
			}
		}
	}
}

// gateWriter is a ResponseWriter whose Write blocks until released: a
// subscriber that has stopped reading.
type gateWriter struct {
	gate chan struct{}
	h    http.Header
	mu   sync.Mutex
	buf  strings.Builder
}

func newGateWriter() *gateWriter { return &gateWriter{gate: make(chan struct{}), h: http.Header{}} }

func (g *gateWriter) Header() http.Header { return g.h }
func (g *gateWriter) WriteHeader(int)     {}
func (g *gateWriter) Flush()              {}
func (g *gateWriter) Write(b []byte) (int, error) {
	<-g.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.buf.Write(b)
}
func (g *gateWriter) text() string { g.mu.Lock(); defer g.mu.Unlock(); return g.buf.String() }

func TestStalledSubscriberStillLearnsEveryTypeFired(t *testing.T) {
	st := New()
	st.log = quiet()
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := newGateWriter()
	r := httptest.NewRequest(http.MethodGet, cockpitapi.RouteFleetEventsStream, nil)
	done := make(chan struct{})
	go func() { defer close(done); st.handler(feat(base)).ServeHTTP(w, r) }()
	eventually(t, "subscriber", func() bool { return st.subscribers() == 1 })

	// The subscriber's writer is stuck on the first frame. Publish far more
	// than any queue could hold; remember each type's last cursor.
	lastSeq := map[string]uint64{}
	for i := 0; i < 5000; i++ {
		typ := wakeTypes[i%len(wakeTypes)]
		st.Publish(typ, "id-"+strconv.Itoa(i))
		lastSeq[typ] = uint64(i + 1)
	}
	st.mu.Lock()
	var sub *subscriber
	for s := range st.subs {
		sub = s
	}
	st.mu.Unlock()
	if n := sub.pendingLen(); n > len(wakeTypes)*maxIDsPerType {
		t.Fatalf("stalled queue holds %d entries, bound is %d", n, len(wakeTypes)*maxIDsPerType)
	}

	close(w.gate) // the subscriber resumes
	eventually(t, "the last wake of every type", func() bool {
		return strings.Contains(w.text(), "-5000\n")
	})
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stalled handler did not end when the base context was cancelled")
	}

	got := map[string]uint64{}
	for _, blk := range strings.Split(w.text(), "\n\n") {
		var id, ev string
		for _, ln := range strings.Split(blk, "\n") {
			switch {
			case strings.HasPrefix(ln, "id: "):
				id = ln[4:]
			case strings.HasPrefix(ln, "event: "):
				ev = ln[7:]
			}
		}
		if ev == "" {
			continue
		}
		n, _ := strconv.ParseUint(id[strings.LastIndex(id, "-")+1:], 10, 64)
		got[ev] = max(got[ev], n)
	}
	for _, typ := range wakeTypes {
		if got[typ] != lastSeq[typ] {
			t.Errorf("type %s: last delivered cursor %d, last published %d", typ, got[typ], lastSeq[typ])
		}
	}
}

// --- resume ----------------------------------------------------------------

func wakeSet(t *testing.T, c *sseClient, n int) map[string]frame {
	t.Helper()
	got := map[string]frame{}
	for range n {
		f := c.next(t)
		if f.event == cockpitapi.StreamEventPing {
			t.Fatalf("unexpected ping during resume: %+v", f)
		}
		got[f.event] = f
	}
	return got
}

func TestResume(t *testing.T) {
	e := newEnv(t, func(s *Stream) { s.pingInterval = 60 * time.Millisecond }, 0)
	e.st.Publish(cockpitapi.StreamEventBus, "m")
	e.st.Publish(cockpitapi.StreamEventBus, "m2")
	cur := e.st.cursor(e.st.seq)

	// Current cursor: nothing but keep-alives.
	c := e.open(t, machTok, cur)
	if f := c.next(t); f.event != cockpitapi.StreamEventPing {
		t.Fatalf("current cursor got %+v, want only a ping", f)
	}
	c.close()

	// Stale cursor, other-epoch cursor, garbage: one wake per type, type-wide.
	for name, last := range map[string]string{
		"older seq":  e.st.cursor(1),
		"other boot": "feedfacefeed-" + strconv.FormatUint(e.st.seq, 10),
		"garbage":    "not-a-cursor",
	} {
		c := e.open(t, machTok, last)
		got := wakeSet(t, c, len(wakeTypes))
		for i, typ := range wakeTypes {
			f, ok := got[typ]
			if !ok {
				t.Fatalf("%s: no wake for %s", name, typ)
			}
			wantID := ""
			if i == len(wakeTypes)-1 {
				wantID = cur // only the last frame of the burst carries the cursor
			}
			if f.data != "{}" || f.id != wantID {
				t.Fatalf("%s: %s frame = %q, want a type-wide wake with id %q", name, typ, f.raw, wantID)
			}
		}
		// ...then the connection is caught up: the next frame is a ping.
		if f := c.next(t); f.event != cockpitapi.StreamEventPing {
			t.Fatalf("%s: extra frame %+v", name, f)
		}
		c.close()
	}

	// A stale resume does not first claim the current cursor with an id-only
	// frame (a connection dying before the wakes must resume stale again).
	c = e.open(t, machTok, e.st.cursor(0))
	if f := c.next(t); f.event == "" {
		t.Fatalf("stale resume began with an id-only frame %q", f.raw)
	}
}

func TestRestartChangesTheCursor(t *testing.T) {
	a, b := New(), New()
	if a.epoch == b.epoch || a.cursor(0) == b.cursor(0) {
		t.Fatal("two processes share an epoch")
	}
	// A cursor issued by the old process is stale for the new one even when
	// its sequence number matches.
	a.Publish(cockpitapi.StreamEventBus, "x")
	b.Publish(cockpitapi.StreamEventBus, "x")
	if a.cursor(a.seq) == b.cursor(b.seq) {
		t.Fatal("cursors collide across a restart")
	}
	sub, fresh, _, _ := b.subscribe("k", a.cursor(a.seq))
	if fresh || sub.pendingLen() != len(wakeTypes) {
		t.Fatalf("an old-process cursor was not treated as stale: fresh=%v pending=%d", fresh, sub.pendingLen())
	}
}

func TestResumeRaceNothingFallsBetween(t *testing.T) {
	// A publish concurrent with the join is either in the join's cursor or
	// delivered to it: never neither.
	for i := 0; i < 200; i++ {
		st := New()
		cur := st.cursor(0)
		done := make(chan struct{})
		go func() { st.Publish(cockpitapi.StreamEventBus, "x"); close(done) }()
		sub, _, _, _ := st.subscribe("k", cur)
		<-done
		if sub.pendingLen() == 0 && sub.cursor == st.cursor(0) && st.seq == 1 {
			// joined as current (seq 0) and the publish was not delivered
			t.Fatal("publish lost between cursor read and registration")
		}
	}
}

// --- ping ------------------------------------------------------------------

// fakeTicker paces the pings by hand and records what the server asked for.
type fakeTicker struct {
	mu        sync.Mutex
	intervals []time.Duration
	asked     chan struct{}
	c         chan time.Time // unbuffered: a send returns once the server has taken the tick
}

func newFakeTicker() *fakeTicker {
	return &fakeTicker{asked: make(chan struct{}, 8), c: make(chan time.Time)}
}

func (f *fakeTicker) ticker(d time.Duration) (<-chan time.Time, func()) {
	f.mu.Lock()
	f.intervals = append(f.intervals, d)
	f.mu.Unlock()
	f.asked <- struct{}{}
	return f.c, func() {}
}

// TestPingCadence states what the server schedules, not when a client happens
// to read: a ping at once, then one for every tick of a ticker that the server
// asked for with exactly the ping interval, and none without a tick. The test
// drives the ticks itself and holds back its own reading while they are
// delivered, so a late or bunched delivery to the client changes nothing
// (measuring the gap between arrivals made the test fail when a runner stalled
// the reader).
func TestPingCadence(t *testing.T) {
	if New().pingInterval != cockpitapi.StreamPingInterval {
		t.Fatalf("production ping interval = %v, contract says %v", New().pingInterval, cockpitapi.StreamPingInterval)
	}
	const iv = 50 * time.Millisecond
	ft := newFakeTicker()
	e := newEnv(t, func(s *Stream) { s.pingInterval = iv; s.newTicker = ft.ticker }, 0)
	c := e.open(t, readTok, "")
	c.next(t) // cursor frame
	if f := c.next(t); f.event != cockpitapi.StreamEventPing {
		t.Fatalf("the first frame after the cursor is %+v, want the first ping at once", f)
	}
	select {
	case <-ft.asked:
	case <-time.After(5 * time.Second):
		t.Fatal("the server never asked for a ticker")
	}
	ft.mu.Lock()
	got := append([]time.Duration(nil), ft.intervals...)
	ft.mu.Unlock()
	if len(got) != 1 || got[0] != iv {
		t.Fatalf("the server paced pings with tickers %v, want exactly one of %v", got, iv)
	}

	// No tick, no ping.
	if f, ok, _ := c.try(3 * iv); ok {
		t.Fatalf("a frame without a tick: %+v", f)
	}
	// Three ticks are delivered while the client does not read; each is one ping.
	for i := 0; i < 3; i++ {
		select {
		case ft.c <- time.Now():
		case <-time.After(5 * time.Second):
			t.Fatalf("the server took only %d of 3 ticks", i)
		}
	}
	time.Sleep(3 * iv) // the delivery delay that used to shorten the measured gap
	for i := 0; i < 3; i++ {
		if f := c.next(t); f.event != cockpitapi.StreamEventPing {
			t.Fatalf("ping %d: %+v", i+1, f)
		}
	}
	if f, ok, _ := c.try(3 * iv); ok {
		t.Fatalf("a fourth frame for three ticks: %+v", f)
	}
}

// TestTheStreamEndsEveryLineWithLFAndSendsNoCR: contract 1.4 (stream.go, line
// ends): a server ends every line of the stream with LF and never sends a CR,
// which a consumer does not treat as a line end. The ids that go on the wire
// are JSON-encoded, so a CR or LF inside one is escaped and cannot split a
// frame; the cursor, the types and the pings are the server's own text. Covered
// here on a fresh connection (cursor frame, first ping), a live event, a stale
// resume (the replayed burst) and a ping, with hostile ids.
func TestTheStreamEndsEveryLineWithLFAndSendsNoCR(t *testing.T) {
	e := newEnv(t, func(s *Stream) { s.pingInterval = 20 * time.Millisecond }, 0)
	hostile := "a\r\nid: forged\rb\nevent: ping\n\n"
	check := func(name string, c *sseClient, n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			f := c.next(t)
			if strings.ContainsRune(f.raw, '\r') {
				t.Fatalf("%s: frame %d has a CR: %q", name, i, f.raw)
			}
			if !strings.HasSuffix(f.raw, "\n\n") {
				t.Fatalf("%s: frame %d does not end in a blank LF line: %q", name, i, f.raw)
			}
			if f.event == cockpitapi.StreamEventBus && f.id == "forged" {
				t.Fatalf("%s: a CR or LF in a wake id forged a frame field: %q", name, f.raw)
			}
		}
	}
	c := e.open(t, readTok, "")
	e.st.Publish(cockpitapi.StreamEventBus, hostile)
	e.st.Publish(cockpitapi.StreamEventFleetNodes, "m\r1")
	check("live", c, 6) // cursor frame, ping, the two events, then pings
	r := e.open(t, readTok, "stale-cursor")
	check("stale resume", r, 6) // the replayed burst, then pings
}

// --- lifetimes -------------------------------------------------------------

func TestWriteDeadlineIsClearedForTheStream(t *testing.T) {
	// The server cuts every write 100 ms after the request starts; the stream
	// must outlive that. No upper bound on timing: after 3x the timeout has
	// passed, one more ping (waited for up to 5 s) proves the stream is alive.
	const wt = 100 * time.Millisecond
	e := newEnv(t, func(s *Stream) { s.pingInterval = 20 * time.Millisecond }, wt)
	c := e.open(t, readTok, "")
	start := time.Now()
	for {
		f, ok, closed := c.try(5 * time.Second)
		if closed {
			t.Fatalf("stream was cut by the server write timeout after %v", time.Since(start))
		}
		if !ok {
			t.Fatal("no ping within 5 s")
		}
		if f.event == cockpitapi.StreamEventPing && time.Since(start) > 3*wt {
			return
		}
	}
}

func TestShutdownEndsEveryStreamAndLeavesNoGoroutines(t *testing.T) {
	before := streamGoroutines()
	e := newEnv(t, nil, 0)
	var cs []*sseClient
	for i := 0; i < 6; i++ {
		tok := []string{readTok, machTok, adminTok}[i%3]
		cs = append(cs, e.open(t, tok, ""))
	}
	e.waitSubscribers(t, 6)
	if g := streamGoroutines(); g != before+6 {
		t.Fatalf("goroutines in this package while streaming: %d (before %d), want +6", g, before)
	}

	e.cancel() // shutdown begins: Deps.BaseContext is done
	for i, c := range cs {
		if !c.ended(3 * time.Second) {
			t.Fatalf("stream %d did not end at shutdown", i)
		}
	}
	eventually(t, "zero stream goroutines", func() bool { return streamGoroutines() == before })
	if e.st.subscribers() != 0 {
		t.Fatalf("%d subscribers left", e.st.subscribers())
	}
	// And a new stream after shutdown is refused rather than left open.
	resp, err := e.request(context.Background(), readTok, "")
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatal("a stream was opened after shutdown began")
		}
		// The refusal is the server's one 503 answer: Retry-After and the error shape.
		var eb cockpitapi.ErrorBody
		if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != strconv.Itoa(streamRetryAfter) ||
			json.NewDecoder(resp.Body).Decode(&eb) != nil || eb.Error != "shutting down" {
			t.Fatalf("after shutdown: %d Retry-After %q body %+v", resp.StatusCode, resp.Header.Get("Retry-After"), eb)
		}
	}
}

func TestClientDisconnectFreesTheSlot(t *testing.T) {
	e := newEnv(t, nil, 0)
	before := streamGoroutines()
	c := e.open(t, machTok, "")
	e.waitSubscribers(t, 1)
	c.close()
	e.waitSubscribers(t, 0)
	eventually(t, "handler goroutine gone", func() bool { return streamGoroutines() == before })
	n := e.st.lim.Keys()
	if n != 0 {
		t.Fatalf("per-principal count not released: %d keys", n)
	}
}

func TestSubscriberLimits(t *testing.T) {
	// Two machine-bound principals (each has an identity of its own).
	e := newEnvWith(t, func(s *Stream) { s.lim = httpapi.NewLimiter(4, 2) }, 0, boundVerifier{})
	m1 := e.open(t, "bound-a", "")
	e.open(t, "bound-a", "")
	resp := e.refused(t, "bound-a")
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third stream for one machine: %d, want 429", resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("429 without Retry-After")
	}
	e.open(t, "bound-b", "") // another machine still fits: 3 of 4
	e.open(t, "bound-b", "")
	resp = e.refused(t, "bound-c") // 4 of 4: the global bound
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("stream over the global bound: %d, want 503", resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") != strconv.Itoa(streamRetryAfter) {
		t.Fatalf("503 Retry-After %q, want %d", resp.Header.Get("Retry-After"), streamRetryAfter)
	}
	e.waitSubscribers(t, 4)

	// Releasing a slot lets the next caller in, for the same machine too.
	m1.close()
	e.waitSubscribers(t, 3)
	c := e.open(t, "bound-a", "")
	c.close()
}

// refused makes a request that must be refused and returns the response (its
// body already checked to be the contract's error shape).
func (e *env) refused(t *testing.T, token string) *http.Response {
	t.Helper()
	resp, err := e.request(context.Background(), token, "")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b cockpitapi.ErrorBody
	if resp.StatusCode == http.StatusOK || json.NewDecoder(resp.Body).Decode(&b) != nil || b.Error == "" {
		t.Fatalf("status %d: want a refusal in the contract's error shape", resp.StatusCode)
	}
	return resp
}

func TestSharedTokenHoldersAreOnlyBoundedGlobally(t *testing.T) {
	// A fleet on one shared token: many machines, one principal as far as the
	// server can tell. The per-principal cap must not apply to it.
	e := newEnv(t, func(s *Stream) { s.lim = httpapi.NewLimiter(12, 2) }, 0)
	for i := 0; i < 12; i++ {
		tok := []string{readTok, machTok, adminTok}[i%3]
		e.open(t, tok, "")
	}
	e.waitSubscribers(t, 12)
	if resp := e.refused(t, adminTok); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("over the global bound: %d, want 503", resp.StatusCode)
	}
	if httpapi.IdentityKey(auth.Principal{Kind: auth.KindAdmin}) != "" || httpapi.IdentityKey(auth.Principal{Kind: auth.KindHuman}) != "" {
		t.Fatal("a principal without a machine id must have no identity key")
	}
	if httpapi.IdentityKey(auth.Principal{Kind: auth.KindMachine, MachineID: "m1"}) == httpapi.IdentityKey(auth.Principal{Kind: auth.KindMachine, MachineID: "m2"}) {
		t.Fatal("two machines share an identity key")
	}
}

func TestProductionBoundsAreSane(t *testing.T) {
	s := New()
	if total, per := s.lim.Bounds(); total != maxSubscribers || per != maxPerPrincipal || per >= total || per < 2 {
		t.Fatalf("bounds: %d total, %d per principal", total, per)
	}
}

// TestStaticTokenHoldersLeaveAPlaceForAPerson: every holder of a static tier
// token together (one crowd, no identity) cannot take every stream: a
// signed-in person still gets one, at the production bounds and over HTTP.
func TestStaticTokenHoldersLeaveAPlaceForAPerson(t *testing.T) {
	s := New()
	n := 0
	for {
		if status, _ := s.lim.Acquire(""); status != 0 {
			break
		}
		n++
	}
	if want := maxSubscribers - httpapi.HeldForIdentities; n != want {
		t.Fatalf("static tokens took %d streams, want %d", n, want)
	}
	if status, _ := s.lim.Acquire(httpapi.IdentityKey(auth.Principal{Kind: auth.KindHuman, SessionID: "s1"})); status != 0 {
		t.Fatalf("a person was refused a stream: %d", status)
	}

	e := newEnvWith(t, func(s *Stream) { s.lim = httpapi.NewReservingLimiter(4, 2, 1) }, 0, boundVerifier{})
	for i := 0; i < 3; i++ {
		e.open(t, "shared", "")
	}
	if resp := e.refused(t, "shared"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a static token over the crowd's part: %d, want 503", resp.StatusCode)
	}
	e.open(t, "human-s1", "")
	e.waitSubscribers(t, 4)
}

// --- concurrency -----------------------------------------------------------

func TestConcurrentPublishersAndSubscribers(t *testing.T) {
	before := streamGoroutines()
	e := newEnv(t, func(s *Stream) { s.pingInterval = 5 * time.Millisecond }, 0)
	stop := make(chan struct{})
	var pubs, subs sync.WaitGroup

	for p := 0; p < 8; p++ {
		pubs.Add(1)
		go func() {
			defer pubs.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				e.st.Publish(wakeTypes[i%len(wakeTypes)], "id"+strconv.Itoa(i%50))
				e.st.Publish("not-a-type", "x")
			}
		}()
	}
	// Direct join/leave churn on the hub.
	for s := 0; s < 8; s++ {
		subs.Add(1)
		go func(s int) {
			defer subs.Done()
			for i := 0; i < 300; i++ {
				sub, _, status, _ := e.st.subscribe("churn"+strconv.Itoa(s), "")
				if sub == nil {
					t.Errorf("refused with %d", status)
					return
				}
				sub.take()
				e.st.unsubscribe(sub)
			}
		}(s)
	}
	// Real streams joining, reading a bit and leaving.
	for s := 0; s < 6; s++ {
		subs.Add(1)
		go func(s int) {
			defer subs.Done()
			for i := 0; i < 10; i++ {
				ctx, cancel := context.WithCancel(context.Background())
				resp, err := e.request(ctx, machTok, e.st.cursor(0))
				if err == nil {
					buf := make([]byte, 512)
					resp.Body.Read(buf)
					resp.Body.Close()
				}
				cancel()
			}
		}(s)
	}
	subs.Wait()
	close(stop)
	pubs.Wait()

	eventually(t, "all subscribers released", func() bool { return e.st.subscribers() == 0 })
	keys := e.st.lim.Keys()
	if keys != 0 {
		t.Fatalf("%d per-principal counters leaked", keys)
	}
	eventually(t, "no stream goroutines", func() bool { return streamGoroutines() == before })
	if e.st.rejections() == 0 {
		t.Fatal("rejected counter never moved")
	}
}

// feat builds the Deps the handler needs.
func feat(base context.Context) feature.Deps { return feature.Deps{BaseContext: base, Logger: quiet()} }
