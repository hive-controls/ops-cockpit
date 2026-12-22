package bus

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestWriteQueueIsFirstComeFirstServedWithinOneBudget states what the write
// gate and the write budget guarantee, exactly, on a clock the test moves.
//
// n writers arrive at once, in a known order, and each write holds the
// database for the same time w. The budget is store.WriteTimeout, one budget for
// the wait in the queue, the wait for the database and the write itself,
// counted from the moment the write starts. Then:
//
//   - the queue is first come first served: writer i is done at (i+1)*w;
//   - every writer that is done by the budget gets 200, none gets 503;
//   - every other writer, whether it was waiting in the queue or in the middle
//     of its write, gets 503 with Retry-After at exactly the budget, never
//     later, and changes nothing and publishes nothing.
//
// Nothing here depends on how fast the machine is: the budget and the write
// are virtual time, and the test only waits, in real time and for as long as
// it takes, until every writer is parked or answered before it moves the
// clock.
func TestWriteQueueIsFirstComeFirstServedWithinOneBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("the write queue's order and its 503 at the budget, over six queues (about 10 s): not in -short")
	}
	for _, c := range []struct {
		name string
		n    int
		w    time.Duration
	}{
		{"all of it fits (10 writes of 110 ms)", 10, 110 * time.Millisecond},
		{"the last write just fits (13 of 110 ms, done at 1.43 s)", 13, 110 * time.Millisecond},
		{"more than fits (40 writes of 110 ms; 13 fit)", 40, 110 * time.Millisecond},
		{"a write that starts in time and ends too late (8 of 400 ms; 3 fit)", 8, 400 * time.Millisecond},
		{"one write longer than the whole budget (2 s)", 5, 2 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			var (
				vc      vclock
				virtual atomic.Bool // off while the messages are seeded
			)
			e := newEnv(t)
			gw := e.db.Writes() // the database's one write gate, shared with every lane
			gw.SetHooks(store.Hooks{
				After: func(d time.Duration, f func()) func() {
					if !virtual.Load() {
						return realAfter(d, f)
					}
					return vc.afterFunc(d, f)
				},
				Work: func(ctx context.Context) error {
					if !virtual.Load() {
						return nil
					}
					return vc.sleep(ctx, c.w)
				},
			})
			t.Cleanup(vc.drain)
			var seed []cockpitapi.BusEnvelope
			for i := 0; i < c.n; i++ {
				seed = append(seed, env1(fmt.Sprintf("q-%03d", i), "arena"))
			}
			e.sendOK(seed...)
			e.wakes.take()
			virtual.Store(true)
			base := vc.Now()
			arrived0 := gw.Arrived()

			type answer struct {
				code       int
				retryAfter string
				at         time.Duration
				body       string
				answered   bool
			}
			var (
				mu        sync.Mutex
				answers   = make([]answer, c.n)
				responded int
				wg        sync.WaitGroup
			)
			for i := 0; i < c.n; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					w := e.claim(e.tokA, fmt.Sprintf("q-%03d", i), fmt.Sprintf("agent-%03d", i))
					mu.Lock()
					answers[i] = answer{w.Code, w.Header().Get("Retry-After"), vc.Now() - base, w.Body.String(), true}
					responded++
					mu.Unlock()
				}()
				// Writer i is in the queue (or holds the gate) before i+1 is sent.
				settle(t, fmt.Sprintf("writer %d to reach the gate", i), func() bool {
					mu.Lock()
					defer mu.Unlock()
					return gw.Arrived() == arrived0+i+1 || answers[i].answered
				})
				mu.Lock()
				if a := answers[i]; a.answered && gw.Arrived() != arrived0+i+1 {
					t.Fatalf("writer %d was answered before it reached the gate: %d %s", i, a.code, a.body)
				}
				mu.Unlock()
			}
			quiet := func() bool {
				mu.Lock()
				defer mu.Unlock()
				return responded+gw.Waiting()+vc.sleeping() == c.n
			}
			for {
				settle(t, "every writer to be parked or answered", quiet)
				mu.Lock()
				all := responded == c.n
				mu.Unlock()
				if all {
					break
				}
				if !vc.next() {
					t.Fatal("writers are waiting and no timer is pending")
				}
			}
			wg.Wait()

			fit := int(store.WriteTimeout / c.w)
			if time.Duration(fit)*c.w == store.WriteTimeout {
				fit-- // a write that would end exactly at the budget is cut
			}
			fit = min(fit, c.n)
			for i, a := range answers {
				if i < fit {
					if a.code != http.StatusOK || a.at != time.Duration(i+1)*c.w {
						t.Errorf("writer %d (fits): %d at %v, want 200 at %v", i, a.code, a.at, time.Duration(i+1)*c.w)
					}
					continue
				}
				if a.code != http.StatusServiceUnavailable || a.retryAfter == "" || a.at != store.WriteTimeout {
					t.Errorf("writer %d (does not fit): %d (Retry-After %q) at %v, want 503 with Retry-After at %v", i, a.code, a.retryAfter, a.at, store.WriteTimeout)
				}
			}
			if ev := e.wakes.take(); len(ev) != fit {
				t.Errorf("%d wake events, want %d (only the writes that were committed)", len(ev), fit)
			}
			for i := 0; i < c.n; i++ {
				got := e.one(fmt.Sprintf("q-%03d", i))
				if claimed := got.Status == "in_progress"; claimed != (i < fit) {
					t.Errorf("message %d is %q after the burst, fits=%v", i, got.Status, i < fit)
				}
			}
		})
	}
}

// realAfter is the write budget's real clock, for the part of a test that does
// not move one.
func realAfter(d time.Duration, f func()) (stop func()) {
	t := time.AfterFunc(d, f)
	return func() { t.Stop() }
}
