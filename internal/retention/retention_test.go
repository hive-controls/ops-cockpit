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
	survey, err := retention.Survey(context.Background(), db, kinds, allOn, now)
	if err != nil {
		t.Fatal(err)
	}
	if count(t, db, `SELECT COUNT(*) FROM bus_messages`) != 451 {
		t.Fatal("the dry run removed something")
	}
	pass, err := retention.Pass(context.Background(), db, kinds, allOn, now, retention.ByCommand)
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
		res, err := retention.Pass(context.Background(), db, kinds, ages, now, retention.ByCommand)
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
	if _, err := retention.Pass(context.Background(), db, kinds, config.Retention{config.RetainMemory: 7}, now, retention.ByCommand); err != nil {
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
	res, err := retention.Pass(context.Background(), db, app.RetentionKinds(), bus, now, retention.ByServer)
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
	if _, err := retention.Pass(context.Background(), db, app.RetentionKinds(), bus, now, retention.ByServer); err != nil {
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
