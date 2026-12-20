package store

import (
	"context"
	"sync"
)

// gate admits one writer of its database at a time, first come first served.
//
// Go channels also queue their blocked senders in order, but that order is a
// property of the runtime, not of the language; and a writer that only polls
// SQLite's write lock is served in no order at all, backing off up to 100 ms
// between tries. The queue here is explicit, so the order is the arrival order
// by construction and a test can see it: arrivals counts the writers that
// ever asked, and waiting how many are queued now.
type gate struct {
	mu       sync.Mutex
	held     bool
	queue    []*ticket
	arrivals int
}

// ticket is one queued writer; ready is closed when the gate is its own.
type ticket struct {
	ctx     context.Context
	ready   chan struct{}
	granted bool
}

// acquire returns nil once the caller holds the gate, or the context's error
// if the context ended first (the caller then holds nothing). Every acquire
// that returns nil is paired with one release.
func (g *gate) acquire(ctx context.Context) error {
	g.mu.Lock()
	g.arrivals++
	if err := ctx.Err(); err != nil {
		g.mu.Unlock()
		return err
	}
	if !g.held && len(g.queue) == 0 {
		g.held = true
		g.mu.Unlock()
		return nil
	}
	t := &ticket{ctx: ctx, ready: make(chan struct{})}
	g.queue = append(g.queue, t)
	g.mu.Unlock()

	select {
	case <-t.ready:
		return nil
	case <-ctx.Done():
		g.mu.Lock()
		if t.granted { // the gate was handed to us as the context ended: pass it on
			g.mu.Unlock()
			g.release()
			return ctx.Err()
		}
		for i, q := range g.queue {
			if q == t {
				g.queue = append(g.queue[:i], g.queue[i+1:]...)
				break
			}
		}
		g.mu.Unlock()
		return ctx.Err()
	}
}

// release gives the gate to the longest-waiting writer, or frees it.
func (g *gate) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.queue) == 0 {
		g.held = false
		return
	}
	t := g.queue[0]
	g.queue = g.queue[1:]
	t.granted = true
	close(t.ready)
}

// waiting reports how many writers are queued and still waiting: one whose
// context has ended is leaving the queue and no longer counted.
func (g *gate) waiting() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, t := range g.queue {
		if t.ctx.Err() == nil {
			n++
		}
	}
	return n
}

// arrived reports how many writers have ever asked for the gate.
func (g *gate) arrived() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.arrivals
}
