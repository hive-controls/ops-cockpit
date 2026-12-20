// Package stream is the wake-stream lane: the server-sent-events endpoint
// GET cockpitapi.RouteFleetEventsStream and the hub behind feature.Publisher.
// ADR-0007 Decision 5 is the decision this implements.
//
// # Wire form
//
// A typed wake event is exactly
//
//	id: <cursor>\n
//	event: <type>\n
//	data: {"id":"<resource id>"}\n   (data: {} when there is no resource id)
//	\n
//
// It carries a type and at most a resource id, never content; consumers
// refetch through the normal routes. The "id:" field is the stream's resume
// cursor and never a resource id. A keep-alive is exactly
//
//	event: ping\n
//	data: {}\n
//	\n
//
// (the data line is there because a browser EventSource dispatches no event
// without one, and the SPA's liveness rule needs the dispatch). A ping has no
// "id:", so it never moves a client's cursor. Every event is flushed.
//
// A connection's frames begin in this order: the cursor frame (a new
// connection only), the replayed wakes (a stale resume only), then one ping at
// once, and after that a ping every cockpitapi.StreamPingInterval counted from
// the first. The immediate ping is what a browser first dispatches: the cursor
// frame has no data, so without it a client that counts only dispatched events
// (the web UI's Live state) would hear nothing for a whole interval.
//
// # Cursor and resume
//
// The cursor is "<epoch>-<seq>". epoch is random per process (a restart gets
// a new one) and seq counts accepted Publish calls. A new connection with no
// Last-Event-ID is sent one id-only frame ("id: <cursor>\n\n", which the
// daemon and EventSource record as the cursor without waking) so that a
// reconnect after a quiet period can still detect the gap.
//
// On a connection that sends Last-Event-ID: if it equals the current cursor,
// nothing is sent (nothing happened since). Anything else — an older seq, a
// different epoch (the server restarted), or a value this server never issued
// — is stale, and the subscriber is sent one wake per event type this server
// can publish (id-less data, so "refetch all of it"). The server keeps no
// history. The cursor is read and the subscriber registered under one lock,
// so no publish can fall between them.
//
// Only the LAST frame of that burst carries "id:" (the current cursor); the
// earlier ones have none, and a frame without "id:" leaves the client's last
// event id unchanged. So a connection that dies part-way through the burst
// leaves the client holding its old, still stale cursor, and its next resume
// replays the whole burst; the client's cursor reaches "current" only once
// every type has been delivered.
//
// # Fan-out and coalescing (bounded memory)
//
// Publish never blocks on a subscriber: it takes the hub lock and, per
// subscriber, a short lock around an in-memory list; there is no channel send
// that can wait and no I/O. Each subscriber holds a pending list that obeys,
// at all times:
//
//  1. At most one pending entry per (type, id). A repeat moves the entry to
//     the back with the newer cursor (so delivered cursors only increase).
//  2. An entry with an empty id is a type-wide wake and covers every id of
//     its type: publishing an id for a type that has one is absorbed.
//  3. At most maxIDsPerType (8) id-carrying entries per type. The next
//     distinct id of that type replaces all of the type's entries with one
//     type-wide entry, so the id hint is lost and the consumer refetches
//     everything of that type. Publishing an empty id does the same at once.
//
// So a subscriber holds at most len(types)*maxIDsPerType entries, however
// far behind it falls, and it is never dropped for being slow: the last wake
// of every type is always still pending. A subscriber that stops reading and
// resumes learns that each type fired. Events whose type is not one of the
// contract's wake types are rejected by Publish (see errUnknownEventType).
//
// # Credential lifetime
//
// A stream is opened with a credential and does not outlive it: whenever a
// ping is due (so at most once per ping interval per connection, and only
// then) the handler asks feature.Deps.Verifier about the request's
// credential again, marked auth.WithRecheck (a machine token's last-used time
// is then not recorded; a session's last-seen time is, which is how an open
// stream keeps its session in use: config, "Session lifetimes"). The verifiers
// read the database on every call (a machine token revoked by the operator
// command, which runs in another process, or a session signed out, revoked or
// expired), so the stream ends within one ping interval of the credential
// becoming invalid, plus the time the read takes (it can wait up to the
// database's busy timeout, 10 s), before that ping is sent; the client reconnects and is answered 401 on the route it
// already handles. A verifier that cannot decide (its store failed) leaves the
// stream open: only an answer that the credential is gone ends it. The check
// is a read and never goes through the write gate. A static tier token is
// fixed for the life of the process, so it always passes.
//
// # Lifetimes and bounds
//
// The handler runs on the request goroutine; the package starts no other
// goroutine. It ends when feature.Deps.BaseContext is done or the client goes
// away. The server's fixed write timeout would cut a stream, so the handler
// clears it on entry, and arms a deadline only around each write and flush:
// a write that does not finish within writeStall (a peer that stopped
// reading) drops the connection and the client resumes. The deadline is
// cleared again after every successful flush, and never left armed between
// events: on HTTP/2 a write deadline is a timer that resets the stream when
// it fires even if the stream is idle, and the gap between pings is longer
// than writeStall. At most
// maxSubscribers streams are open overall and maxPerPrincipal per principal
// that has an identity of its own: a machine id or a human session id (see
// identityKey), 16 streams each. Callers that share a static
// tier token have no such identity, so every holder of the same shared token
// is one anonymous crowd: a per-principal cap there would refuse the Nth
// machine of any fleet on a shared token. The crowd is bounded as a whole,
// by maxSubscribers less httpapi.HeldForIdentities (64 places kept for
// machine-bound tokens and signed-in people), so one holder of the read
// token cannot keep the owner's browser out.
// Over the global bound (or the crowd's part of it) the answer is 503, over
// the per-principal bound 429, both with Retry-After and in the contract's
// error shape. They are constants because AGENTS.md lets only the sessions
// lane add settings.
package stream

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Bounds. Constants, not settings (package comment).
const (
	maxSubscribers  = httpapi.HeldTotal
	maxPerPrincipal = httpapi.HeldPerIdentity
	maxIDsPerType   = 8
	maxIDLen        = 256
	writeStall      = 10 * time.Second
)

// wakeTypes are the event types the contract declares, in a fixed order. A
// type is added here in the change that adds its cockpitapi constant and
// consumer. The stale-resume wake sends exactly this list.
var wakeTypes = []string{
	cockpitapi.StreamEventRelay,
	cockpitapi.StreamEventFleetIndex,
	cockpitapi.StreamEventFleetNodes,
	cockpitapi.StreamEventBus,
	cockpitapi.StreamEventRooms,
	cockpitapi.StreamEventApprovals,
}

// errUnknownEventType is what an attempt to publish an undeclared event type
// reports. Publish itself cannot return it (feature.Publisher has no result):
// it counts the event (rejections), logs the first one, and sends nothing to
// any client, so a typo in another lane shows up in its own logs.
var errUnknownEventType = errors.New("stream: unknown event type")

// Stream fans wake events out to stream subscribers.
type Stream struct {
	log          *slog.Logger
	pingInterval time.Duration
	// newTicker returns the channel that paces the pings and its stop;
	// realTicker, unless a test paces the pings itself.
	newTicker func(d time.Duration) (ticks <-chan time.Time, stop func())
	stall     time.Duration    // per-write deadline; writeStall in production
	lim       *httpapi.Limiter // the bound on open streams, total and per identity

	epoch    string
	rejected atomic.Uint64

	mu   sync.Mutex
	seq  uint64
	subs map[*subscriber]struct{}
}

// NewWithPingInterval is New with the given ping interval, for tests of other
// packages that need a stream to ping within milliseconds. A server uses New.
func NewWithPingInterval(d time.Duration) *Stream {
	s := New()
	s.pingInterval = d
	return s
}

// New returns the stream.
func New() *Stream {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("stream: no randomness for the cursor epoch: " + err.Error())
	}
	return &Stream{
		log:          slog.Default(),
		pingInterval: cockpitapi.StreamPingInterval,
		newTicker:    realTicker,
		stall:        writeStall,
		lim:          httpapi.NewHeldLimiter(),
		epoch:        hex.EncodeToString(b[:]),
		subs:         map[*subscriber]struct{}{},
	}
}

// Publish implements feature.Publisher. It never blocks the caller on a
// subscriber. An undeclared eventType is rejected (errUnknownEventType).
func (s *Stream) Publish(eventType, id string) {
	if err := s.publish(eventType, id); err != nil {
		if s.rejected.Add(1) == 1 {
			s.log.Error("stream: publish of an undeclared event type refused", "event_type", eventType)
		}
	}
}

// rejections counts Publish calls refused for an undeclared event type.
func (s *Stream) rejections() uint64 { return s.rejected.Load() }

func (s *Stream) publish(eventType, id string) error {
	if !slices.Contains(wakeTypes, eventType) {
		return fmt.Errorf("%w: %q", errUnknownEventType, eventType)
	}
	if len(id) > maxIDLen {
		id = "" // an oversized hint is not worth carrying: wake the whole type
	}
	s.mu.Lock()
	s.seq++
	seq := s.seq
	for sub := range s.subs {
		sub.offer(eventType, id, seq)
	}
	s.mu.Unlock()
	return nil
}

func (s *Stream) cursor(seq uint64) string { return s.epoch + "-" + strconv.FormatUint(seq, 10) }

// subscribe registers a subscriber, or reports the status to refuse with.
// key is the caller's identityKey ("" when it has none: then only the global
// bound applies). resume is the Last-Event-ID header ("" if absent). fresh
// reports that the connection has no cursor yet and is to be sent the id-only
// frame.
func (s *Stream) subscribe(key, resume string) (sub *subscriber, fresh bool, status int, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if status, _ := s.lim.Acquire(key); status == http.StatusServiceUnavailable {
		return nil, false, status, "too many streams"
	} else if status != 0 {
		return nil, false, status, "too many streams for this credential"
	}
	sub = newSubscriber(key)
	switch {
	case resume == "":
		fresh = true
		sub.cursor = s.cursor(s.seq)
	case resume == s.cursor(s.seq):
		sub.cursor = resume
	default:
		// One type-wide wake per type; only the last frame carries the
		// cursor (package comment, "Cursor and resume").
		for i, t := range wakeTypes {
			sub.offer(t, "", s.seq)
			sub.queue[i].bare = i < len(wakeTypes)-1
		}
	}
	s.subs[sub] = struct{}{}
	return sub, fresh, 0, ""
}

func (s *Stream) unsubscribe(sub *subscriber) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.subs[sub]; !ok {
		return
	}
	delete(s.subs, sub)
	s.lim.Release(sub.key)
}

// subscribers reports how many streams are open (tests).
func (s *Stream) subscribers() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.subs)
}

type pending struct {
	typ, id string
	seq     uint64
	// bare: send without "id:" (an early frame of a stale-resume burst).
	// Only subscribe sets it; coalesce re-appends moved entries with it clear.
	bare bool
}

// subscriber is one open stream's pending wakes.
type subscriber struct {
	key    string
	cursor string        // the connection's starting cursor; "" until set
	wake   chan struct{} // capacity 1: "pending changed"; never waited on by a writer

	mu    sync.Mutex
	queue []pending
}

func newSubscriber(key string) *subscriber {
	return &subscriber{key: key, wake: make(chan struct{}, 1)}
}

// offer adds a wake under the coalescing rules of the package comment.
func (b *subscriber) offer(typ, id string, seq uint64) {
	b.mu.Lock()
	b.queue = coalesce(b.queue, typ, id, seq)
	b.mu.Unlock()
	select {
	case b.wake <- struct{}{}:
	default: // a wake is already signalled
	}
}

// coalesce is the whole policy; it is pure so a test can drive it directly.
func coalesce(q []pending, typ, id string, seq uint64) []pending {
	covered := false // the type already has a type-wide entry
	same, ids := -1, 0
	for i, p := range q {
		if p.typ != typ {
			continue
		}
		if p.id == "" {
			covered = true
		} else {
			ids++
		}
		if p.id == id {
			same = i
		}
	}
	switch {
	case covered || (id != "" && same >= 0):
		// Absorbed by the type-wide entry, or a repeat: move to the back.
		i := same
		if covered {
			i = slices.IndexFunc(q, func(p pending) bool { return p.typ == typ && p.id == "" })
		}
		q = slices.Delete(q, i, i+1)
		if covered {
			id = ""
		}
	case id == "" || ids >= maxIDsPerType:
		q = slices.DeleteFunc(q, func(p pending) bool { return p.typ == typ })
		id = ""
	}
	return append(q, pending{typ: typ, id: id, seq: seq})
}

// take returns and clears the pending wakes.
func (b *subscriber) take() []pending {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.queue
	b.queue = nil
	return out
}

// pendingLen is the queue length (tests assert it stays bounded).
func (b *subscriber) pendingLen() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.queue)
}

var _ feature.Publisher = (*Stream)(nil)

// Feature describes the stream feature. It advertises the typed-stream
// capability in the same change that serves the route.
func (s *Stream) Feature() feature.Feature {
	return feature.Feature{
		Name:         "stream",
		Capabilities: func() []string { return []string{cockpitapi.CapabilityStreamTyped} },
		Register: func(rt *httpapi.Router, d feature.Deps) {
			if d.Logger != nil {
				s.log = d.Logger
			}
			// Read tier: the read, machine and admin tiers and a human
			// session (by cookie, as EventSource cannot set headers) pass.
			rt.Handle("GET "+cockpitapi.RouteFleetEventsStream, auth.RequireRead, s.handler(d))
		},
	}
}

func principalKey(r *http.Request) string {
	p, _ := httpapi.PrincipalFrom(r.Context())
	return httpapi.IdentityKey(p)
}

// eventFrame renders one wake. An empty cursor omits "id:", which leaves the
// client's last event id unchanged.
func eventFrame(cursor, typ, id string) string {
	data, _ := json.Marshal(cockpitapi.StreamEventData{ID: id}) // {} when id is empty
	f := "event: " + typ + "\ndata: " + string(data) + "\n\n"
	if cursor != "" {
		f = "id: " + cursor + "\n" + f
	}
	return f
}

const (
	pingFrame   = "event: " + cockpitapi.StreamEventPing + "\ndata: {}\n\n"
	cursorFrame = "id: %s\n\n"
)

// streamRetryAfter is the Retry-After, in seconds, of a refused stream (503
// over the global bound or while shutting down, 429 over a principal's).
const streamRetryAfter = httpapi.HeldRetryAfterSeconds

func (s *Stream) handler(d feature.Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := d.BaseContext
		if base == nil {
			base = r.Context()
		}
		if base.Err() != nil {
			httpapi.WriteUnavailable(w, streamRetryAfter, "shutting down", "")
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-store, no-transform")
		// A de-facto hint that several common reverse proxies honour to stop
		// buffering a streamed response and all others ignore; it requires and
		// names no particular proxy.
		h.Set("X-Accel-Buffering", "no")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		sub, fresh, status, msg := s.subscribe(principalKey(r), r.Header.Get("Last-Event-ID"))
		if sub == nil {
			h.Del("Content-Type")
			if status == http.StatusServiceUnavailable {
				httpapi.WriteUnavailable(w, streamRetryAfter, msg, "close another stream or retry later")
				return
			}
			h.Set("Retry-After", strconv.Itoa(streamRetryAfter))
			httpapi.WriteError(w, status, msg, "close another stream or retry later")
			return
		}
		defer s.unsubscribe(sub)

		// Drop the server's fixed write timeout for this stream (on HTTP/2 it
		// is a timer armed at the start of the request), then arm a deadline
		// only around each write and flush and clear it again afterwards.
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Time{})
		send := func(frame string) bool {
			_ = rc.SetWriteDeadline(time.Now().Add(s.stall))
			if frame != "" {
				if _, err := w.Write([]byte(frame)); err != nil {
					return false
				}
			}
			if rc.Flush() != nil {
				return false
			}
			_ = rc.SetWriteDeadline(time.Time{})
			return true
		}
		w.WriteHeader(http.StatusOK)
		first := ""
		if fresh {
			first = fmt.Sprintf(cursorFrame, sub.cursor)
		}
		if !send(first) {
			return
		}
		// Whatever is queued (the replay of a stale resume), then the first
		// ping, so the order is: cursor, replay, ping.
		drain := func() bool {
			for _, p := range sub.take() {
				cur := s.cursor(p.seq)
				if p.bare {
					cur = ""
				}
				if !send(eventFrame(cur, p.typ, p.id)) {
					return false
				}
			}
			return true
		}
		if !drain() || !send(pingFrame) {
			return
		}

		// stillValid asks the verifier again; see "Credential lifetime".
		stillValid := func() bool {
			if d.Verifier == nil {
				return true
			}
			_, err := d.Verifier.Verify(r.WithContext(auth.WithRecheck(r.Context())))
			switch {
			case err == nil:
				return true
			case errors.Is(err, auth.ErrNoCredential), errors.Is(err, auth.ErrInvalidCredential),
				errors.Is(err, auth.ErrUnrecognizedCredential), errors.Is(err, auth.ErrForbidden):
				s.log.Debug("stream: the credential is no longer valid; ending the stream")
				return false
			case r.Context().Err() != nil || base.Err() != nil:
				return false
			default:
				s.log.Warn("stream: could not re-verify the credential; keeping the stream", "err", err)
				return true
			}
		}

		ticks, stopTicks := s.newTicker(s.pingInterval) // measured from the first ping
		defer stopTicks()
		for {
			select {
			case <-base.Done():
				return
			case <-r.Context().Done():
				return
			case <-sub.wake:
				if !drain() {
					return
				}
			case <-ticks:
				if !stillValid() || !send(pingFrame) {
					return
				}
			}
		}
	})
}

func realTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}
