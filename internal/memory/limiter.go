package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
)

// errBusy: no search slot came free within the wait.
var errBusy = errors.New("too many searches at once")

// limiter bounds the searches running at once, and how many of the slots one
// caller may hold, so one credential in a loop cannot starve the others. A
// search waits for a slot for a short time, inside its own time budget, before
// it is refused.
type limiter struct {
	global    chan struct{}
	perCaller int
	wait      time.Duration

	mu   sync.Mutex
	keys map[string]*callerSlots
}

type callerSlots struct {
	ch   chan struct{}
	refs int // holders and waiters; the entry goes when it reaches 0
}

func newLimiter(t tuning) *limiter {
	return &limiter{global: make(chan struct{}, t.maxSearches), perCaller: t.perCaller, wait: t.slotWait, keys: map[string]*callerSlots{}}
}

func (l *limiter) take(key string) *callerSlots {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.keys[key]
	if s == nil {
		s = &callerSlots{ch: make(chan struct{}, l.perCaller)}
		l.keys[key] = s
	}
	s.refs++
	return s
}

func (l *limiter) drop(key string, s *callerSlots) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if s.refs--; s.refs == 0 {
		delete(l.keys, key)
	}
}

// acquire takes one of the caller's slots and one global slot, waiting up to
// l.wait for both together. The caller's own cap is taken first, so a caller
// at its cap never holds a global slot while it waits. An empty key (no
// identity) has no per-caller cap. The returned function releases both.
func (l *limiter) acquire(ctx context.Context, key string) (func(), error) {
	timer := time.NewTimer(l.wait)
	defer timer.Stop()
	var own *callerSlots
	if key != "" {
		own = l.take(key)
		select {
		case own.ch <- struct{}{}:
		case <-timer.C:
			l.drop(key, own)
			return nil, errBusy
		case <-ctx.Done():
			l.drop(key, own)
			return nil, ctx.Err()
		}
	}
	undo := func() {
		if own != nil {
			<-own.ch
			l.drop(key, own)
		}
	}
	select {
	case l.global <- struct{}{}:
	case <-timer.C:
		undo()
		return nil, errBusy
	case <-ctx.Done():
		undo()
		return nil, ctx.Err()
	}
	return func() { <-l.global; undo() }, nil
}

// callerKey names the caller for the per-caller cap, from what the server
// verified, never from a value the caller chooses: a machine-bound credential
// is one caller per machine id; a human session is one caller per session id (a
// human principal without one shares the caller "human"); any other bearer token is one caller per token, by a digest of the
// token the verifier accepted (a request cannot present a second, invented
// identity: an unknown token is refused before the handler runs).
func callerKey(r *http.Request) string {
	p, _ := httpapi.PrincipalFrom(r.Context())
	switch {
	case p.MachineID != "":
		return string(p.Kind) + ":" + p.MachineID
	case p.Kind == auth.KindHuman && p.SessionID != "":
		return "human:" + p.SessionID
	case p.Kind == auth.KindHuman:
		return "human"
	}
	if h := r.Header.Get("Authorization"); len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		sum := sha256.Sum256([]byte(strings.TrimSpace(h[7:])))
		return "token:" + hex.EncodeToString(sum[:8])
	}
	return ""
}
