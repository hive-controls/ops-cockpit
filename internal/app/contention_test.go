package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/stream"
)

// TestWriteContention mixes the three write lanes against one running server
// (the real wiring, over HTTP): bus sends, memory pushes and node pushes from
// closed-loop writers, while a second handle on the same database file, which
// is what another process (the token subcommand) is, takes the write lock for
// a while at a fixed interval. It reports per lane the latency (p50, p99,
// max), the answers, every request that waited longer than the write budget
// allows, and the lane's share of the successful writes (a starved lane's is
// far below its share of the writers).
//
// By default it runs one short phase and only asserts the invariants (every
// answer is a success or the one 503, no wait beyond the budget plus slack, no
// lane without a success). To measure, set COCKPIT_CONTENTION=<seconds per
// phase>; it then runs three phases (no outside lock; the lock held 0.7 s
// every 2 s, shorter than the budget; the lock held 1.8 s every 5 s, longer)
// and logs the table:
//
//	COCKPIT_CONTENTION=10 GOFLAGS=-p=4 go test -count=1 -run TestWriteContention -v ./internal/app
func TestWriteContention(t *testing.T) {
	type phase struct {
		name       string
		hold, gap  time.Duration
		duration   time.Duration
		busW, memW int
		nodeW      int
	}
	phases := []phase{{name: "smoke: lock held 0.7 s every 1 s", hold: 700 * time.Millisecond, gap: 300 * time.Millisecond,
		duration: 2500 * time.Millisecond, busW: 3, memW: 3, nodeW: 2}}
	if v := os.Getenv("COCKPIT_CONTENTION"); v != "" {
		secs, err := strconv.Atoi(v)
		if err != nil || secs < 1 || secs > 30 {
			t.Fatalf("COCKPIT_CONTENTION=%q: want seconds per phase, 1 to 30", v)
		}
		d := time.Duration(secs) * time.Second
		phases = []phase{
			{name: "no outside lock", duration: d, busW: 6, memW: 6, nodeW: 4},
			{name: "outside lock held 0.7 s every 2 s", hold: 700 * time.Millisecond, gap: 1300 * time.Millisecond, duration: d, busW: 6, memW: 6, nodeW: 4},
			{name: "outside lock held 1.8 s every 5 s", hold: 1800 * time.Millisecond, gap: 3200 * time.Millisecond, duration: d, busW: 6, memW: 6, nodeW: 4},
		}
	}

	w := startLive(t)
	// The outside writer: a second handle on the same file, as another
	// process has.
	other, err := openStore(context.Background(), w.dir, features(config.Config{}, stream.New(), session.New(config.Config{})),
		slog.New(slog.NewTextHandler(io.Discard, nil)), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })

	budget := store.WriteTimeout
	slack := 1500 * time.Millisecond // scheduling, the loopback, the answer

	type sample struct {
		lane   string
		status int
		took   time.Duration
		body   string // the answer's body, kept only when it is unexpected
	}
	for pi, ph := range phases {
		t.Run(ph.name, func(t *testing.T) {
			stop := make(chan struct{})
			var (
				mu      sync.Mutex
				samples []sample
				wg      sync.WaitGroup
			)
			writer := func(lane, machine string) {
				defer wg.Done()
				tok := w.token(machine)
				for {
					select {
					case <-stop:
						return
					default:
					}
					a := w.writeRequest(lane, machine, tok)
					msg := ""
					if a.status >= 400 && a.status != http.StatusServiceUnavailable {
						msg = string(a.body)
					}
					mu.Lock()
					samples = append(samples, sample{lane, a.status, a.took, msg})
					mu.Unlock()
					if a.status == http.StatusServiceUnavailable {
						time.Sleep(50 * time.Millisecond) // a client backs off; this one briefly
					}
				}
			}
			for _, l := range []struct {
				lane string
				n    int
			}{{"bus", ph.busW}, {"memory", ph.memW}, {"nodes", ph.nodeW}} {
				for i := 0; i < l.n; i++ {
					wg.Add(1)
					go writer(l.lane, fmt.Sprintf("%s-p%d-%d", l.lane, pi, i))
				}
			}
			var holder sync.WaitGroup
			if ph.hold > 0 {
				holder.Add(1)
				go func() {
					defer holder.Done()
					for {
						select {
						case <-stop:
							return
						case <-time.After(ph.gap):
						}
						conn, err := other.Unguarded().Conn(context.Background())
						if err != nil {
							return
						}
						if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err == nil {
							time.Sleep(ph.hold)
							_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
						}
						_ = conn.Close()
					}
				}()
			}
			time.Sleep(ph.duration)
			close(stop)
			wg.Wait()
			holder.Wait()

			byLane := map[string][]sample{}
			for _, s := range samples {
				byLane[s.lane] = append(byLane[s.lane], s)
			}
			total, ok := 0, map[string]int{}
			for l, ss := range byLane {
				for _, s := range ss {
					if s.status == 200 || s.status == 201 || s.status == 204 {
						ok[l]++
						total++
					}
				}
			}
			t.Logf("%-8s %6s %7s %8s %8s %8s %6s %6s %9s", "lane", "writers", "writes", "p50 ms", "p99 ms", "max ms", "503", ">budget", "share ok")
			writers := map[string]int{"bus": ph.busW, "memory": ph.memW, "nodes": ph.nodeW}
			for _, l := range []string{"bus", "memory", "nodes"} {
				ss := byLane[l]
				var ms []float64
				var busy, over int
				for _, s := range ss {
					ms = append(ms, float64(s.took.Microseconds())/1000)
					switch s.status {
					case 200, 201, 204:
					case http.StatusServiceUnavailable:
						busy++
					default:
						t.Errorf("%s: unexpected answer %d %s", l, s.status, s.body)
					}
					if s.took > budget+slack {
						over++
					}
				}
				if len(ms) == 0 {
					t.Errorf("%s: no request completed", l)
					continue
				}
				slices.Sort(ms)
				share := 0.0
				if total > 0 {
					share = 100 * float64(ok[l]) / float64(total)
				}
				t.Logf("%-8s %6d %7d %8.1f %8.1f %8.1f %6d %6d %8.1f%%", l, writers[l], ok[l], ms[len(ms)/2], ms[len(ms)*99/100], ms[len(ms)-1], busy, over, share)
				if over > 0 {
					t.Errorf("%s: %d request(s) waited longer than the budget %v plus %v", l, over, budget, slack)
				}
				if ok[l] == 0 {
					t.Errorf("%s: no write succeeded (starved)", l)
				}
			}
		})
	}
}
