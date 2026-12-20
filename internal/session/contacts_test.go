package session

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
)

func (e *env) contacts() map[string]feature.Contact {
	e.t.Helper()
	m, err := e.svc.LastContacts(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

// dbLastUsed returns the stored last_used_at of every token, by id, to show
// that LastContacts never writes.
func (e *env) dbLastUsed() map[string]int64 {
	e.t.Helper()
	rows, err := e.db.Query("SELECT id, coalesce(last_used_at, -1) FROM session_machine_tokens")
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var ms int64
		if err := rows.Scan(&id, &ms); err != nil {
			e.t.Fatal(err)
		}
		out[id] = ms
	}
	return out
}

// TestLastContactsReadsMemoryThenDatabase: a use is visible at once (memory),
// stays visible across the flush (database), and the call writes nothing.
func TestLastContactsReadsMemoryThenDatabase(t *testing.T) {
	e := newEnv(t)
	rec, tok := e.issue("m-1")
	if got := e.contacts(); len(got) != 0 {
		t.Fatalf("an unused token is a contact: %v", got)
	}
	e.metaFull(req{bearer: tok})
	used := e.clock.Now()
	if got := e.contacts()["m-1"].At; !got.Equal(used) {
		t.Fatalf("memory: %v, want %v", got, used)
	}
	if got := e.dbLastUsed()[rec.ID]; got != -1 {
		t.Fatalf("LastContacts or verify wrote last_used_at %d", got)
	}
	if err := e.tokens.act.flush(context.Background(), e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if got := e.contacts()["m-1"].At; !got.Equal(used) {
		t.Fatalf("database: %v, want %v", got, used)
	}
	before := e.dbLastUsed()
	for i := 0; i < 3; i++ {
		e.contacts()
	}
	if after := e.dbLastUsed(); after[rec.ID] != before[rec.ID] {
		t.Fatalf("LastContacts wrote: %v -> %v", before, after)
	}
	// The returned map is the caller's.
	e.contacts()["m-1"] = feature.Contact{}
	if got := e.contacts()["m-1"].At; !got.Equal(used) {
		t.Fatalf("a caller changed the service's answer: %v", got)
	}
}

// TestLastContactsIsTheLatestOfAMachinesTokens: several tokens of a machine,
// some revoked; machines are kept apart; the later of memory and database
// wins for each token.
func TestLastContactsIsTheLatestOfAMachinesTokens(t *testing.T) {
	e := newEnv(t)
	recA1, tokA1 := e.issue("m-a")
	_, tokA2 := e.issue("m-a")
	_, tokB := e.issue("m-b")
	e.metaFull(req{bearer: tokA1})
	t1 := e.clock.Now()
	e.clock.Advance(time.Minute)
	e.metaFull(req{bearer: tokB})
	t2 := e.clock.Now()
	e.clock.Advance(time.Minute)
	e.metaFull(req{bearer: tokA2})
	t3 := e.clock.Now()
	got := e.contacts()
	if len(got) != 2 || !got["m-a"].At.Equal(t3) || !got["m-b"].At.Equal(t2) {
		t.Fatalf("contacts %v, want m-a %v m-b %v", got, t3, t2)
	}
	// A revoked token's contact happened: it still counts, never beyond what
	// it did. Revoke the older token (no change), then the one that made the
	// latest contact (still reported).
	if _, err := e.tokens.Revoke(context.Background(), recA1.ID); err != nil {
		t.Fatal(err)
	}
	if got := e.contacts()["m-a"].At; !got.Equal(t3) {
		t.Fatalf("after revoking the older token %v, want %v", got, t3)
	}
	list, err := e.tokens.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, tk := range list {
		if tk.MachineID == "m-a" && !tk.Revoked() {
			if _, err := e.tokens.Revoke(context.Background(), tk.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := e.contacts()["m-a"].At; !got.Equal(t3) {
		t.Fatalf("after revoking the token of the latest contact %v, want %v", got, t3)
	}
	// Flushed in one transaction, then a newer use in memory: the newer wins.
	if err := e.tokens.act.flush(context.Background(), e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Minute)
	e.metaFull(req{bearer: tokB})
	if got := e.contacts()["m-b"].At; !got.Equal(e.clock.Now()) {
		t.Fatalf("memory newer than the database: %v, want %v", got, e.clock.Now())
	}
	// Control: only A1's use was t1; the machine's answer is not it.
	if e.contacts()["m-a"].At.Equal(t1) {
		t.Fatalf("m-a reports its oldest token's use")
	}
}

// TestLastContactsSeesARecordBeingFlushed: a record the flusher has taken out
// of memory but not yet committed is still reported (it is in one place or
// the other at every instant), and a failed flush does not lose it.
func TestLastContactsSeesARecordBeingFlushed(t *testing.T) {
	e := newEnv(t)
	rec, tok := e.issue("m-1")
	e.metaFull(req{bearer: tok})
	used := e.clock.Now()
	a := e.tokens.act
	// Stand in for the middle of flush: swapped out of tokens, not committed.
	a.mu.Lock()
	a.flushing, a.tokens = a.tokens, map[string]int64{}
	a.mu.Unlock()
	if got := e.contacts()["m-1"].At; !got.Equal(used) {
		t.Fatalf("in-flight record hidden: %v, want %v", got, used)
	}
	if e.dbLastUsed()[rec.ID] != -1 {
		t.Fatal("the stand-in committed")
	}
	a.mu.Lock()
	a.flushing = nil
	a.mu.Unlock()
	if got := e.contacts(); len(got) != 0 {
		t.Fatalf("a record in neither place is reported: %v", got)
	}

	// The real flush clears flushing once it has written, and on failure
	// puts the record back.
	e2 := newEnv(t)
	rec2, tok2 := e2.issue("m-2")
	e2.metaFull(req{bearer: tok2})
	used2 := e2.clock.Now()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e2.tokens.act.flush(ctx, e2.clock.Now()); err == nil {
		t.Fatal("a flush with a cancelled context succeeded")
	}
	if got := e2.contacts()["m-2"].At; !got.Equal(used2) {
		t.Fatalf("after a failed flush: %v, want %v", got, used2)
	}
	if err := e2.tokens.act.flush(context.Background(), e2.clock.Now()); err != nil {
		t.Fatal(err)
	}
	e2.tokens.act.mu.Lock()
	left := len(e2.tokens.act.flushing) + len(e2.tokens.act.tokens)
	e2.tokens.act.mu.Unlock()
	if left != 0 || e2.dbLastUsed()[rec2.ID] != used2.UnixMilli() {
		t.Fatalf("after a good flush: %d records left in memory, database %d", left, e2.dbLastUsed()[rec2.ID])
	}
}

// TestLastContactsCoversMachineBoundTokensOnly: the shared machine token, the
// admin token, the read token and a human session name no machine.
func TestLastContactsCoversMachineBoundTokensOnly(t *testing.T) {
	e := newEnv(t)
	e.metaFull(req{bearer: e.mach})
	e.metaFull(req{bearer: e.admin})
	e.metaFull(req{bearer: e.read})
	e.metaFull(req{cookie: e.signIn()})
	if got := e.contacts(); len(got) != 0 {
		t.Fatalf("contacts %v", got)
	}
}

func TestLastContactsBeforeOpenIsEmpty(t *testing.T) {
	s := newService(config.Config{}, time.Now)
	got, err := s.LastContacts(context.Background())
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
}

// TestLastContactsDuringARealFlush goes through flush() itself: another
// connection holds the write lock, so the flush has taken the record out of
// memory but cannot commit it. The use must still be reported (it is in the
// flusher's in-flight map), and still be after the flush commits. Without the
// flush recording its batch as in flight, the use is in neither place and the
// machine disappears for as long as the write waits.
func TestLastContactsDuringARealFlush(t *testing.T) {
	e := newEnv(t)
	rec, tok := e.issue("m-1")
	e.metaFull(req{bearer: tok})
	used := e.clock.Now()
	a := e.tokens.act

	conn, err := e.db.Unguarded().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	locked := true
	unlock := func() {
		if locked {
			locked = false
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			_ = conn.Close()
		}
	}
	t.Cleanup(unlock)
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.flush(ctx, e.clock.Now()) }()

	// Wait until the flush has taken the record out of memory.
	deadline := time.Now().Add(10 * time.Second)
	for {
		a.mu.Lock()
		taken := len(a.tokens) == 0
		a.mu.Unlock()
		if taken {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the flush never took the record")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("the flush finished while the write lock was held: %v", err)
	case <-time.After(50 * time.Millisecond): // still blocked on the lock
	}
	if got := e.contacts()["m-1"]; !got.At.Equal(used) {
		t.Fatalf("during the flush the use is hidden: %v, want %v", got.At, used)
	}
	if e.dbLastUsed()[rec.ID] != -1 {
		t.Fatal("the database already holds the use: the test did not hold the flush")
	}

	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := e.contacts()["m-1"]; !got.At.Equal(used) {
		t.Fatalf("after the flush: %v, want %v", got.At, used)
	}
	if e.dbLastUsed()[rec.ID] != used.UnixMilli() {
		t.Fatal("the flush did not write the use")
	}
}

// TestLastContactsReportsWhetherAMachineHoldsAnUnrevokedToken is the Active
// flag of feature.Contact.
func TestLastContactsReportsWhetherAMachineHoldsAnUnrevokedToken(t *testing.T) {
	e := newEnv(t)
	recA, tokA := e.issue("m-a")
	_, tokB := e.issue("m-b")
	e.metaFull(req{bearer: tokA})
	e.metaFull(req{bearer: tokB})
	if c := e.contacts(); !c["m-a"].Active || !c["m-b"].Active {
		t.Fatalf("contacts %+v", c)
	}
	if _, err := e.tokens.Revoke(context.Background(), recA.ID); err != nil {
		t.Fatal(err)
	}
	c := e.contacts()
	if c["m-a"].Active || !c["m-b"].Active || c["m-a"].At.IsZero() {
		t.Fatalf("after revoking m-a's only token: %+v", c)
	}
	// A new token for m-a makes it active again, with the old contact kept.
	e.issue("m-a")
	if c := e.contacts(); !c["m-a"].Active || c["m-a"].At.IsZero() {
		t.Fatalf("after a new token: %+v", c["m-a"])
	}
	// A machine whose token was never used makes no contact at all.
	e.issue("m-never")
	if _, ok := e.contacts()["m-never"]; ok {
		t.Fatal("an unused token is a contact")
	}
}

// TestActivityFlushWaitsOnTheDatabaseGate: the flush is a writer like any
// other, so while something else holds the database's write gate it waits for
// the budget and fails with store.ErrWriteBudget, keeping what it had to write
// for the next interval; once the gate is free the same flush succeeds. (A
// name check cannot tell a flush that begins its own transaction from one that
// goes through the gate; this can.)
func TestActivityFlushWaitsOnTheDatabaseGate(t *testing.T) {
	e := newEnv(t)
	rec, tok := e.issue("m-1")
	e.metaFull(req{bearer: tok})
	release := storetest.HoldGate(t, e.db)

	start := time.Now()
	err := e.tokens.act.flush(context.Background(), e.clock.Now())
	took := time.Since(start)
	if !errors.Is(err, store.ErrWriteBudget) {
		t.Fatalf("a flush with the gate held returned %v, want store.ErrWriteBudget", err)
	}
	if took < store.WriteTimeout-250*time.Millisecond || took > store.WriteTimeout+time.Second {
		t.Fatalf("the flush gave up after %v, want about the budget %v", took, store.WriteTimeout)
	}
	if got := e.dbLastUsed()[rec.ID]; got != -1 {
		t.Fatalf("a refused flush wrote last_used_at %d", got)
	}
	release()
	if err := e.tokens.act.flush(context.Background(), e.clock.Now()); err != nil {
		t.Fatalf("the flush after the gate was free: %v", err)
	}
	if got := e.dbLastUsed()[rec.ID]; got == -1 {
		t.Fatal("the use was lost: the refused flush did not keep it for the next one")
	}
}
