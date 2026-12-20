package memory

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestSearchLatency measures search over a synthetic corpus. It is skipped
// unless MEMORY_LATENCY_N is set (the corpus size, for example 10000 or
// 100000); run it with -v to read the numbers. The corpus is generated:
// Zipf-distributed words from a 20,000-word vocabulary, entries of about 1 KiB.
func TestSearchLatency(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("MEMORY_LATENCY_N"))
	if n == 0 {
		t.Skip("set MEMORY_LATENCY_N to measure")
	}
	e := newEnv(t)
	rng := rand.New(rand.NewSource(11))
	zipf := rand.NewZipf(rng, 1.1, 8, 19999)
	word := func() string { return "w" + strconv.FormatUint(zipf.Uint64(), 36) }
	text := func(k int) string {
		var b strings.Builder
		for i := 0; i < k; i++ {
			b.WriteString(word())
			b.WriteByte(' ')
		}
		return b.String()
	}
	t0 := time.Now()
	ctx := context.Background()
	tx, err := e.db.Unguarded().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO memory_entries (id, origin_id, content_hash, digest, repo, summary, narrative, body, kind, machine_id,
		tags_text, tags_json, created_at, created_ms, received_ms, updated_ms) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	now := e.clock.Now()
	for i := 0; i < n; i++ {
		ts := now.Add(-time.Duration(rng.Intn(900*24)) * time.Hour)
		id := fmt.Sprintf("syn-%07d", i)
		tags := []string{word(), word()}
		if _, err := stmt.ExecContext(ctx, id, id, id, id, fmt.Sprintf("repo%d", i%40), text(6), text(20), text(150), "note", machineA,
			strings.Join(tags, " "), `["`+tags[0]+`","`+tags[1]+`"]`, ts.Format(time.RFC3339), ts.UnixMilli(), ts.UnixMilli(), ts.UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	t.Logf("seeded %d entries in %v", n, time.Since(t0).Round(time.Millisecond))
	if _, err := e.db.Unguarded().Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	size := func(table string) int64 {
		var s int64
		if err := e.db.QueryRow("SELECT COALESCE(SUM(pgsize), 0) FROM dbstat WHERE name LIKE ?", table).Scan(&s); err != nil {
			return -1
		}
		return s
	}
	if fi, err := os.Stat(e.dir + "/ops-cockpit.db"); err == nil {
		t.Logf("database file: %.1f MiB (entries table %.1f MiB, fts index %.1f MiB where dbstat is available)",
			float64(fi.Size())/(1<<20), float64(size("memory_entries"))/(1<<20), float64(size("memory_fts%"))/(1<<20))
	}

	// Query mix: a rare word, a mid word, a common word, two- and three-word
	// ANDs, a repo-filtered query, and a miss.
	queries := []string{"q=w" + strconv.FormatUint(15000, 36), "q=w" + strconv.FormatUint(300, 36), "q=w" + strconv.FormatUint(40, 36),
		"q=w" + strconv.FormatUint(5, 36), "q=w" + strconv.FormatUint(2, 36) + "+w" + strconv.FormatUint(30, 36),
		"q=w" + strconv.FormatUint(1, 36) + "+w" + strconv.FormatUint(3, 36) + "+w" + strconv.FormatUint(9, 36),
		"q=w" + strconv.FormatUint(10, 36) + "&repo=repo7", "q=nothingmatchesthis"}
	measure := func(label string, rounds int, background func(stop <-chan struct{}, wg *sync.WaitGroup)) {
		stop := make(chan struct{})
		var wg sync.WaitGroup
		if background != nil {
			background(stop, &wg)
		}
		var all []time.Duration
		per := map[string][]time.Duration{}
		for r := 0; r < rounds; r++ {
			for _, q := range queries {
				start := time.Now()
				w := e.search(q + "&limit=10")
				d := time.Since(start)
				if w.Code != 200 {
					t.Fatalf("%s: %d %s", q, w.Code, w.Body.String())
				}
				all = append(all, d)
				per[q] = append(per[q], d)
			}
		}
		close(stop)
		wg.Wait()
		t.Logf("%-28s n=%-4d p50=%-9v p95=%-9v p99=%-9v max=%v", label, len(all), pct(all, 50), pct(all, 95), pct(all, 99), pct(all, 100))
		if label == "idle" {
			for _, q := range queries {
				t.Logf("    %-34s p50=%v", q, pct(per[q], 50))
			}
		}
	}
	measure("idle", 25, nil)
	measure("while pushing continuously", 25, func(stop <-chan struct{}, wg *sync.WaitGroup) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				pe := entry(fmt.Sprintf("live-%d", i), text(5))
				pe.Body = text(150)
				r := httptest.NewRequest("POST", cockpitapi.RouteMemory, strings.NewReader(mustJSON(t, []cockpitapi.MemoryPushEntry{pe})))
				r.Host = "127.0.0.1:8740"
				r.Header.Set("Authorization", "Bearer "+e.tokA)
				w := httptest.NewRecorder()
				e.h.ServeHTTP(w, r)
				if w.Code != http.StatusCreated {
					t.Errorf("push %d", w.Code)
					return
				}
			}
		}()
	})

	// Concurrent callers on two common words, the review's case: how long the
	// ones that run take, and how many are turned away.
	two := "q=w" + strconv.FormatUint(1, 36) + "+w" + strconv.FormatUint(3, 36) + "&limit=10"
	start := time.Now()
	if w := e.search(two); w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	t.Logf("two common words, alone: %v", time.Since(start).Round(time.Millisecond))
	concurrent := func(label string, callers int, pusher bool) {
		stop := make(chan struct{})
		var pwg sync.WaitGroup
		if pusher {
			pwg.Add(1)
			go func() {
				defer pwg.Done()
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					default:
					}
					pe := entry(fmt.Sprintf("conc-%s-%d", label[:3], i), text(5))
					pe.Body = text(150)
					r := httptest.NewRequest("POST", cockpitapi.RouteMemory, strings.NewReader(mustJSON(t, []cockpitapi.MemoryPushEntry{pe})))
					r.Host = "127.0.0.1:8740"
					r.Header.Set("Authorization", "Bearer "+e.tokA)
					w := httptest.NewRecorder()
					e.h.ServeHTTP(w, r)
				}
			}()
		}
		type result struct {
			code int
			d    time.Duration
		}
		results := make(chan result, callers*4)
		var wg sync.WaitGroup
		for c := 0; c < callers; c++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for k := 0; k < 3; k++ {
					st := time.Now()
					w := e.search(two)
					results <- result{w.Code, time.Since(st)}
				}
			}()
		}
		wg.Wait()
		close(stop)
		pwg.Wait()
		close(results)
		var ok []time.Duration
		codes := map[int]int{}
		for r := range results {
			codes[r.code]++
			if r.code == 200 {
				ok = append(ok, r.d)
			}
		}
		if len(ok) == 0 {
			ok = []time.Duration{0}
		}
		t.Logf("%-34s calls=%d codes=%v answered: p50=%v max=%v", label, callers*3, codes, pct(ok, 50), pct(ok, 100))
	}
	concurrent("16 callers", 16, false)
	concurrent("16 callers + a pusher", 16, true)
}

func pct(d []time.Duration, p int) time.Duration {
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	i := (len(s)*p + 99) / 100
	if i < 1 {
		i = 1
	}
	return s[i-1].Round(10 * time.Microsecond)
}
