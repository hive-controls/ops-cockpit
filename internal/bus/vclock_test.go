package bus

import (
	"context"
	"sort"
	"sync"
	"testing"
	"time"
)

// vclock is a clock the test moves by hand. It stands in for two things: the
// write budget (service.afterFunc) and the time a write takes (service.work),
// so a test fixes both exactly and nothing depends on the machine's speed.
type vclock struct {
	mu       sync.Mutex
	now      time.Duration
	seq      int
	timers   []*vtimer
	sleepers []*vtimer
}

type vtimer struct {
	at    time.Duration
	seq   int
	f     func()
	dead  bool
	fired bool
	ctx   context.Context // a sleeper's context
}

func (v *vclock) Now() time.Duration {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.now
}

// afterFunc is service.afterFunc: f runs when the clock reaches now+d.
func (v *vclock) afterFunc(d time.Duration, f func()) (stop func()) {
	v.mu.Lock()
	defer v.mu.Unlock()
	t := &vtimer{at: v.now + d, seq: v.seq, f: f}
	v.seq++
	v.timers = append(v.timers, t)
	return func() {
		v.mu.Lock()
		t.dead = true
		v.mu.Unlock()
	}
}

// sleep is service.work: the write holds its transaction until the clock has
// moved d, or ends early with the context's error.
func (v *vclock) sleep(ctx context.Context, d time.Duration) error {
	wake := make(chan struct{})
	v.mu.Lock()
	t := &vtimer{at: v.now + d, seq: v.seq, f: func() { close(wake) }, ctx: ctx}
	v.seq++
	v.timers = append(v.timers, t)
	v.sleepers = append(v.sleepers, t)
	v.mu.Unlock()
	select {
	case <-wake:
		return nil
	case <-ctx.Done():
		v.mu.Lock()
		t.dead = true
		v.mu.Unlock()
		return ctx.Err()
	}
}

// sleeping counts the writers asleep in a write whose context is still live.
func (v *vclock) sleeping() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	n := 0
	for _, t := range v.sleepers {
		if !t.fired && !t.dead && t.ctx.Err() == nil {
			n++
		}
	}
	return n
}

// next moves the clock to the earliest timer still pending and fires it (and
// any other due at the same instant, in creation order). It reports false when
// none is pending.
func (v *vclock) next() bool {
	v.mu.Lock()
	var pending []*vtimer
	for _, t := range v.timers {
		if !t.dead && !t.fired {
			pending = append(pending, t)
		}
	}
	if len(pending) == 0 {
		v.mu.Unlock()
		return false
	}
	sort.Slice(pending, func(i, j int) bool {
		if pending[i].at != pending[j].at {
			return pending[i].at < pending[j].at
		}
		return pending[i].seq < pending[j].seq
	})
	t := pending[0]
	if t.at > v.now {
		v.now = t.at
	}
	t.fired = true
	v.mu.Unlock()
	t.f()
	return true
}

// drain fires every pending timer, so no goroutine of a failed test stays asleep.
func (v *vclock) drain() {
	for v.next() {
	}
}

// settle waits, in real time, until what runs is blocked or done: until pred
// holds. It gives up with a failure after a real-time limit that only a state
// that can never be reached, or a machine starved for a minute, exceeds: it is
// the failure of a test whose writers cannot reach the state it is waiting for
// (nothing else in the test depends on real time).
func settle(t *testing.T, what string, pred func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for !pred() {
		if time.Now().After(deadline) {
			t0 := time.Now()
			time.Sleep(time.Millisecond)
			t.Fatalf("gave up waiting for %s (a 1 ms sleep just took %v)", what, time.Since(t0))
		}
		time.Sleep(100 * time.Microsecond)
	}
}
