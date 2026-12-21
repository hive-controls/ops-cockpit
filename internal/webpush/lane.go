package webpush

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
)

const (
	// queueSize is how many notices wait for the worker; one more is dropped.
	queueSize = 32
	// testTTL is how long a test push is worth delivering.
	testTTL = 60 * time.Second
	// testEvery is the least time between two test pushes to one device.
	testEvery = 30 * time.Second
	// testBound test pushes in any testWindow (a sliding window) is the most
	// the whole server queues, for new devices and the test route together,
	// so a session cannot make the server post without end to a host it
	// chose. Approval pushes are not counted.
	testBound  = 10
	testWindow = time.Minute
)

// Pusher sends one message to one subscription: *Sender in production. The
// lane depends on this one method, so the tests of internal/app give it a
// fake; the real sender is proven against TLS in this package's own tests,
// and nothing outside this package can aim it at another address.
type Pusher interface {
	Send(ctx context.Context, sub Subscription, msg Message) (Result, error)
}

// Service is the web push lane. New makes it; internal/app puts Feature in
// the feature list and Notifier in feature.Deps, and calls Close after the
// server has stopped and before the database closes.
type Service struct {
	enabled bool
	contact string
	push    Pusher // nil until Register makes the sender, unless New was given one
	queue   chan notice

	// Set by Register.
	db     *store.DB
	log    *slog.Logger
	key    serverKey
	ackKey []byte
	cancel context.CancelFunc
	worker sync.WaitGroup

	// Test seams, set only by this package's tests: the clock, and a call
	// after each send's answer is recorded (or nothing was sent).
	now  func() time.Time
	done func()

	// When the test pushes of the last testWindow were queued, oldest first.
	testMu sync.Mutex
	tests  []time.Time
}

// notice is one push to make: an approval to every device, or a test to one.
type notice struct {
	kind      string // KindApproval or KindTest
	requestID string // approval
	machineID string // approval
	lifeEnd   time.Time
	sub       string // test: the one subscription id
}

// New makes the lane for cfg. push is the sender the lane uses; nil, as in
// production, means the real sender, made at Register from the server key
// and cfg.WebPushContact. With cfg.WebPush off the lane is its table and
// nothing else: no route, no key, no sender, no outbound connection.
func New(cfg config.Config, push Pusher) *Service {
	return &Service{enabled: cfg.WebPush, contact: cfg.WebPushContact, push: push,
		queue: make(chan notice, queueSize), now: time.Now}
}

// Feature describes the lane. Off, it has the table and nothing else.
func (s *Service) Feature() feature.Feature {
	f := feature.Feature{
		Name:         "webpush",
		Capabilities: func() []string { return nil },
		Migrations:   migrationsFS(),
	}
	if s.enabled {
		f.Register = s.register
	}
	return f
}

// Notifier is the lane as the approvals lane sees it; nil when it is off.
func (s *Service) Notifier() feature.Notifier {
	if !s.enabled {
		return nil
	}
	return s
}

var _ feature.Notifier = (*Service)(nil)

// ApprovalWaiting implements feature.Notifier: it queues one push to every
// device and returns at once. When the queue is full the notice is dropped
// and one warning names the request id.
func (s *Service) ApprovalWaiting(requestID, machineID string, lifeEnd time.Time) {
	if !s.enabled || !lowerHex(requestID, 32) {
		return
	}
	select {
	case s.queue <- notice{kind: KindApproval, requestID: requestID, machineID: machineID, lifeEnd: lifeEnd}:
	default:
		s.logger().Warn("web push: the queue is full; this request is not pushed", "request_id", requestID)
	}
}

func (s *Service) logger() *slog.Logger {
	if s.log == nil {
		return slog.Default()
	}
	return s.log
}

// register is the lane's Register, only when it is on.
func (s *Service) register(rt *httpapi.Router, d feature.Deps) {
	if d.DB == nil {
		panic("webpush: Register without a database")
	}
	s.db, s.log = d.DB, d.Logger
	if s.log == nil {
		s.log = slog.Default()
	}
	var err error
	if s.key, err = deriveServerKey(d.Keys); err != nil {
		panic(err)
	}
	s.ackKey = ackKeyFrom(d.Keys)
	if s.push == nil {
		// The contact passed config.CheckWebPushContact at start-up, and the
		// key is a P-256 key, so this cannot fail.
		snd, err := NewSender(s.key.priv, s.contact, s.log)
		if err != nil {
			panic(err)
		}
		s.push = snd
	}
	base := d.BaseContext
	if base == nil {
		base = context.Background()
	}
	s.purge(base)
	s.routes(rt)
	ctx, cancel := context.WithCancel(base)
	s.cancel = cancel
	s.worker.Go(func() { s.run(ctx) })
}

// Close stops the worker and waits for it. Call it after the server has
// stopped and before the database closes; it is a no-op when the lane is off.
func (s *Service) Close() {
	if s.cancel != nil {
		s.cancel()
	}
	s.worker.Wait()
}

// purge is the start-up rule of the server key: a subscription made with
// another key (the session key changed) can never be sent to again (RFC 8292
// section 4.3), so it is deleted. The start-up line says the key and the
// devices. A failure is logged; the sends skip such rows anyway.
func (s *Service) purge(ctx context.Context) {
	var purged int64
	err := s.db.Writes().Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM webpush_subscriptions WHERE key_id <> ?`, s.key.id)
		if err != nil {
			return err
		}
		purged, err = res.RowsAffected()
		return err
	})
	if err != nil {
		s.log.Warn("web push: could not remove the devices of an earlier server key", "err", err)
	} else if purged > 0 {
		s.log.Info("web push: removed the devices of an earlier server key", "devices", purged)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM webpush_subscriptions WHERE key_id = ?`, s.key.id).Scan(&n); err != nil {
		s.log.Warn("web push: could not count the devices", "err", err)
	}
	s.log.Info("web push: on", "key", s.key.id, "devices", n)
}

// enqueueTest queues a test push to one device. It refuses when testBound
// test pushes were queued in the last testWindow (wait is then how long
// until one more may be: more than zero) or when the queue is full (wait 0).
func (s *Service) enqueueTest(id string) (queued bool, wait time.Duration) {
	s.testMu.Lock()
	defer s.testMu.Unlock()
	now := s.now()
	kept := s.tests[:0]
	for _, t := range s.tests {
		if now.Sub(t) < testWindow { // a clock that went back keeps it
			kept = append(kept, t)
		}
	}
	s.tests = kept
	if len(s.tests) >= testBound {
		return false, min(max(s.tests[0].Add(testWindow).Sub(now), time.Second), testWindow)
	}
	select {
	case s.queue <- notice{kind: KindTest, sub: id}:
		s.tests = append(s.tests, now)
		return true, 0
	default:
		return false, 0
	}
}

// run is the one worker: it takes notices in order and sends each to its
// devices in parallel, so the messages to one device are never in flight
// together. It ends when ctx does.
func (s *Service) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case nt := <-s.queue:
			s.deliver(ctx, nt)
		}
	}
}

func (s *Service) deliver(ctx context.Context, nt notice) {
	where, args := "key_id = ?", []any{s.key.id}
	if nt.kind == KindTest {
		where, args = "key_id = ? AND id = ?", []any{s.key.id, nt.sub}
	}
	rows, err := loadRows(ctx, s.db, where, args...)
	if err != nil {
		s.log.Warn("web push: could not read the devices", "err", err)
		return
	}
	var wg sync.WaitGroup
	for _, r := range rows {
		wg.Go(func() { s.sendOne(ctx, nt, r) })
	}
	wg.Wait()
}

// sendOne numbers the message, sends it and records the answer.
func (s *Service) sendOne(ctx context.Context, nt notice, r row) {
	if s.done != nil {
		defer s.done()
	}
	var n int64
	err := s.db.Writes().Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE webpush_subscriptions SET sent_n = sent_n + 1 WHERE id = ? AND sent_n < ?`,
			r.id, int64(maxMessageN))
		if err != nil {
			return err
		}
		if k, err := res.RowsAffected(); err != nil || k == 0 {
			return cmpErr(err, sql.ErrNoRows)
		}
		return tx.QueryRowContext(ctx, `SELECT sent_n FROM webpush_subscriptions WHERE id = ?`, r.id).Scan(&n)
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return // removed meanwhile, or no number is left
	case err != nil:
		s.log.Warn("web push: could not number a message", "subscription", r.id, "err", err)
		return
	}
	body, err := buildPayload(s.ackKey, nt, r.id, n)
	if err != nil {
		s.log.Error("web push: could not build a payload", "subscription", r.id)
		return
	}
	msg := Message{Payload: body}
	switch nt.kind {
	case KindApproval:
		msg.Expires, msg.Topic = nt.lifeEnd, nt.requestID
	default:
		msg.Expires = s.now().Add(testTTL)
	}
	started := s.now().UTC()
	res, err := s.push.Send(ctx, Subscription{ID: r.id, Endpoint: r.endpoint, P256dh: r.p256dh, Auth: r.auth}, msg)
	switch {
	case errors.Is(err, ErrExpired):
		s.log.Info("web push: not sent, the request stops waiting too soon", "subscription", r.id, "kind", nt.kind)
		return
	case err != nil:
		// Nothing was sent: a stored row broke a rule it passed when stored.
		s.log.Error("web push: not sent", "subscription", r.id, "kind", nt.kind)
		res = Result{Failure: FailureRefused}
	}
	s.record(ctx, r.id, n, started, res)
}

// record stores the answer to message n. Gone deletes the row.
func (s *Service) record(ctx context.Context, id string, n int64, started time.Time, res Result) {
	err := s.db.Writes().Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if res.Gone {
			_, err := tx.ExecContext(ctx, `DELETE FROM webpush_subscriptions WHERE id = ?`, id)
			return err
		}
		failure := sql.NullString{String: string(res.Failure), Valid: res.Failure != ""}
		accepted := sql.NullString{}
		if res.Accepted {
			accepted = sql.NullString{String: stamp(s.now()), Valid: true}
		}
		_, err := tx.ExecContext(ctx, `UPDATE webpush_subscriptions SET
			done_n = MAX(done_n, ?), last_attempt_at = ?, last_status = ?, last_failure = ?,
			accepted_n = CASE WHEN ? THEN MAX(accepted_n, ?) ELSE accepted_n END,
			last_accepted_at = COALESCE(?, last_accepted_at)
			WHERE id = ? AND done_n < ?`,
			n, stamp(started), res.Status, failure, res.Accepted, n, accepted, id, n)
		return err
	})
	if err != nil {
		s.log.Warn("web push: could not record an answer", "subscription", id, "err", err)
	}
}

// cmpErr is err, or other when err is nil.
func cmpErr(err, other error) error {
	if err != nil {
		return err
	}
	return other
}

// stamp formats a server time: RFC 3339 in UTC, fractional seconds kept.
func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
