package httpapi

import (
	"net/http"
	"sync"

	"github.com/hive-controls/ops-cockpit/internal/auth"
)

// HeldRetryAfterSeconds is the Retry-After of a request refused by a Limiter.
const HeldRetryAfterSeconds = 5

// The bounds of held requests, for the wake stream and the rooms' waits alike.
// HeldForIdentities of the HeldTotal places are kept for callers with an
// identity (IdentityKey): the callers without one, every holder of a static
// tier token, take at most HeldTotal - HeldForIdentities together, so one
// leaked read token cannot take every place and a signed-in person still gets
// a stream.
const (
	HeldTotal         = 512
	HeldPerIdentity   = 16
	HeldForIdentities = 4 * HeldPerIdentity
)

// NewHeldLimiter returns a Limiter with the bounds above.
func NewHeldLimiter() *Limiter {
	return NewReservingLimiter(HeldTotal, HeldPerIdentity, HeldForIdentities)
}

// Limiter bounds the requests that are held open (a stream, a wait): at most
// total at once, and at most perKey for one caller's identity (IdentityKey).
// The callers with no identity (key "") are one crowd, bounded together by
// the total less the places reserved for identities. The wake stream and the
// rooms' held waits use the same type, so they refuse the same way: 503 over
// the total (or over the crowd's part of it), 429 over a caller's share.
type Limiter struct {
	mu       sync.Mutex
	total    int
	maxTotal int
	maxPer   int
	per      map[string]int
	anon     int // places held by callers without an identity
	maxAnon  int
}

// NewLimiter returns a Limiter with the given bounds and no places reserved
// for identities.
func NewLimiter(total, perKey int) *Limiter { return NewReservingLimiter(total, perKey, 0) }

// NewReservingLimiter returns a Limiter with the given bounds of which
// reserved places only callers with an identity may take.
func NewReservingLimiter(total, perKey, reserved int) *Limiter {
	return &Limiter{maxTotal: total, maxPer: perKey, maxAnon: total - reserved, per: map[string]int{}}
}

// Bounds returns the bounds the Limiter was made with.
func (l *Limiter) Bounds() (total, perKey int) { return l.maxTotal, l.maxPer }

// Keys is the number of identities that hold a place (tests: a leak shows here).
func (l *Limiter) Keys() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.per)
}

// Acquire takes a place for key, or returns the status to refuse with (503 over
// the total or, for key "", over the crowd's part of it; 429 over the caller's
// share) and the message of the refusal. A successful Acquire is paired with
// one Release of the same key.
func (l *Limiter) Acquire(key string) (status int, msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= l.maxTotal || (key == "" && l.anon >= l.maxAnon) {
		return http.StatusServiceUnavailable, "too many held requests"
	}
	if key != "" && l.per[key] >= l.maxPer {
		return http.StatusTooManyRequests, "too many held requests for this credential"
	}
	l.total++
	if key == "" {
		l.anon++
	} else {
		l.per[key]++
	}
	return 0, ""
}

// Release gives back the place Acquire took.
func (l *Limiter) Release(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total--
	if key == "" {
		l.anon--
		return
	}
	if l.per[key]--; l.per[key] <= 0 {
		delete(l.per, key)
	}
}

// Admit is Acquire for a handler: it writes the refusal (with Retry-After) and
// returns false, or returns the release to defer.
func (l *Limiter) Admit(w http.ResponseWriter, key string) (release func(), ok bool) {
	status, msg := l.Acquire(key)
	if status == 0 {
		return func() { l.Release(key) }, true
	}
	const hint = "close another held request or retry later"
	if status == http.StatusServiceUnavailable {
		WriteUnavailable(w, HeldRetryAfterSeconds, msg, hint)
	} else {
		w.Header().Set("Retry-After", "5")
		WriteError(w, status, msg, hint)
	}
	return nil, false
}

// IdentityKey names the caller for the per-key share, or returns "" when the
// caller has no identity of its own. A machine-bound credential is one identity
// per machine id; a human session is one per session id, so one browser session
// cannot take every place. A static tier token has no identity: all its holders
// look alike, so they are bounded only together, by the total less the places
// kept for identities (HeldForIdentities). A human principal with an
// empty SessionID is treated the same way and never panics.
func IdentityKey(p auth.Principal) string {
	switch {
	case p.MachineID != "":
		return string(p.Kind) + ":" + p.MachineID
	case p.Kind == auth.KindHuman && p.SessionID != "":
		return "human:" + p.SessionID
	}
	return ""
}
