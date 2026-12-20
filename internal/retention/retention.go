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
// Prune until it removes nothing. The kinds run one after the other and each
// on its own: one that fails stops alone, and the next pass tries it again. Each call is one write transaction through
// the database's write gate (store.Writes.Do, with the same budget as every
// request's write) and removes at most BatchRows rows, so a pass never holds
// SQLite's write lock for long and request writes queue between batches. A
// busy database is retried a few times, then that kind stops with the error.
// A crash, or the server stopping, in the middle rolls back the batch that was
// open; every committed batch is whole, so the database stays consistent and
// the next pass goes on where this one stopped.
//
// The running server makes a pass FirstPass after it starts and then every
// Every, logging one line per pass with the counts. ops-cockpit prune makes one
// by hand, or with --dry-run only Survey, which counts what a pass would
// remove with the same cutoffs.
//
// # The clock
//
// Ages are counted on the host's clock. Before it removes anything a pass
// checks that clock against what the store holds (Skip): when it is behind a
// recorded pass or behind a time the server already wrote, the clock ran
// back and the pass removes nothing, says why, and the next pass checks
// again. The running server also counts each pass's time from its start on
// the monotonic clock, so the system clock stepping forward while it runs
// moves no cutoff (Run). What no check can catch: a server that starts with
// its clock far ahead removes, at its first pass, everything older than the
// age by that clock; and rows stored while the clock was behind carry that
// early time. docs/deployment.md says so: keep time sync on.
//
// # Honest state
//
// The server writes its ages to retention_state when it starts (an "off" kind
// as 0), and every pass writes, per kind, what it removed and when, or why it
// did not finish that kind. ops-cockpit prune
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
	// Skipped says why the kind was not looked at, though it has an age: the
	// clock guard (Skip). "" when it was.
	Skipped string
	// Err is why the kind stopped in the middle; what Tally counts was
	// removed until then. The other kinds run all the same.
	Err error
}

// Cutoff is the time before which a kind with this age is old.
func Cutoff(now time.Time, days int) time.Time {
	return now.UTC().Truncate(time.Second).Add(-time.Duration(days) * 24 * time.Hour)
}

// At is the time a pass works from.
type At struct {
	// Cut is the time the cutoffs count back from.
	Cut time.Time
	// Wall is the system clock, which the clock guard compares with the times
	// already stored. Its zero value means Cut.
	Wall time.Time
}

func (a At) wall() time.Time {
	if a.Wall.IsZero() {
		return a.Cut
	}
	return a.Wall
}

// Skip returns why a pass at this time must not run, or "". The clock is not
// to be trusted when it is behind a pass already recorded, or behind a time
// the server already wrote in any kind's tables (a row "from the future"):
// it ran back, so it cannot count ages. Equal is not behind.
func Skip(ctx context.Context, q feature.Querier, kinds []feature.Retention, at At) (string, error) {
	wall := at.wall()
	state, err := ReadState(ctx, q)
	if err != nil {
		return "", err
	}
	for _, k := range kinds {
		if p := state[k.Kind].PassAt; wall.Before(p) {
			return fmt.Sprintf("the clock (%s) is behind the last recorded %s pass (%s)", clockText(wall), k.Kind, clockText(p)), nil
		}
	}
	for _, k := range kinds {
		if k.Latest == nil {
			continue
		}
		t, err := k.Latest(ctx, q)
		if err != nil {
			return "", fmt.Errorf("retention %s: %w", k.Kind, err)
		}
		if wall.Before(t) {
			return fmt.Sprintf("the clock (%s) is behind a time the server already stored in %s (%s)", clockText(wall), k.Kind, clockText(t)), nil
		}
	}
	return "", nil
}

// Survey counts, reading only, what a pass at this time with these ages would
// remove. When the clock guard would skip the pass, every kind with an age
// says so in Skipped and nothing is counted.
func Survey(ctx context.Context, db *store.DB, kinds []feature.Retention, ages config.Retention, at At) ([]Result, error) {
	out := results(kinds, ages)
	if !ages.On() {
		return out, nil
	}
	why, err := Skip(ctx, db, kinds, at)
	if err != nil {
		return out, err
	}
	for i, k := range kinds {
		r := &out[i]
		if r.Days == 0 {
			continue
		}
		if why != "" {
			r.Skipped = why
			continue
		}
		t, err := k.Survey(ctx, db, Cutoff(at.Cut, r.Days))
		if err != nil {
			return out, fmt.Errorf("retention %s: %w", k.Kind, err)
		}
		r.Tally = t
	}
	return out, nil
}

func results(kinds []feature.Retention, ages config.Retention) []Result {
	out := make([]Result, len(kinds))
	for i, k := range kinds {
		out[i] = Result{Kind: k.Kind, Unit: k.Unit, Days: ages[k.Kind]}
	}
	return out
}

// Pass removes, in batches, what each kind with an age has that is old and
// no longer live, and records in retention_state, per kind, what it removed,
// made by by. A kind that fails stops alone: the other kinds run, and the
// error, joined with any other, is returned with every kind's Result (what a
// failed kind counts was removed and is committed). When the clock guard
// skips the pass, nothing is removed and every kind says so in Skipped; that
// is no error.
func Pass(ctx context.Context, db *store.DB, kinds []feature.Retention, ages config.Retention, at At, by string) ([]Result, error) {
	out := results(kinds, ages)
	if !ages.On() {
		return out, nil
	}
	why, serr := Skip(ctx, db, kinds, at)
	var errs []error
	if serr != nil {
		serr = fmt.Errorf("retention clock guard: %w", serr)
		errs = append(errs, serr)
	}
	for i, k := range kinds {
		r := &out[i]
		switch {
		case r.Days == 0:
		case serr != nil:
			r.Err = serr
		case why != "":
			r.Skipped = why
		default:
			if err := prune(ctx, db, k, Cutoff(at.Cut, r.Days), &r.Tally); err != nil {
				r.Err = fmt.Errorf("retention %s: %w", k.Kind, err)
				errs = append(errs, r.Err)
			}
		}
	}
	if ctx.Err() != nil {
		return out, errors.Join(append(errs, ctx.Err())...)
	}
	if err := record(ctx, db, out, at.Cut, by); err != nil {
		errs = append(errs, fmt.Errorf("record the pass: %w", err))
	}
	return out, errors.Join(errs...)
}

// prune removes one kind's old rows batch by batch until a batch is empty.
func prune(ctx context.Context, db *store.DB, k feature.Retention, cut time.Time, sum *feature.Tally) error {
	for {
		var bt feature.Tally
		err := batch(ctx, db, func(ctx context.Context, tx *sql.Tx) error {
			var err error
			bt, err = k.Prune(ctx, tx, cut, BatchRows)
			return err
		})
		if err != nil {
			return err
		}
		sum.Add(bt)
		if bt.Empty() {
			return nil
		}
	}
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

// clockText is a time to the millisecond, for the clock guard's reason.
func clockText(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func parse(s string) time.Time {
	t, err := time.Parse(tsLayout, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// record writes, per kind with an age, what the pass did: a kind that
// finished gets the pass and what it removed, and loses any problem; a kind
// that was skipped or stopped keeps its last finished pass and gets the
// time and the reason in tried_at and problem.
func record(ctx context.Context, db *store.DB, results []Result, now time.Time, by string) error {
	return batch(ctx, db, func(ctx context.Context, tx *sql.Tx) error {
		for _, r := range results {
			if r.Days == 0 {
				continue
			}
			var err error
			if problem := r.problem(); problem == "" {
				_, err = tx.ExecContext(ctx, `INSERT INTO retention_state (kind, pass_at, pass_by, pass_days, removed, inside, bytes)
					VALUES (?, ?, ?, ?, ?, ?, ?)
					ON CONFLICT (kind) DO UPDATE SET pass_at = excluded.pass_at, pass_by = excluded.pass_by,
						pass_days = excluded.pass_days, removed = excluded.removed, inside = excluded.inside, bytes = excluded.bytes,
						tried_at = '', tried_by = '', problem = ''`,
					r.Kind, stamp(now), by, r.Days, r.Tally.Rows, r.Tally.Inside, r.Tally.Bytes)
			} else {
				_, err = tx.ExecContext(ctx, `INSERT INTO retention_state (kind, tried_at, tried_by, problem) VALUES (?, ?, ?, ?)
					ON CONFLICT (kind) DO UPDATE SET tried_at = excluded.tried_at, tried_by = excluded.tried_by, problem = excluded.problem`,
					r.Kind, stamp(now), by, problem)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// problem is why the kind did not finish, or "".
func (r Result) problem() string {
	switch {
	case r.Err != nil:
		return "stopped: " + r.Err.Error()
	case r.Skipped != "":
		return "skipped: " + r.Skipped
	}
	return ""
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
	// The latest pass that did not finish this kind, when it came after the
	// latest that did: when, by whom, and why ("skipped: ..." by the clock
	// guard, "stopped: ..." by an error). Zero and "" otherwise.
	TriedAt time.Time
	TriedBy string
	Problem string
}

// ReadState returns the recorded state by kind.
func ReadState(ctx context.Context, q feature.Querier) (map[string]State, error) {
	rows, err := q.QueryContext(ctx, `SELECT kind, days, set_at, pass_at, pass_by, pass_days, removed, inside, bytes,
		tried_at, tried_by, problem FROM retention_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]State{}
	for rows.Next() {
		var s State
		var setAt, passAt, triedAt string
		if err := rows.Scan(&s.Kind, &s.Days, &setAt, &passAt, &s.PassBy, &s.PassDays, &s.Removed.Rows, &s.Removed.Inside, &s.Removed.Bytes,
			&triedAt, &s.TriedBy, &s.Problem); err != nil {
			return nil, err
		}
		s.SetAt, s.PassAt, s.TriedAt = parse(setAt), parse(passAt), parse(triedAt)
		out[s.Kind] = s
	}
	return out, rows.Err()
}

// Options tune Run; the zero value is the server's.
type Options struct {
	First, Every time.Duration
	// Now is the system clock (time.Now) and Since the time elapsed since
	// Run started, on the monotonic clock (time.Since). Tests set both.
	Now   func() time.Time
	Since func() time.Duration
	// Passed, when set, is called after each pass (tests wait on it).
	Passed func([]Result, error)
}

// Run is the server's timer: when any kind has an age it makes a pass First
// after it starts and then every Every, until ctx ends, logging one line per
// pass. It returns at once when every kind is off.
//
// A pass counts its cutoffs from the start time plus the time elapsed since,
// on the monotonic clock, so a step of the system clock while the server runs
// moves no cutoff forward; when the system clock is the earlier of the two
// (it stepped back), the pass counts from it, so it removes less, and the
// clock guard (Skip) skips the pass when that is behind what is stored. A host
// whose monotonic clock does not count a sleep only removes later.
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
	if o.Since == nil {
		began := time.Now()
		o.Since = func() time.Duration { return time.Since(began) }
	}
	startWall := o.Now().Round(0)
	wait := o.First
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		began := time.Now()
		at := At{Cut: startWall.Add(o.Since()), Wall: o.Now().Round(0)}
		if at.Wall.Before(at.Cut) {
			at.Cut = at.Wall
		}
		results, err := Pass(ctx, db, kinds, ages, at, ByServer)
		if ctx.Err() != nil {
			return
		}
		logPass(log, results, err, time.Since(began))
		if o.Passed != nil {
			o.Passed(results, err)
		}
		wait = o.Every
	}
}

// logPass writes the one line of a pass.
func logPass(log *slog.Logger, results []Result, err error, took time.Duration) {
	attrs := []any{"took_ms", took.Milliseconds()}
	skipped := ""
	for _, r := range results {
		if r.Days == 0 {
			continue
		}
		if r.Skipped != "" {
			skipped = r.Skipped
			continue
		}
		attrs = append(attrs, r.Kind+"_days", r.Days, r.Kind+"_removed", r.Tally.Rows, r.Kind+"_bytes", r.Tally.Bytes)
		if r.Tally.Inside > 0 {
			attrs = append(attrs, r.Kind+"_rows_inside", r.Tally.Inside)
		}
	}
	switch {
	case err != nil:
		log.Error("retention pass: a kind stopped; the other kinds ran, and the next pass tries again", append(attrs, "err", err)...)
	case skipped != "":
		log.Warn("retention pass skipped, nothing removed: "+skipped+"; keep time sync on", attrs...)
	default:
		log.Info("retention pass", attrs...)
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
