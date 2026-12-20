package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"
)

func writesDB(t *testing.T) *DB {
	t.Helper()
	db := open(t, t.TempDir(), featureSets())
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func insertItem(id int) func(context.Context, *sql.Tx) error {
	return func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO alpha_items (id) VALUES (?)", id)
		return err
	}
}

// holdGate holds w's gate until release; it returns once the gate is held.
func holdGate(t *testing.T, w *Writes) (release func()) {
	t.Helper()
	held, stop, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_ = w.Do(context.Background(), func(context.Context, *sql.Tx) error { close(held); <-stop; return nil })
	}()
	<-held
	var once sync.Once
	release = func() { once.Do(func() { close(stop); <-done }) }
	t.Cleanup(release)
	return release
}

func waitFor(t *testing.T, what string, pred func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !pred(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("gave up waiting for %s", what)
		}
	}
}

// TestAHandleOwnsItsGate: the gate belongs to the handle Open returned, so there
// is one per handle and none can be missing; a second handle on the same file (as
// another process has) has a gate of its own; a DB that Open did not make has
// no gate and says so.
func TestAHandleOwnsItsGate(t *testing.T) {
	dir := t.TempDir()
	a := open(t, dir, featureSets())
	b := open(t, dir, featureSets())
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	if a.Writes() == nil || a.Writes() != a.Writes() {
		t.Fatal("a handle does not return its one gate")
	}
	if a.Writes() == b.Writes() {
		t.Fatal("two handles share a gate")
	}
	if err := a.Check(); err != nil {
		t.Fatal(err)
	}
	for name, d := range map[string]*DB{"zero": {}, "nil": nil} {
		if err := d.Check(); err == nil {
			t.Errorf("a %s DB passed Check", name)
		}
	}
}

func TestWritesAreServedInArrivalOrder(t *testing.T) {
	w := writesDB(t).Writes()
	release := holdGate(t, w)
	const n = 12
	var (
		mu    sync.Mutex
		order []int
		wg    sync.WaitGroup
	)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := w.Do(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
				mu.Lock()
				order = append(order, i)
				mu.Unlock()
				return insertItem(i)(ctx, tx)
			})
			if err != nil {
				t.Errorf("writer %d: %v", i, err)
			}
		}()
		base := w.Arrived()
		waitFor(t, fmt.Sprintf("writer %d to queue", i), func() bool { return w.Waiting() == i+1 && w.Arrived() >= base })
	}
	release()
	wg.Wait()
	for i, got := range order {
		if got != i {
			t.Fatalf("served in order %v, want arrival order", order)
		}
	}
}

func TestWriteBudgetEndsAWaitingWriterAndFreesTheQueue(t *testing.T) {
	db := writesDB(t)
	w := db.Writes()
	release := holdGate(t, w)
	// The waiting writer's budget, WriteTimeout, ends at once (a hook stands in
	// for the clock).
	w.SetHooks(Hooks{After: func(d time.Duration, f func()) func() {
		if d != WriteTimeout {
			t.Errorf("the budget is %v, want WriteTimeout %v", d, WriteTimeout)
		}
		go f()
		return func() {}
	}})
	err := w.Do(context.Background(), insertItem(1))
	if !errors.Is(err, ErrWriteBudget) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a writer whose budget ended got %v, want ErrWriteBudget (a DeadlineExceeded)", err)
	}
	if w.Waiting() != 0 {
		t.Fatalf("%d writers still queued", w.Waiting())
	}
	w.SetHooks(Hooks{})
	release()
	if err := w.Do(context.Background(), insertItem(2)); err != nil {
		t.Fatalf("the gate did not come free: %v", err)
	}
	if n := scalar(t, db, "SELECT count(*) FROM alpha_items"); n != 1 {
		t.Fatalf("%d rows: the refused writer wrote", n)
	}
}

func TestACancelledCallerIsReleasedWithItsOwnError(t *testing.T) {
	w := writesDB(t).Writes()
	release := holdGate(t, w)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Do(ctx, insertItem(1)) }()
	waitFor(t, "the writer to queue", func() bool { return w.Waiting() == 1 })
	cancel()
	err := <-done
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrWriteBudget) {
		t.Fatalf("got %v, want the caller's own context.Canceled, not the budget", err)
	}
	if w.Waiting() != 0 {
		t.Fatalf("%d writers still queued", w.Waiting())
	}
	release()
	if err := w.Do(context.Background(), insertItem(2)); err != nil {
		t.Fatal(err)
	}
}

func TestAFailedWriteRollsBackAndReleasesTheGate(t *testing.T) {
	db := writesDB(t)
	w := db.Writes()
	boom := errors.New("refused")
	err := w.Do(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		if err := insertItem(1)(ctx, tx); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("got %v, want the function's own error", err)
	}
	if n := scalar(t, db, "SELECT count(*) FROM alpha_items"); n != 0 {
		t.Fatalf("%d rows after a refused write", n)
	}
	if err := w.Do(context.Background(), insertItem(1)); err != nil {
		t.Fatalf("the gate stayed held: %v", err)
	}
}

func TestAHeldGateDoesNotBlockReads(t *testing.T) {
	db := writesDB(t)
	w := db.Writes()
	if err := w.Do(context.Background(), insertItem(7)); err != nil {
		t.Fatal(err)
	}
	holdGate(t, w)
	ctx, cancel := context.WithTimeout(context.Background(), WriteTimeout/3)
	defer cancel()
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM alpha_items").Scan(&n); err != nil || n != 1 {
		t.Fatalf("a read with the gate held: %d, %v", n, err)
	}
}

// TestABudgetThatEndsBeforeTheCommitIsTheBudget: the budget ending between the
// function and the commit rolls the transaction back, and the commit then
// reports sql.ErrTxDone, which is the spent budget and not a failure of the
// database. A transaction that is done without the budget having ended is not
// the budget.
func TestABudgetThatEndsBeforeTheCommitIsTheBudget(t *testing.T) {
	db := writesDB(t)
	w := db.Writes()
	var fire func()
	var late bool
	w.SetHooks(Hooks{
		After: func(d time.Duration, f func()) func() { fire = f; return func() {} },
		Commit: func(tx *sql.Tx) error {
			if late {
				fire() // the budget ends now; the cancel has rolled the transaction back
			}
			_ = tx.Rollback()
			return tx.Commit() // sql.ErrTxDone
		},
	})
	err := w.Do(context.Background(), insertItem(1))
	if !errors.Is(err, sql.ErrTxDone) || errors.Is(err, ErrWriteBudget) {
		t.Fatalf("a transaction that was done with the budget unspent got %v, want its own sql.ErrTxDone", err)
	}
	late = true
	err = w.Do(context.Background(), insertItem(2))
	if !errors.Is(err, ErrWriteBudget) {
		t.Fatalf("a budget that ended before the commit got %v, want ErrWriteBudget", err)
	}
	if n := scalar(t, db, "SELECT count(*) FROM alpha_items"); n != 0 {
		t.Fatalf("%d rows written by refused writes", n)
	}
}

// TestGrantRacingCancelNeverLeavesTheGateHeld: a writer whose context ends as
// the gate is handed to it must pass the gate on, or every later writer waits
// for ever. Each round queues writers behind a held gate, then releases it and
// cancels every waiter at once, so some tickets are granted and cancelled in
// the same instant; whatever happens, every waiter returns, the gate ends free
// and the queue empty.
func TestGrantRacingCancelNeverLeavesTheGateHeld(t *testing.T) {
	var g gate
	passedOn := 0
	for round := 0; round < 400; round++ {
		if err := g.acquire(context.Background()); err != nil {
			t.Fatal(err)
		}
		const waiters = 8
		ctxs := make([]context.CancelFunc, waiters)
		var wg sync.WaitGroup
		for i := 0; i < waiters; i++ {
			ctx, cancel := context.WithCancel(context.Background())
			ctxs[i] = cancel
			wg.Add(1)
			go func() {
				defer wg.Done()
				if g.acquire(ctx) == nil {
					g.release()
				}
			}()
		}
		for g.waiting() < waiters {
			runtime.Gosched()
		}
		var race sync.WaitGroup
		race.Add(2)
		go func() { defer race.Done(); g.release() }()
		go func() {
			defer race.Done()
			for _, cancel := range ctxs {
				cancel()
			}
		}()
		race.Wait()
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("round %d: waiters never returned: the gate was handed to a cancelled writer and not passed on", round)
		}
		g.mu.Lock()
		held, queued := g.held, len(g.queue)
		g.mu.Unlock()
		if held || queued != 0 {
			t.Fatalf("round %d: gate held=%v with %d queued after every writer returned", round, held, queued)
		}
		passedOn++
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := g.acquire(ctx); err != nil {
		t.Fatalf("the gate is not free after %d rounds: %v", passedOn, err)
	}
	g.release()
}
