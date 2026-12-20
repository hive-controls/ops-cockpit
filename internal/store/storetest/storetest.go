// Package storetest holds the test helpers that more than one lane's tests
// need of the store: taking the write gate, and recognising the one busy
// answer. It is imported by tests only.
package storetest

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Open opens the database of a test: dir's file, created if need be, with the
// migration sets given (the store's own set is always applied), a quiet log,
// and a failure of the test when it cannot. It is the one way a test gets a
// *store.DB; the test closes it when it is done (the caller owns the order
// in which a server, the sessions' final flush and the database stop).
func Open(tb testing.TB, dir string, sets ...store.MigrationSet) *store.DB {
	tb.Helper()
	db, err := store.Open(context.Background(), dir, sets, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		tb.Fatal(err)
	}
	return db
}

// HoldGate takes db's write gate and keeps it until the returned release is
// called (or the test ends): every writer of the server then queues behind it,
// and reads, which never use the gate, are unaffected. It returns once the gate
// is held.
func HoldGate(tb testing.TB, db *store.DB) (release func()) {
	tb.Helper()
	held, done, stop := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_ = db.Writes().Do(context.Background(), func(ctx context.Context, _ *sql.Tx) error {
			close(held)
			<-stop
			return nil
		})
	}()
	<-held
	var once sync.Once
	release = func() {
		once.Do(func() {
			close(stop)
			<-done
		})
	}
	tb.Cleanup(release)
	return release
}

// RequireBusy fails the test unless the answer is the server's one busy
// answer: 503, Retry-After httpapi.BusyRetryAfterSeconds, and the
// cockpitapi.ErrorBody the shared helper writes.
func RequireBusy(tb testing.TB, status int, h http.Header, body []byte) {
	tb.Helper()
	var eb cockpitapi.ErrorBody
	if err := json.Unmarshal(body, &eb); err != nil {
		tb.Errorf("the answer is not an ErrorBody: %v (%q)", err, body)
	}
	if status != http.StatusServiceUnavailable || h.Get("Retry-After") != strconv.Itoa(httpapi.BusyRetryAfterSeconds) ||
		eb.Error != "the server's database is busy" || eb.Hint != "try again in a moment" {
		tb.Errorf("not the shared busy answer: %d Retry-After %q %+v", status, h.Get("Retry-After"), eb)
	}
}

// Prune runs a lane's retention rule as a pass does: Prune in write
// transactions of at most limit rows until one removes nothing. It returns the
// sum and how many transactions removed something.
func Prune(tb testing.TB, db *store.DB, r *feature.Retention, cutoff time.Time, limit int) (feature.Tally, int) {
	tb.Helper()
	var total feature.Tally
	batches := 0
	for {
		var t feature.Tally
		if err := db.Writes().Do(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
			var err error
			t, err = r.Prune(ctx, tx, cutoff, limit)
			return err
		}); err != nil {
			tb.Fatal(err)
		}
		if t.Empty() {
			return total, batches
		}
		total.Add(t)
		batches++
	}
}

// Survey runs a lane's retention survey on db.
func Survey(tb testing.TB, db *store.DB, r *feature.Retention, cutoff time.Time) feature.Tally {
	tb.Helper()
	t, err := r.Survey(context.Background(), db, cutoff)
	if err != nil {
		tb.Fatal(err)
	}
	return t
}

// PlanUses fails unless the query plan of query uses index.
func PlanUses(tb testing.TB, db *store.DB, index, query string, args ...any) {
	tb.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		tb.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			tb.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if got := strings.Join(plan, " | "); !strings.Contains(got, index) {
		tb.Fatalf("the plan does not use %s: %s", index, got)
	}
}
