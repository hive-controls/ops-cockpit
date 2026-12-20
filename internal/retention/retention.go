// Package retention runs the retention rules the lanes write (each lane's
// feature.Retention, in its own package: bus/retention.go, memory/retention.go,
// rooms/retention.go hold the exact rule per table). It owns the
// retention_state table and nothing else.
//
// # Off by default
//
// A kind is removed only when the operator gives it an age (internal/config,
// --retain-<kind>-days). With no age nothing is removed, and the server runs
// no pass at all: an upgrade never deletes anything.
//
// # A pass
//
// A pass takes one cutoff per kind, now minus the age, and calls the kind's
// Prune until it removes nothing. Each call is one write transaction through
// the database's write gate (store.Writes.Do, with the same budget as every
// request's write) and removes at most BatchRows rows, so a pass never holds
// SQLite's write lock for long and request writes queue between batches. A
// busy database is retried a few times, then the pass stops with the error.
// A crash, or the server stopping, in the middle rolls back the batch that was
// open; every committed batch is whole, so the database stays consistent and
// the next pass goes on where this one stopped.
//
// The running server makes a pass FirstPass after it starts and then every
// Every, logging one line per pass with the counts. ops-cockpit prune makes one
// by hand, or with --dry-run only Survey, which counts what a pass would
// remove with the same cutoffs.
//
// # Honest state
//
// The server writes its ages to retention_state when it starts (an "off" kind
// as 0), and every pass writes what it removed and when. ops-cockpit prune
// prints both, so the operator can see what the running server does without
// a route: the wire contract has no place for it (see docs/deployment.md).
//
// # Space
//
// SQLite puts the pages a pass frees on its free list and reuses them for new
// rows; the file does not shrink. docs/deployment.md says how to shrink it
// (a backup is a compact copy).
package retention

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/store"
)

// Timing and size of passes.
const (
	// BatchRows is the most rows one write transaction removes.
	BatchRows = 200
	// FirstPass is how long after start the server makes its first pass.
	FirstPass = 5 * time.Minute
	// Every is the time between the server's passes.
	Every = time.Hour

	busyTries = 5
	busyWait  = 200 * time.Millisecond
	tsLayout  = "2006-01-02T15:04:05Z"
)

// Who made a pass, as retention_state records it.
const (
	ByServer  = "server"
	ByCommand = "command"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Feature is the retention_state table's owner; it serves no route.
func Feature() feature.Feature {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return feature.Feature{Name: "retention", Migrations: sub}
}

// Kinds returns the retention rules of feats, in their order.
func Kinds(feats []feature.Feature) []feature.Retention {
	var out []feature.Retention
	for _, f := range feats {
		if f.Retention != nil {
			out = append(out, *f.Retention)
		}
	}
	return out
}

// Result is what one kind removed, or would remove, in one pass.
type Result struct {
	Kind  string
	Unit  string
	Days  int // 0: off, nothing was looked at
	Tally feature.Tally
}

// Cutoff is the time before which a kind with this age is old.
func Cutoff(now time.Time, days int) time.Time {
	return now.UTC().Truncate(time.Second).Add(-time.Duration(days) * 24 * time.Hour)
}

// Survey counts, reading only, what a pass at now with these ages would remove.
func Survey(ctx context.Context, db *store.DB, kinds []feature.Retention, ages config.Retention, now time.Time) ([]Result, error) {
	out := make([]Result, 0, len(kinds))
	for _, k := range kinds {
		r := Result{Kind: k.Kind, Unit: k.Unit, Days: ages[k.Kind]}
		if r.Days > 0 {
			t, err := k.Survey(ctx, db, Cutoff(now, r.Days))
			if err != nil {
				return out, fmt.Errorf("retention %s: %w", k.Kind, err)
			}
			r.Tally = t
		}
		out = append(out, r)
	}
	return out, nil
}

// Pass removes, in batches, what each kind with an age has that is old and
// no longer live, and records it in retention_state as made by by. On an
// error it returns what was removed until then, which is committed.
func Pass(ctx context.Context, db *store.DB, kinds []feature.Retention, ages config.Retention, now time.Time, by string) ([]Result, error) {
	out := make([]Result, 0, len(kinds))
	var passErr error
	for _, k := range kinds {
		r := Result{Kind: k.Kind, Unit: k.Unit, Days: ages[k.Kind]}
		if r.Days > 0 && passErr == nil {
			cut := Cutoff(now, r.Days)
			for {
				var bt feature.Tally
				err := batch(ctx, db, func(ctx context.Context, tx *sql.Tx) error {
					var err error
					bt, err = k.Prune(ctx, tx, cut, BatchRows)
					return err
				})
				if err != nil {
					passErr = fmt.Errorf("retention %s: %w", k.Kind, err)
					break
				}
				r.Tally.Add(bt)
				if bt.Empty() {
					break
				}
			}
		}
		out = append(out, r)
	}
	if passErr != nil {
		return out, passErr
	}
	return out, record(ctx, db, out, now, by)
}

// batch runs one write, retrying a busy database a few times.
func batch(ctx context.Context, db *store.DB, fn func(context.Context, *sql.Tx) error) error {
	var err error
	for try := 0; try < busyTries; try++ {
		err = db.Writes().Do(ctx, fn)
		if err == nil || !(store.IsBusy(err) || errors.Is(err, store.ErrWriteBudget)) || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(busyWait):
		}
	}
	return err
}

func stamp(t time.Time) string { return t.UTC().Format(tsLayout) }

func parse(s string) time.Time {
	t, err := time.Parse(tsLayout, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// record writes what a pass removed.
func record(ctx context.Context, db *store.DB, results []Result, now time.Time, by string) error {
	return batch(ctx, db, func(ctx context.Context, tx *sql.Tx) error {
		for _, r := range results {
			if _, err := tx.ExecContext(ctx, `INSERT INTO retention_state (kind, pass_at, pass_by, pass_days, removed, inside, bytes)
				VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (kind) DO UPDATE SET pass_at = excluded.pass_at, pass_by = excluded.pass_by,
					pass_days = excluded.pass_days, removed = excluded.removed, inside = excluded.inside, bytes = excluded.bytes`,
				r.Kind, stamp(now), by, r.Days, r.Tally.Rows, r.Tally.Inside, r.Tally.Bytes); err != nil {
				return err
			}
		}
		return nil
	})
}

// RecordSettings writes the running server's ages, every kind's (0 for off).
func RecordSettings(ctx context.Context, db *store.DB, kinds []feature.Retention, ages config.Retention, now time.Time) error {
	return batch(ctx, db, func(ctx context.Context, tx *sql.Tx) error {
		for _, k := range kinds {
			if _, err := tx.ExecContext(ctx, `INSERT INTO retention_state (kind, days, set_at) VALUES (?, ?, ?)
				ON CONFLICT (kind) DO UPDATE SET days = excluded.days, set_at = excluded.set_at`,
				k.Kind, ages[k.Kind], stamp(now)); err != nil {
				return err
			}
		}
		return nil
	})
}

// State is what retention_state holds for one kind.
type State struct {
	Kind string
	// Days is the server's age at SetAt (its latest start); SetAt is zero
	// when no server has started since the table was made.
	Days  int
	SetAt time.Time
	// The latest pass: when, by whom, with which age, and what it removed.
	PassAt   time.Time
	PassBy   string
	PassDays int
	Removed  feature.Tally
}

// ReadState returns the recorded state by kind.
func ReadState(ctx context.Context, q feature.Querier) (map[string]State, error) {
	rows, err := q.QueryContext(ctx, `SELECT kind, days, set_at, pass_at, pass_by, pass_days, removed, inside, bytes FROM retention_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]State{}
	for rows.Next() {
		var s State
		var setAt, passAt string
		if err := rows.Scan(&s.Kind, &s.Days, &setAt, &passAt, &s.PassBy, &s.PassDays, &s.Removed.Rows, &s.Removed.Inside, &s.Removed.Bytes); err != nil {
			return nil, err
		}
		s.SetAt, s.PassAt = parse(setAt), parse(passAt)
		out[s.Kind] = s
	}
	return out, rows.Err()
}

// Options tune Run; the zero value is the server's.
type Options struct {
	First, Every time.Duration
	Now          func() time.Time
	// Passed, when set, is called after each pass (tests wait on it).
	Passed func([]Result, error)
}

// Run is the server's timer: when any kind has an age it makes a pass First
// after it starts and then every Every, until ctx ends, logging one line per
// pass. It returns at once when every kind is off.
func Run(ctx context.Context, db *store.DB, kinds []feature.Retention, ages config.Retention, log *slog.Logger, o Options) {
	if !ages.On() {
		return
	}
	if o.First <= 0 {
		o.First = FirstPass
	}
	if o.Every <= 0 {
		o.Every = Every
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	wait := o.First
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		start := o.Now()
		results, err := Pass(ctx, db, kinds, ages, start, ByServer)
		if ctx.Err() != nil {
			return
		}
		attrs := []any{"took_ms", time.Since(start).Milliseconds()}
		for _, r := range results {
			if r.Days == 0 {
				continue
			}
			attrs = append(attrs, r.Kind+"_days", r.Days, r.Kind+"_removed", r.Tally.Rows, r.Kind+"_bytes", r.Tally.Bytes)
			if r.Tally.Inside > 0 {
				attrs = append(attrs, r.Kind+"_rows_inside", r.Tally.Inside)
			}
		}
		if err != nil {
			log.Error("retention pass stopped; the next pass goes on", append(attrs, "err", err)...)
		} else {
			log.Info("retention pass", attrs...)
		}
		if o.Passed != nil {
			o.Passed(results, err)
		}
		wait = o.Every
	}
}

// Describe is the ages in one short text for a log line: "bus=30d memory=off".
func Describe(kinds []feature.Retention, ages config.Retention) string {
	s := ""
	for i, k := range kinds {
		if i > 0 {
			s += " "
		}
		if d := ages[k.Kind]; d > 0 {
			s += fmt.Sprintf("%s=%dd", k.Kind, d)
		} else {
			s += k.Kind + "=off"
		}
	}
	return s
}
