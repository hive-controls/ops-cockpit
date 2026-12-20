package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// retrying runs do until it answers anything but 503, as a client does
// after Retry-After. A 503 is the server's honest answer to a database that
// stays locked longer than the write wait; it is counted, not hidden.
func retrying(busy *atomic.Int64, do func() (int, []byte)) (int, []byte) {
	for i := 0; i < 200; i++ {
		code, body := do()
		if code != http.StatusServiceUnavailable {
			return code, body
		}
		busy.Add(1)
		time.Sleep(5 * time.Millisecond)
	}
	return http.StatusServiceUnavailable, nil
}

// TestClaimRace: many claimants race for each of many messages; exactly one
// wins each, every loser is told so with 202 and the winner's name, and the
// message ends claimed by that winner. Run under -race.
func TestClaimRace(t *testing.T) {
	e := newEnv(t)
	const messages, claimants = 12, 24
	var batch []cockpitapi.BusEnvelope
	for i := 0; i < messages; i++ {
		batch = append(batch, env1(fmt.Sprintf("race-%02d", i), "arena"))
	}
	e.sendOK(batch...)
	e.wakes.take()

	type result struct {
		msg, agent string
		code       int
		resp       cockpitapi.BusClaimResponse
	}
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		results []result
		busy    atomic.Int64
		start   = make(chan struct{})
	)
	for i := 0; i < messages; i++ {
		for c := 0; c < claimants; c++ {
			wg.Add(1)
			go func(msg string, c int) {
				defer wg.Done()
				<-start
				agent := fmt.Sprintf("agent-%02d", c)
				bearer := e.tokA
				if c%2 == 1 {
					bearer = e.tokB
				}
				code, body := retrying(&busy, func() (int, []byte) {
					w := e.claim(bearer, msg, agent)
					return w.Code, w.Body.Bytes()
				})
				var r cockpitapi.BusClaimResponse
				_ = json.Unmarshal(body, &r)
				mu.Lock()
				results = append(results, result{msg, agent, code, r})
				mu.Unlock()
			}(fmt.Sprintf("race-%02d", i), c)
		}
	}
	close(start)
	wg.Wait()
	t.Logf("%d claims, %d answered 503 and were retried", len(results), busy.Load())

	winners := map[string][]string{}
	for _, r := range results {
		switch {
		case r.code == 200 && r.resp.Claimed == 1 && r.resp.ClaimedBy == r.agent:
			winners[r.msg] = append(winners[r.msg], r.agent)
		case r.code == http.StatusAccepted && r.resp.Claimed == 0 && r.resp.Status == "in_progress" && r.resp.ClaimedBy != "":
		default:
			t.Errorf("claim of %s by %s answered %d %+v", r.msg, r.agent, r.code, r.resp)
		}
	}
	for i := 0; i < messages; i++ {
		id := fmt.Sprintf("race-%02d", i)
		if len(winners[id]) != 1 {
			t.Errorf("%s has %d winners: %v", id, len(winners[id]), winners[id])
			continue
		}
		if got := e.one(id); got.Status != "in_progress" || got.ClaimedBy != winners[id][0] {
			t.Errorf("%s ended %+v, winner %s", id, got, winners[id][0])
		}
	}
	for _, r := range results {
		if r.code == http.StatusAccepted && winners[r.msg] != nil && r.resp.ClaimedBy != winners[r.msg][0] {
			t.Errorf("a loser of %s was told the claimant is %q, not %q", r.msg, r.resp.ClaimedBy, winners[r.msg][0])
		}
	}
	if ev := e.wakes.take(); len(ev) != messages {
		t.Errorf("%d wake events for %d claims won", len(ev), messages)
	}
}

// TestFinishRaces: concurrent finishers and releasers of one claimed message
// end in one consistent state, each change applied once.
//
//   - The claimant completes "done" and "failed" at once: exactly one wins
//     (the other is 409, never both applied), and the state is the winner's.
//   - Non-claimants completing at once are all refused.
//   - The claimant releases many times at once: one release applies, so
//     attempts is 1, not the number of callers.
func TestFinishRaces(t *testing.T) {
	e := newEnv(t)
	const rounds, callers = 8, 6
	var busy atomic.Int64
	for i := 0; i < rounds; i++ {
		id := fmt.Sprintf("fin-%02d", i)
		e.sendOK(env1(id, "arena"))
		mustStatus(t, e.claim(e.tokB, id, worker), 200)
	}
	e.wakes.take()

	type answer struct {
		id, what string
		code     int
	}
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		answers []answer
		start   = make(chan struct{})
	)
	run := func(id, what string, do func() int) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			code, _ := retrying(&busy, func() (int, []byte) { return do(), nil })
			mu.Lock()
			answers = append(answers, answer{id, what, code})
			mu.Unlock()
		}()
	}
	for i := 0; i < rounds; i++ {
		id := fmt.Sprintf("fin-%02d", i)
		switch i % 2 {
		case 0: // done against failed, and strangers
			run(id, "done", func() int { return e.complete(e.tokB, id, worker, "done").Code })
			run(id, "failed", func() int { return e.complete(e.tokB, id, worker, "failed").Code })
			for c := 0; c < callers; c++ {
				run(id, "stranger", func() int { return e.complete(e.tokA, id, fmt.Sprintf("stranger-%d", c), "done").Code })
			}
		case 1: // many releases by the claimant
			for c := 0; c < callers; c++ {
				run(id, "release", func() int { return e.release(e.tokB, id, worker).Code })
			}
		}
	}
	close(start)
	wg.Wait()

	for i := 0; i < rounds; i++ {
		id := fmt.Sprintf("fin-%02d", i)
		got := e.one(id)
		var codes = map[string][]int{}
		for _, a := range answers {
			if a.id == id {
				codes[a.what] = append(codes[a.what], a.code)
			}
		}
		if i%2 == 0 {
			ok := 0
			for _, w := range []string{"done", "failed"} {
				if codes[w][0] == 200 {
					ok++
					if got.Status != w {
						t.Errorf("%s: %s won but the message is %s", id, w, got.Status)
					}
				} else if codes[w][0] != 409 {
					t.Errorf("%s: %s answered %d", id, w, codes[w][0])
				}
			}
			if ok != 1 {
				t.Errorf("%s: %d completions were applied", id, ok)
			}
			for _, c := range codes["stranger"] {
				if c != 409 {
					t.Errorf("%s: a stranger's completion answered %d", id, c)
				}
			}
			if got.ClaimedBy != worker {
				t.Errorf("%s: claimant %q", id, got.ClaimedBy)
			}
		} else if got.Status != "unread" || got.Attempts != 1 {
			t.Errorf("%s: %d concurrent releases left %+v", id, callers, got)
		}
	}
	// One event per message that changed: each round changed exactly once.
	if ev := e.wakes.take(); len(ev) != rounds {
		t.Errorf("%d wake events for %d changes: %v", len(ev), rounds, ev)
	}
}

// holdLock takes SQLite's write lock through a second handle on the server's
// database file, as another process (the token subcommand) would, and
// returns the function that releases it.
func holdLock(t *testing.T, e *env) (release func()) {
	t.Helper()
	db := storetest.Open(t, e.dir, store.MigrationSet{Owner: "session", FS: e.sess.Feature().Migrations}, store.MigrationSet{Owner: "bus", FS: migrationsFS()})
	conn, err := db.Unguarded().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			_ = conn.Close()
			_ = db.Close()
		})
	}
	t.Cleanup(release)
	return release
}

// TestWritesUnderHeldLock: while another writer holds the database lock,
// every write route answers 503 with Retry-After in the error shape within
// the bounded wait (not 500 after the store's 10 s busy timeout), changes
// nothing and publishes nothing; reads still work; and once the lock is
// released the same requests succeed.
func TestWritesUnderHeldLock(t *testing.T) {
	e := newEnv(t)
	e.sendOK(env1("held", "p"), env1("held-2", "p"))
	mustStatus(t, e.claim(e.tokB, "held-2", worker), 200)
	e.wakes.take()
	before := e.one("held")
	release := holdLock(t, e)

	// Every write route, and six more claimants of one message, all at once:
	// each gives up within the bounded wait, none hangs.
	writes := map[string]func() *httptest.ResponseRecorder{
		"send": func() *httptest.ResponseRecorder {
			return e.post(e.tokA, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{env1("new", "p")})
		},
		"claim":    func() *httptest.ResponseRecorder { return e.claim(e.tokB, "held", worker) },
		"complete": func() *httptest.ResponseRecorder { return e.complete(e.tokB, "held-2", worker, "done") },
		"release":  func() *httptest.ResponseRecorder { return e.release(e.tokB, "held-2", worker) },
		"read": func() *httptest.ResponseRecorder {
			return e.post(e.tokB, cockpitapi.RouteBusRead, cockpitapi.BusReadRequest{IDs: []string{"held"}})
		},
	}
	for i := 0; i < 6; i++ {
		agent := fmt.Sprintf("a%d", i)
		writes["claim "+agent] = func() *httptest.ResponseRecorder { return e.claim(e.tokB, "held", agent) }
	}
	var wg sync.WaitGroup
	start := time.Now()
	for name, do := range writes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := do()
			if took := time.Since(start); took > store.WriteTimeout+time.Second {
				t.Errorf("%s waited %v, bound %v", name, took, store.WriteTimeout)
			}
			want503(t, w)
		}()
	}
	wg.Wait()
	if took := time.Since(start); took < store.WriteTimeout/2 {
		t.Errorf("answered in %v: the lock was not held", took)
	}
	// Reads are not blocked by a writer (WAL).
	if got := e.one("held"); got != before {
		t.Errorf("a refused write changed the message")
	}
	if ev := e.wakes.take(); len(ev) != 0 {
		t.Errorf("refused writes published %v", ev)
	}

	release()
	mustStatus(t, e.claim(e.tokB, "held", worker), 200)
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{env1("new", "p")}), 200)
	if got := e.one("held"); got.ClaimedBy != worker {
		t.Errorf("%+v", got)
	}
}

// want503 requires w to be the busy refusal: 503, Retry-After, error shape.
func want503(t *testing.T, w *httptest.ResponseRecorder) int {
	t.Helper()
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Errorf("under a held lock: %d Retry-After %q, want 503 with Retry-After (%s)", w.Code, w.Header().Get("Retry-After"), w.Body.String())
	}
	if eb := errorBody(t, w); eb.Error != "the server's database is busy" || eb.Hint != "try again in a moment" ||
		w.Header().Get("Retry-After") != strconv.Itoa(httpapi.BusyRetryAfterSeconds) {
		t.Errorf("the busy answer is not the shared one: %+v Retry-After %q", eb, w.Header().Get("Retry-After"))
	}
	return w.Code
}
