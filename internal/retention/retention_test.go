package retention_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/app"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/retention"
	"github.com/hive-controls/ops-cockpit/internal/store"
)

var now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

const old = "2026-01-01T00:00:00Z"

func open(t *testing.T) *store.DB {
	t.Helper()
	db, err := app.OpenStore(context.Background(), t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func exec(t *testing.T, db *store.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Unguarded().Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func count(t *testing.T, db *store.DB, q string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// seed stores, for each kind, n old rows that go and one that stays.
func seed(t *testing.T, db *store.DB, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		exec(t, db, `INSERT INTO bus_messages (id, to_project, status, claimed_by, completed_at, created_at, received_at, subject, body)
			VALUES (?, 'p', 'done', 'w', ?, ?, ?, 'subject', 'a body')`, fmt.Sprintf("b%d", i), old, old, old)
		exec(t, db, `INSERT INTO memory_entries (id, digest, summary, body, machine_id, created_at, created_ms, received_ms, updated_ms)
			VALUES (?, 'd', 'title', 'a body', 'machine-a', ?, 1, 1, ?)`, fmt.Sprintf("m%d", i), old, int64(1e12)+int64(i))
	}
	exec(t, db, `INSERT INTO bus_messages (id, to_project, created_at, received_at, subject) VALUES ('open', 'p', ?, ?, 's')`, old, old)
	exec(t, db, `INSERT INTO rooms_rooms (id, name, status, created_at, closed_at) VALUES ('r1', 'r1', 'closed', ?, ?)`, old, old)
	exec(t, db, `INSERT INTO rooms_rooms (id, name, status, created_at) VALUES ('r2', 'r2', 'open', ?)`, old)
	for i := 1; i <= n; i++ {
		exec(t, db, `INSERT INTO rooms_messages (room_id, seq, author_kind, author_handle, created_at, body) VALUES ('r1', ?, 'seat', 'a', ?, 'text')`, i, old)
	}
}

var allOn = config.Retention{config.RetainBus: 30, config.RetainMemory: 30, config.RetainRooms: 30}

// TestDryRunMatchesThePass: what Survey counts is what Pass removes, per
// kind, in rows, rows inside, bytes and the oldest and newest dates; and the
// pass is recorded.
func TestDryRunMatchesThePass(t *testing.T) {
	db := open(t)
	seed(t, db, 450)
	kinds := app.RetentionKinds()
	survey, err := retention.Survey(context.Background(), db, kinds, allOn, retention.At{Cut: now})
	if err != nil {
		t.Fatal(err)
	}
	if count(t, db, `SELECT COUNT(*) FROM bus_messages`) != 451 {
		t.Fatal("the dry run removed something")
	}
	pass, err := retention.Pass(context.Background(), db, kinds, allOn, retention.At{Cut: now}, retention.ByCommand)
	if err != nil {
		t.Fatal(err)
	}
	if len(survey) != 3 || len(pass) != 3 {
		t.Fatalf("results %d and %d, want one per kind", len(survey), len(pass))
	}
	for i := range survey {
		s, p := survey[i].Tally, pass[i].Tally
		p.Kept = s.Kept // a pass does not count what it keeps
		if s != p || s.Rows == 0 {
			t.Errorf("%s: the dry run said %+v, the pass removed %+v", survey[i].Kind, s, p)
		}
	}
	if count(t, db, `SELECT COUNT(*) FROM bus_messages`) != 1 || count(t, db, `SELECT COUNT(*) FROM memory_entries`) != 0 ||
		count(t, db, `SELECT COUNT(*) FROM rooms_rooms`) != 1 || count(t, db, `SELECT COUNT(*) FROM rooms_messages`) != 0 {
		t.Fatal("the pass left the wrong rows")
	}
	state, err := retention.ReadState(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if s := state["bus"]; s.PassBy != retention.ByCommand || !s.PassAt.Equal(now) || s.PassDays != 30 || s.Removed.Rows != 450 {
		t.Fatalf("recorded %+v", s)
	}
}

// TestOffRemovesNothing: with no age nothing is looked at or removed, and the
// server's timer does not run.
func TestOffRemovesNothing(t *testing.T) {
	db := open(t)
	seed(t, db, 3)
	kinds := app.RetentionKinds()
	for _, ages := range []config.Retention{nil, {}, {config.RetainBus: 0, config.RetainMemory: 0, config.RetainRooms: 0}} {
		res, err := retention.Pass(context.Background(), db, kinds, ages, retention.At{Cut: now}, retention.ByCommand)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range res {
			if r.Days != 0 || !r.Tally.Empty() {
				t.Fatalf("off removed %+v", r)
			}
		}
		done := make(chan struct{})
		go func() {
			retention.Run(context.Background(), db, kinds, ages, slog.New(slog.NewTextHandler(io.Discard, nil)), retention.Options{First: time.Millisecond})
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("the timer runs with every kind off")
		}
	}
	if count(t, db, `SELECT COUNT(*) FROM bus_messages`) != 4 || count(t, db, `SELECT COUNT(*) FROM memory_entries`) != 3 || count(t, db, `SELECT COUNT(*) FROM rooms_rooms`) != 2 {
		t.Fatal("something was removed")
	}
	// One kind on removes only that kind.
	if _, err := retention.Pass(context.Background(), db, kinds, config.Retention{config.RetainMemory: 7}, retention.At{Cut: now}, retention.ByCommand); err != nil {
		t.Fatal(err)
	}
	if count(t, db, `SELECT COUNT(*) FROM bus_messages`) != 4 || count(t, db, `SELECT COUNT(*) FROM memory_entries`) != 0 || count(t, db, `SELECT COUNT(*) FROM rooms_rooms`) != 2 {
		t.Fatal("one kind on touched another")
	}
}

// TestAFailedBatchKeepsWhatWasCommitted: a commit that fails in the middle of
// a pass rolls back that batch only; the earlier batches are gone, the rest
// is whole, and the next pass finishes.
func TestAFailedBatchKeepsWhatWasCommitted(t *testing.T) {
	db := open(t)
	seed(t, db, 450)
	var mu sync.Mutex
	commits := 0
	boom := errors.New("disk on fire")
	restore := db.Writes().SetHooks(store.Hooks{Commit: func(tx *sql.Tx) error {
		mu.Lock()
		commits++
		n := commits
		mu.Unlock()
		if n == 2 {
			_ = tx.Rollback()
			return boom
		}
		return tx.Commit()
	}})
	bus := config.Retention{config.RetainBus: 30}
	res, err := retention.Pass(context.Background(), db, app.RetentionKinds(), bus, retention.At{Cut: now}, retention.ByServer)
	restore()
	if !errors.Is(err, boom) {
		t.Fatalf("err %v, want the failed commit", err)
	}
	if got := res[0].Tally.Rows; got != retention.BatchRows {
		t.Fatalf("reported %d removed, want the one committed batch of %d", got, retention.BatchRows)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM bus_messages`); n != 451-retention.BatchRows {
		t.Fatalf("%d messages left, want %d", n, 451-retention.BatchRows)
	}
	if _, err := retention.Pass(context.Background(), db, app.RetentionKinds(), bus, retention.At{Cut: now}, retention.ByServer); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM bus_messages`); n != 1 {
		t.Fatalf("%d messages left after the next pass, want the open one", n)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// TestTheServersTimerPassesAndLogs: the server's timer makes passes on its
// schedule, logs one line per pass with the counts, and records them.
func TestTheServersTimerPassesAndLogs(t *testing.T) {
	db := open(t)
	seed(t, db, 5)
	kinds := app.RetentionKinds()
	if err := retention.RecordSettings(context.Background(), db, kinds, config.Retention{config.RetainBus: 30}, now); err != nil {
		t.Fatal(err)
	}
	var log syncBuf
	ctx, cancel := context.WithCancel(context.Background())
	passes := make(chan []retention.Result, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		retention.Run(ctx, db, kinds, config.Retention{config.RetainBus: 30}, slog.New(slog.NewTextHandler(&log, nil)), retention.Options{
			First: time.Millisecond, Every: 10 * time.Millisecond, Now: func() time.Time { return now },
			Passed: func(r []retention.Result, err error) {
				if err == nil {
					select {
					case passes <- r:
					default:
					}
				}
			},
		})
	}()
	first, second := <-passes, <-passes
	cancel()
	<-done
	if first[0].Tally.Rows != 5 || second[0].Tally.Rows != 0 {
		t.Fatalf("passes removed %d then %d, want 5 then 0", first[0].Tally.Rows, second[0].Tally.Rows)
	}
	lines := strings.Count(log.String(), `msg="retention pass"`)
	if lines < 2 || !strings.Contains(log.String(), "bus_removed=5") || strings.Contains(log.String(), "memory_removed") {
		t.Fatalf("log (%d pass lines):\n%s", lines, log.String())
	}
	state, err := retention.ReadState(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if s := state["bus"]; s.Days != 30 || s.SetAt.IsZero() || s.PassBy != retention.ByServer || s.PassAt.IsZero() {
		t.Fatalf("recorded %+v", s)
	}
	if s := state["memory"]; s.Days != 0 || s.SetAt.IsZero() {
		t.Fatalf("memory recorded %+v, want off and recorded", s)
	}
}

// TestTheKindsAreTheSettings: every lane's kind has a setting and every
// setting a lane, in the order the settings are reported.
func TestTheKindsAreTheSettings(t *testing.T) {
	var got []string
	for _, k := range app.RetentionKinds() {
		got = append(got, k.Kind)
	}
	if strings.Join(got, ",") != strings.Join(config.RetentionKinds, ",") {
		t.Fatalf("kinds %v, settings %v", got, config.RetentionKinds)
	}
}

func state(t *testing.T, db *store.DB, kind string) retention.State {
	t.Helper()
	s, err := retention.ReadState(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	return s[kind]
}

func finished(t *testing.T, db *store.DB, id string, at time.Time) {
	t.Helper()
	ts := at.UTC().Format(time.RFC3339)
	exec(t, db, `INSERT INTO bus_messages (id, to_project, status, claimed_by, completed_at, created_at, received_at, subject, body)
		VALUES (?, 'p', 'done', 'w', ?, ?, ?, 's', 'b')`, id, ts, old, old)
}

// TestTheClockGuardSkipsWhenTheClockIsBehind: a pass whose clock is behind
// the last recorded pass, or behind a time already stored in any kind, removes
// nothing, records why and keeps the last finished pass; a clock equal to
// that time is not behind, and the pass runs.
func TestTheClockGuardSkipsWhenTheClockIsBehind(t *testing.T) {
	bus := config.Retention{config.RetainBus: 30}
	kinds := app.RetentionKinds()
	ctx := context.Background()

	t.Run("behind the last pass", func(t *testing.T) {
		db := open(t)
		if _, err := retention.Pass(ctx, db, kinds, bus, retention.At{Cut: now}, retention.ByServer); err != nil {
			t.Fatal(err)
		}
		finished(t, db, "late", now.Add(-40*24*time.Hour))
		res, err := retention.Pass(ctx, db, kinds, bus, retention.At{Cut: now.Add(-time.Second)}, retention.ByCommand)
		if err != nil || res[0].Skipped == "" || !strings.Contains(res[0].Skipped, "behind the last recorded bus pass") || res[0].Tally.Rows != 0 {
			t.Fatalf("one second behind: %+v %v", res[0], err)
		}
		if res[1].Skipped != "" || res[1].Days != 0 {
			t.Fatalf("an off kind reports a skip: %+v", res[1])
		}
		if n := count(t, db, `SELECT COUNT(*) FROM bus_messages`); n != 1 {
			t.Fatalf("%d messages after a skipped pass, want 1", n)
		}
		if s := state(t, db, "bus"); !s.PassAt.Equal(now) || s.PassBy != retention.ByServer || !strings.HasPrefix(s.Problem, "skipped: the clock") || s.TriedBy != retention.ByCommand {
			t.Fatalf("recorded %+v", s)
		}
		// Survey (the dry run) says the same.
		sv, err := retention.Survey(ctx, db, kinds, bus, retention.At{Cut: now.Add(-time.Second)})
		if err != nil || sv[0].Skipped == "" || sv[0].Tally.Rows != 0 {
			t.Fatalf("survey: %+v %v", sv[0], err)
		}
		res, err = retention.Pass(ctx, db, kinds, bus, retention.At{Cut: now}, retention.ByServer)
		if err != nil || res[0].Skipped != "" || res[0].Tally.Rows != 1 {
			t.Fatalf("at the last pass's own time: %+v %v", res[0], err)
		}
		if s := state(t, db, "bus"); s.Problem != "" || !s.TriedAt.IsZero() {
			t.Fatalf("a finished pass kept the problem: %+v", s)
		}
	})

	t.Run("behind a stored time", func(t *testing.T) {
		db := open(t)
		finished(t, db, "gone", now.Add(-40*24*time.Hour))
		// A memory entry the server stored one millisecond after the clock:
		// the bus pass skips too, because the clock is the same clock.
		exec(t, db, `INSERT INTO memory_entries (id, digest, summary, body, machine_id, created_at, created_ms, received_ms, updated_ms)
			VALUES ('m', 'd', 's', 'b', 'machine-a', ?, 1, 1, ?)`, old, now.UnixMilli()+1)
		res, err := retention.Pass(ctx, db, kinds, bus, retention.At{Cut: now}, retention.ByServer)
		if err != nil || !strings.Contains(res[0].Skipped, "already stored in memory") {
			t.Fatalf("behind by 1 ms: %+v %v", res[0], err)
		}
		res, err = retention.Pass(ctx, db, kinds, bus, retention.At{Cut: now.Add(time.Millisecond)}, retention.ByServer)
		if err != nil || res[0].Skipped != "" || res[0].Tally.Rows != 1 {
			t.Fatalf("equal to the stored time: %+v %v", res[0], err)
		}
		// A finished message from the future, by its completion time.
		finished(t, db, "ahead", now.Add(time.Hour))
		if res, _ := retention.Pass(ctx, db, kinds, bus, retention.At{Cut: now.Add(time.Hour - time.Second)}, retention.ByServer); !strings.Contains(res[0].Skipped, "already stored in bus") {
			t.Fatalf("behind a completion: %+v", res[0])
		}
		// The guard reads Wall when it is set, and the cutoff Cut.
		if res, _ := retention.Pass(ctx, db, kinds, bus, retention.At{Cut: now.Add(time.Hour), Wall: now}, retention.ByServer); res[0].Skipped == "" {
			t.Fatalf("the guard read Cut, not Wall: %+v", res[0])
		}
	})
}

// TestTheTimerCountsOnTheMonotonicClock: the server's timer counts each
// pass's time from its start on the monotonic clock, so the system clock
// stepping forward while it runs moves no cutoff; and stepping back below the
// last pass skips the pass, with one log line that says why.
func TestTheTimerCountsOnTheMonotonicClock(t *testing.T) {
	kinds := app.RetentionKinds()
	bus := config.Retention{config.RetainBus: 7}
	run := func(t *testing.T, db *store.DB, wall func(calls int) time.Time) ([]retention.Result, string) {
		t.Helper()
		var log syncBuf
		var mu sync.Mutex
		calls := 0
		passes := make(chan []retention.Result, 1)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			retention.Run(ctx, db, kinds, bus, slog.New(slog.NewTextHandler(&log, nil)), retention.Options{
				First: time.Millisecond, Every: time.Hour,
				Now: func() time.Time {
					mu.Lock()
					defer mu.Unlock()
					calls++
					return wall(calls)
				},
				Since: func() time.Duration { return time.Minute },
				Passed: func(r []retention.Result, err error) {
					if err != nil {
						t.Errorf("pass: %v", err)
					}
					passes <- r
				},
			})
		}()
		r := <-passes
		cancel()
		<-done
		return r, log.String()
	}

	t.Run("forward", func(t *testing.T) {
		db := open(t)
		finished(t, db, "young", now.Add(-24*time.Hour))  // 1 day old by the real time
		finished(t, db, "old", now.Add(-10*24*time.Hour)) // 10 days old
		// The system clock reads now at start, then a year ahead.
		res, _ := run(t, db, func(calls int) time.Time {
			if calls == 1 {
				return now
			}
			return now.Add(365 * 24 * time.Hour)
		})
		if res[0].Skipped != "" || res[0].Tally.Rows != 1 {
			t.Fatalf("pass after a forward step: %+v", res[0])
		}
		var id string
		if err := db.QueryRow(`SELECT id FROM bus_messages`).Scan(&id); err != nil || id != "young" {
			t.Fatalf("left %q (%v), want the young message", id, err)
		}
		if s := state(t, db, "bus"); !s.PassAt.Equal(now.Add(time.Minute)) {
			t.Fatalf("recorded the pass at %v, want start + elapsed", s.PassAt)
		}
	})

	t.Run("back", func(t *testing.T) {
		db := open(t)
		if _, err := retention.Pass(context.Background(), db, kinds, bus, retention.At{Cut: now}, retention.ByServer); err != nil {
			t.Fatal(err)
		}
		finished(t, db, "old", now.Add(-10*24*time.Hour))
		// The system clock reads now at start, then two hours back.
		res, log := run(t, db, func(calls int) time.Time {
			if calls == 1 {
				return now
			}
			return now.Add(-2 * time.Hour)
		})
		if !strings.Contains(res[0].Skipped, "behind the last recorded bus pass") || res[0].Tally.Rows != 0 {
			t.Fatalf("pass after a backward step: %+v", res[0])
		}
		if n := count(t, db, `SELECT COUNT(*) FROM bus_messages`); n != 1 {
			t.Fatalf("%d messages, want the old one kept", n)
		}
		if strings.Count(log, "msg=") != 1 || !strings.Contains(log, "level=WARN") || !strings.Contains(log, "retention pass skipped, nothing removed: the clock") {
			t.Fatalf("log:\n%s", log)
		}
	})
}

// TestOneKindFailingStopsOnlyItself: a kind that fails stops alone; the
// other kinds run and record their pass, the failed one records why and keeps
// its last finished pass, the next pass finishes it, and the server's timer
// logs one line per pass and waits its full interval between them.
func TestOneKindFailingStopsOnlyItself(t *testing.T) {
	db := open(t)
	seed(t, db, 5)
	boom := errors.New("memory lane on fire")
	kinds := app.RetentionKinds()
	broken := append(kinds[:0:0], kinds...)
	if broken[1].Kind != config.RetainMemory {
		t.Fatalf("kind 1 is %s", broken[1].Kind)
	}
	broken[1].Prune = func(context.Context, *sql.Tx, time.Time, int) (feature.Tally, error) { return feature.Tally{}, boom }

	res, err := retention.Pass(context.Background(), db, broken, allOn, retention.At{Cut: now}, retention.ByServer)
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "retention memory") {
		t.Fatalf("err %v, want memory's", err)
	}
	if res[0].Tally.Rows != 5 || res[0].Err != nil || res[2].Tally.Rows != 1 || res[2].Err != nil || !errors.Is(res[1].Err, boom) {
		t.Fatalf("results %+v", res)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM memory_entries`); n != 5 {
		t.Fatalf("%d entries, want all 5 kept", n)
	}
	if s := state(t, db, "bus"); !s.PassAt.Equal(now) || s.Removed.Rows != 5 || s.Problem != "" {
		t.Fatalf("bus recorded %+v", s)
	}
	if s := state(t, db, "rooms"); !s.PassAt.Equal(now) || s.Removed.Rows != 1 {
		t.Fatalf("rooms recorded %+v", s)
	}
	if s := state(t, db, "memory"); !s.PassAt.IsZero() || !strings.HasPrefix(s.Problem, "stopped: retention memory: memory lane on fire") || !s.TriedAt.Equal(now) {
		t.Fatalf("memory recorded %+v, want no finished pass and the problem", s)
	}

	// The server's timer: one line per pass, a full interval apart.
	var log syncBuf
	var mu sync.Mutex
	var at []time.Time
	enough := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	const every = 20 * time.Millisecond
	go func() {
		defer close(done)
		retention.Run(ctx, db, broken, allOn, slog.New(slog.NewTextHandler(&log, nil)), retention.Options{
			First: time.Millisecond, Every: every, Now: func() time.Time { return now.Add(time.Second) },
			Passed: func(_ []retention.Result, err error) {
				mu.Lock()
				defer mu.Unlock()
				if !errors.Is(err, boom) {
					t.Errorf("timer pass err %v", err)
				}
				if at = append(at, time.Now()); len(at) == 3 {
					close(enough)
				}
			},
		})
	}()
	<-enough
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if lines := strings.Count(log.String(), `msg="retention pass`); lines != len(at) || strings.Count(log.String(), "msg=") != len(at) {
		t.Fatalf("%d passes, %d log lines:\n%s", len(at), lines, log.String())
	}
	for i := 1; i < len(at); i++ {
		if gap := at[i].Sub(at[i-1]); gap < every {
			t.Fatalf("passes %v apart, want at least %v", gap, every)
		}
	}

	// Mended, the next pass finishes memory and clears its problem.
	if _, err := retention.Pass(context.Background(), db, kinds, allOn, retention.At{Cut: now.Add(2 * time.Second)}, retention.ByServer); err != nil {
		t.Fatal(err)
	}
	if s := state(t, db, "memory"); s.Problem != "" || s.Removed.Rows != 5 || s.PassAt.IsZero() {
		t.Fatalf("memory recorded %+v after the mend", s)
	}
}
