package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

// WriteTimeout is the one budget of a write request: the wait in the gate's
// queue, the wait for SQLite's lock and the write itself all draw on it, and
// none has a clock of its own. It starts when the handler asks for the write
// (Writes.Do); the time a request spends before that (reading and checking it,
// the credential lookup, waiting to be scheduled) is outside it. A write that
// has not finished when the budget ends is rolled back and fails with
// ErrWriteBudget at that moment, never later. Every lane that writes uses it;
// none declares a timeout of its own (a guard test in internal/app fails if
// one does).
const WriteTimeout = 1500 * time.Millisecond

// ErrWriteBudget is what Writes.Do fails with when WriteTimeout ended before
// the write finished. It also matches context.DeadlineExceeded, so a caller
// that only asks "did the write run out of time" needs no second test; the
// HTTP answer to it, as to every other busy database, is httpapi.WriteBusy.
var ErrWriteBudget = fmt.Errorf("write budget of %v spent: %w", WriteTimeout, context.DeadlineExceeded)

// Writes is the one write gate of a database. Every writer of the server
// passes through it, one at a time and first come first served, before it
// takes SQLite's write lock: a writer that only polls that lock is served in
// no order at all (it backs off up to 100 ms between tries), so with several
// lanes polling, the one that polls luckiest starves the others. The gate is
// per database and not per lane, so no lane's writes can starve another's.
//
// Reads never use it: with the write-ahead log a reader does not wait for a
// writer. What it does not hold off is another process writing to the same
// file (the operator's token subcommand); that one is held off by SQLite's own
// lock, and is why the gate's holder can still find the database busy.
type Writes struct {
	db    *sql.DB
	gate  gate
	hooks atomic.Pointer[Hooks]
}

// Hooks replace the pieces of a write that a test needs to control. They are
// set with SetHooks, never by the server; a nil field is the real thing.
type Hooks struct {
	// After runs f once after d unless the returned stop is called first
	// (time.AfterFunc): the write budget.
	After func(d time.Duration, f func()) (stop func())
	// Work runs inside every write transaction after it began: a test makes a
	// write take a chosen time with it.
	Work func(ctx context.Context) error
	// Commit ends a write transaction ((*sql.Tx).Commit).
	Commit func(*sql.Tx) error
}

// SetHooks installs test hooks and returns the function that removes them. It
// is for tests: nothing in the server calls it.
func (w *Writes) SetHooks(h Hooks) (restore func()) {
	w.hooks.Store(&h)
	return func() { w.hooks.Store(nil) }
}

// Do runs fn in one write transaction (BEGIN IMMEDIATE, the store's _txlock)
// under the write budget, after the gate has admitted it, and commits when fn
// returns nil. Whatever fn returns is returned as it is, after the rollback.
// Failing to get the gate, the lock or the commit in time returns
// ErrWriteBudget; the caller's own context ending (the server shutting down,
// the client going away) returns that context's error, and the gate is
// released either way. fn must not call Do again (it holds the gate).
func (w *Writes) Do(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) error {
	db := w.db
	var h Hooks
	if p := w.hooks.Load(); p != nil {
		h = *p
	}
	after := h.After
	if after == nil {
		after = realAfter
	}
	commit := h.Commit
	if commit == nil {
		commit = (*sql.Tx).Commit
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var spent atomic.Bool
	defer after(WriteTimeout, func() { spent.Store(true); cancel() })()

	err := func() error {
		if err := w.gate.acquire(ctx); err != nil {
			return err
		}
		defer w.gate.release()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if h.Work != nil {
			if err := h.Work(ctx); err != nil {
				return err
			}
		}
		if err := fn(ctx, tx); err != nil {
			return err
		}
		return commit(tx)
	}()
	// The budget ending cancels the transaction's context, and what the caller
	// sees of that is the cancellation or, when it ended between fn and the
	// commit, the transaction already rolled back (sql.ErrTxDone).
	if err != nil && spent.Load() && (errors.Is(err, context.Canceled) || errors.Is(err, sql.ErrTxDone)) {
		return ErrWriteBudget
	}
	return err
}

// Waiting reports how many writers are queued at the gate and still waiting.
func (w *Writes) Waiting() int { return w.gate.waiting() }

// Arrived reports how many writers have ever asked for the gate.
func (w *Writes) Arrived() int { return w.gate.arrived() }

func realAfter(d time.Duration, f func()) (stop func()) {
	t := time.AfterFunc(d, f)
	return func() { t.Stop() }
}
