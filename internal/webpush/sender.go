package webpush

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/webpush/wpcrypto"
)

const (
	// jwtLifetime is how far ahead a token's exp is set (RFC 8292 allows at
	// most 24 hours).
	jwtLifetime = 12 * time.Hour
	// jwtRenewBefore: a kept token is renewed when less than this is left.
	jwtRenewBefore = time.Hour
	// retryDelay is the wait before the one retry after a network error, a
	// timeout or a 5xx, and minRetryTTL what must be left of the TTL for it.
	retryDelay  = 2 * time.Second
	minRetryTTL = 10 * time.Second
	// maxRetryAfter is the longest Retry-After of a 429 that is waited for.
	maxRetryAfter = 30 * time.Second
	// maxTokens bounds the kept tokens, one per push service origin: on
	// overflow the expired ones go, then the one that expires soonest.
	maxTokens = 64
)

// Subscription is what the sender needs of one stored subscription.
type Subscription struct {
	// ID names the subscription in the log; it is never sent.
	ID       string
	Endpoint string
	// P256dh is the browser's public key, 65 octets; Auth its
	// authentication secret, 16 octets.
	P256dh []byte
	Auth   []byte
}

// Message is one push.
type Message struct {
	// Payload is at most wpcrypto.MaxPlaintext octets.
	Payload []byte
	// Expires is when the message stops being worth delivering: the TTL
	// header is the seconds left until then.
	Expires time.Time
	// Topic, when set, is hashed into the Topic header, so that a message
	// with the same topic replaces an undelivered one at the push service.
	Topic string
}

// Failure is the kind of an answer that did not deliver.
type Failure string

const (
	FailureUnreachable Failure = "unreachable"
	FailureRefused     Failure = "refused"
	FailureAuth        Failure = "auth"
	FailureTooLarge    Failure = "too-large"
	FailureRateLimited Failure = "rate-limited"
)

// Result is what the push service answered to one Send. Exactly one of
// Accepted, Gone and Failure is set.
type Result struct {
	// Status is the HTTP status of the last attempt; 0 when none came.
	Status int
	// Accepted: the push service took the message (201). It does not mean
	// the device has it.
	Accepted bool
	// Gone: the subscription has ended (404, 410); the caller deletes it.
	Gone     bool
	Failure  Failure
	Attempts int
}

// ErrExpired is returned by Send when less than a second is left before the
// message's expiry: nothing is sent.
var ErrExpired = errors.New("webpush: the message has expired")

// Sender sends messages. It is safe for concurrent use.
type Sender struct {
	key     *ecdsa.PrivateKey
	pub     string // base64url of the uncompressed public key: the k= of each request
	contact string
	log     *slog.Logger
	client  *http.Client

	// Test seams, set only by this package's tests.
	now            func() time.Time
	wait           func(ctx context.Context, d time.Duration) error
	attemptTimeout time.Duration

	mu     sync.Mutex
	tokens map[string]token // by the push service's origin
}

type token struct {
	authorization string
	exp           time.Time
}

// NewSender returns a sender that signs with key (the server's P-256 key)
// and names contact, an "https:" URL or a "mailto:" address, as the sub of
// its tokens. It connects only through the guarded transport.
func NewSender(key *ecdsa.PrivateKey, contact string, log *slog.Logger) (*Sender, error) {
	s, err := newSender(key, contact, log, guardedDialer().DialContext, nil)
	if err == nil {
		local.log.Store(s.log)
	}
	return s, err
}

// newSender is NewSender on another dialer and root pool: the test seam.
// Nothing outside this package's tests calls it with anything but the
// guarded dialer.
func newSender(key *ecdsa.PrivateKey, contact string, log *slog.Logger, dial dialFunc, roots *x509.CertPool) (*Sender, error) {
	if key == nil || key.Curve != elliptic.P256() {
		return nil, errors.New("webpush: the server key must be a P-256 key")
	}
	if err := config.CheckWebPushContact(contact); err != nil {
		return nil, fmt.Errorf("webpush: the contact: %w", err)
	}
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	return &Sender{
		key:            key,
		pub:            base64.RawURLEncoding.EncodeToString(pub),
		contact:        contact,
		log:            log,
		client:         newClient(dial, roots),
		now:            time.Now,
		wait:           sleep,
		attemptTimeout: attemptTimeout,
		tokens:         map[string]token{},
	}, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Send encrypts msg for sub and delivers it to the push service, with at
// most one retry. An error means nothing was sent: the endpoint broke the
// URL rule, a key or the payload was not usable, or the message expired.
func (s *Sender) Send(ctx context.Context, sub Subscription, msg Message) (Result, error) {
	if err := CheckEndpoint(sub.Endpoint); err != nil {
		return Result{}, err
	}
	u, err := url.Parse(sub.Endpoint)
	if err != nil {
		// Never the *url.Error itself: it quotes the whole endpoint.
		return Result{}, refuseEndpoint("not a URL")
	}
	host := strings.ToLower(u.Hostname())
	if msg.Expires.Sub(s.now()) < time.Second {
		return Result{}, ErrExpired
	}
	body, err := encrypt(sub, msg.Payload)
	if err != nil {
		return Result{}, err
	}
	auth, err := s.authorization("https://" + host)
	if err != nil {
		return Result{}, err
	}
	topic := ""
	if msg.Topic != "" {
		sum := sha256.Sum256([]byte(msg.Topic))
		topic = base64.RawURLEncoding.EncodeToString(sum[:])[:32]
	}

	var res Result
	for n := 1; n <= 2; n++ {
		ttl := int64(msg.Expires.Sub(s.now()) / time.Second)
		if ttl < 1 {
			if n == 1 {
				return Result{}, ErrExpired
			}
			break
		}
		a := s.attempt(ctx, sub.Endpoint, body, ttl, topic, auth)
		res = a.result(n)
		s.logAttempt(ctx, sub.ID, host, a, res)
		if n == 2 {
			break
		}
		d, retry := s.retryAfter(a, msg.Expires)
		if !retry || s.wait(ctx, d) != nil {
			break
		}
	}
	return res, nil
}

// encrypt makes the request body with a fresh one-time key and salt.
func encrypt(sub Subscription, payload []byte) ([]byte, error) {
	as, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return wpcrypto.Encrypt(sub.P256dh, sub.Auth, payload, as, salt)
}

// authorization returns the Authorization value for a push service origin:
// the kept token while more than jwtRenewBefore of it is left, else a new
// one.
func (s *Sender) authorization(origin string) (string, error) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.tokens[origin]; ok && t.exp.Sub(now) >= jwtRenewBefore {
		return t.authorization, nil
	}
	exp := now.Add(jwtLifetime)
	jwt, err := wpcrypto.SignJWT(s.key, origin, exp, s.contact)
	if err != nil {
		return "", err
	}
	delete(s.tokens, origin) // renewed: its old token makes no room
	s.pruneTokens(now)
	t := token{authorization: "vapid t=" + jwt + ", k=" + s.pub, exp: exp}
	s.tokens[origin] = t
	return t.authorization, nil
}

// pruneTokens makes room for one more token: it drops every expired one,
// and then, while maxTokens are still kept, the one that expires soonest.
// The caller holds s.mu.
func (s *Sender) pruneTokens(now time.Time) {
	for o, t := range s.tokens {
		if !t.exp.After(now) {
			delete(s.tokens, o)
		}
	}
	for len(s.tokens) >= maxTokens {
		soonest := ""
		for o, t := range s.tokens {
			if soonest == "" || t.exp.Before(s.tokens[soonest].exp) {
				soonest = o
			}
		}
		delete(s.tokens, soonest)
	}
}

// attemptOutcome is one POST: the answer, or the network error.
type attemptOutcome struct {
	status     int
	retryAfter string
	reason     string
	netErr     error
	took       time.Duration
}

func (s *Sender) attempt(ctx context.Context, endpoint string, body []byte, ttl int64, topic, auth string) attemptOutcome {
	ctx, cancel := context.WithTimeout(ctx, s.attemptTimeout)
	defer cancel()
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return attemptOutcome{netErr: err}
	}
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.FormatInt(ttl, 10))
	req.Header.Set("Urgency", "high")
	if topic != "" {
		req.Header.Set("Topic", topic)
	}
	req.Header.Set("Authorization", auth)
	resp, err := s.client.Do(req)
	if err != nil {
		return attemptOutcome{netErr: err, took: time.Since(start)}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	return attemptOutcome{
		status:     resp.StatusCode,
		retryAfter: resp.Header.Get("Retry-After"),
		reason:     reasonToken(b),
		took:       time.Since(start),
	}
}

// result is the meaning of one attempt's answer.
func (a attemptOutcome) result(n int) Result {
	r := Result{Status: a.status, Attempts: n}
	switch {
	case a.netErr != nil || a.status >= 500:
		r.Failure = FailureUnreachable
	case a.status == http.StatusCreated:
		r.Accepted = true
	case a.status == http.StatusNotFound || a.status == http.StatusGone:
		r.Gone = true
	case a.status == http.StatusUnauthorized || a.status == http.StatusForbidden:
		r.Failure = FailureAuth
	case a.status == http.StatusRequestEntityTooLarge:
		r.Failure = FailureTooLarge
	case a.status == http.StatusTooManyRequests:
		r.Failure = FailureRateLimited
	default:
		r.Failure = FailureRefused
	}
	return r
}

// retryAfter decides the one retry: how long to wait, and whether to.
func (s *Sender) retryAfter(a attemptOutcome, expires time.Time) (time.Duration, bool) {
	left := expires.Sub(s.now())
	switch {
	case a.netErr != nil || a.status >= 500:
		return retryDelay, left > minRetryTTL
	case a.status == http.StatusTooManyRequests:
		d, ok := parseRetryAfter(a.retryAfter, s.now())
		return d, ok && d <= maxRetryAfter && left-d >= time.Second
	}
	return 0, false
}

// parseRetryAfter reads a Retry-After value: delay seconds or an HTTP date
// (RFC 9110 section 10.2.3).
func parseRetryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n < 0 {
			return 0, false
		}
		// Any value over an hour is as good as an hour: never waited for.
		return time.Duration(min(n, 3600)) * time.Second, true
	}
	t, err := http.ParseTime(v)
	if err != nil {
		return 0, false
	}
	return max(t.Sub(now), 0), true
}

var reasonPattern = regexp.MustCompile(`^[A-Za-z]{1,40}$`)

// reasonToken is the "reason" of an error body, only when it is 1 to 40
// letters: anything else of the body is never kept.
func reasonToken(body []byte) string {
	var v struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(body, &v) != nil || !reasonPattern.MatchString(v.Reason) {
		return ""
	}
	return v.Reason
}

// netCause is a fixed word for a network error: a Go error of a request
// quotes the whole URL, so it is never logged.
func netCause(err error) string {
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	var alert tls.AlertError
	var recErr tls.RecordHeaderError
	switch {
	case errors.Is(err, errOwnNetwork):
		return "own network"
	case errors.Is(err, errOwnUnread):
		return "own networks unreadable"
	case errors.Is(err, errAddress):
		return "address refused"
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.As(err, &dnsErr):
		return "name not resolved"
	case errors.As(err, &certErr), errors.As(err, &alert), errors.As(err, &recErr):
		return "tls"
	}
	return "connection failed"
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func (s *Sender) logAttempt(ctx context.Context, id, host string, a attemptOutcome, r Result) {
	attrs := []slog.Attr{
		slog.String("subscription", id),
		slog.String("host", host),
		slog.Int("status", a.status),
		slog.Duration("took", a.took),
		slog.Int("attempt", r.Attempts),
	}
	level, msg := slog.LevelWarn, "web push: not delivered"
	switch {
	case r.Accepted:
		level, msg = slog.LevelInfo, "web push: accepted"
	case r.Gone:
		level, msg = slog.LevelInfo, "web push: subscription gone"
	case r.Failure == FailureTooLarge:
		level = slog.LevelError
	}
	if r.Failure != "" {
		attrs = append(attrs, slog.String("failure", string(r.Failure)))
	}
	if a.netErr != nil {
		attrs = append(attrs, slog.String("cause", netCause(a.netErr)))
	}
	if a.reason != "" {
		attrs = append(attrs, slog.String("reason", a.reason))
	}
	s.log.LogAttrs(ctx, level, msg, attrs...)
}
