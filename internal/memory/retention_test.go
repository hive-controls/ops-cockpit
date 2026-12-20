package memory

import (
	"net/http"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

func (e *env) updatedMS(id string) int64 {
	e.t.Helper()
	var ms int64
	if err := e.db.QueryRow(`SELECT updated_ms FROM memory_entries WHERE id = ?`, id).Scan(&ms); err != nil {
		e.t.Fatal(err)
	}
	return ms
}

// TestRetentionAgesByTheLatestStoredChange: an entry goes when the server
// last stored a change to it before the cutoff and stays when that was at the
// cutoff; an identical re-push is no change and keeps nothing alive, an edit
// does; the search index follows.
func TestRetentionAgesByTheLatestStoredChange(t *testing.T) {
	e := newEnv(t)
	t0 := e.clock.Now()
	mustStatus(t, e.push(e.tokA, entry("old", "quokka alpha")), http.StatusCreated)
	mustStatus(t, e.push(e.tokA, entry("same", "quokka beta")), http.StatusCreated)
	mustStatus(t, e.push(e.tokA, entry("edited", "quokka gamma")), http.StatusCreated)
	e.clock.Advance(10 * 24 * time.Hour)
	mustStatus(t, e.push(e.tokA, entry("same", "quokka beta")), http.StatusOK)
	mustStatus(t, e.push(e.tokA, entry("edited", "quokka gamma two")), http.StatusOK)
	if e.updatedMS("same") != t0.UnixMilli() {
		t.Fatal("an identical re-push moved updated_ms")
	}

	r := retention()
	// At exactly t0 nothing is older than the cutoff.
	if got := storetest.Survey(t, e.db, r, t0); got.Rows != 0 {
		t.Fatalf("survey at t0: %+v", got)
	}
	cut := t0.Add(time.Millisecond)
	got := storetest.Survey(t, e.db, r, cut)
	if got.Rows != 2 || got.Bytes == 0 || !got.Oldest.Equal(t0) || !got.Newest.Equal(t0) {
		t.Fatalf("survey: %+v, want the two entries of t0", got)
	}
	removed, _ := storetest.Prune(t, e.db, r, cut, 200)
	if removed != got {
		t.Fatalf("removed %+v, the survey said %+v", removed, got)
	}
	if hits := ids(decodeHits(t, e.search("q=quokka"))); len(hits) != 1 || hits[0] != "edited" {
		t.Fatalf("search after the pass: %v, want only the edited entry", hits)
	}
	if n := e.count(`SELECT COUNT(*) FROM memory_fts WHERE memory_fts MATCH 'alpha OR beta'`); n != 0 {
		t.Fatalf("%d index rows still match the removed entries", n)
	}
}

// TestPrunedEntryPushedAgainIsANewEntry: the machine pushes a removed entry
// again (after an edit): it is stored as new, once, with a fresh age, and a
// repeat of the push is unchanged; the id's ownership starts over.
func TestPrunedEntryPushedAgainIsANewEntry(t *testing.T) {
	e := newEnv(t)
	t0 := e.clock.Now()
	mustStatus(t, e.push(e.tokA, entry("e1", "wombat")), http.StatusCreated)
	mustStatus(t, e.push(e.tokA, entry("e2", "numbat")), http.StatusCreated)
	r := retention()
	cut := t0.Add(time.Millisecond)
	storetest.Prune(t, e.db, r, cut, 200)
	mustStatus(t, e.do(req{method: "GET", path: cockpitapi.RouteMemory + "/e1", bearer: e.read}), http.StatusNotFound)

	e.clock.Advance(30 * 24 * time.Hour)
	mustStatus(t, e.push(e.tokA, entry("e1", "wombat edited")), http.StatusCreated)
	mustStatus(t, e.push(e.tokA, entry("e1", "wombat edited")), http.StatusOK)
	if n := e.count(`SELECT COUNT(*) FROM memory_entries WHERE id = 'e1'`); n != 1 {
		t.Fatalf("%d rows of e1", n)
	}
	if got := e.updatedMS("e1"); got != e.clock.Now().UnixMilli() {
		t.Fatalf("updated_ms %d, want the push's time", got)
	}
	// The same cutoff again removes nothing: the entry has its whole age again.
	if removed, _ := storetest.Prune(t, e.db, r, cut, 200); removed.Rows != 0 {
		t.Fatalf("the pushed-again entry was removed: %+v", removed)
	}
	// Nobody owns e2 any more: another machine may push it.
	mustStatus(t, e.push(e.tokB, func() cockpitapi.MemoryPushEntry { x := entry("e2", "numbat"); x.MachineID = machineB; return x }()), http.StatusCreated)
}

// TestRetentionWorksInBatches: more entries than one batch take several
// write transactions and all go.
func TestRetentionWorksInBatches(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 450; i++ {
		if _, err := e.db.Unguarded().Exec(`INSERT INTO memory_entries (id, digest, summary, machine_id, created_at, created_ms, received_ms, updated_ms)
			VALUES (?, 'd', 'kept text', ?, '2026-01-01T00:00:00Z', 1, 1, 1)`, "x"+time.Duration(i).String(), machineA); err != nil {
			t.Fatal(err)
		}
	}
	removed, batches := storetest.Prune(t, e.db, retention(), e.clock.Now(), 200)
	if removed.Rows != 450 || batches != 3 || e.count(`SELECT COUNT(*) FROM memory_entries`) != 0 {
		t.Fatalf("removed %d in %d batches", removed.Rows, batches)
	}
}

// TestRetentionUsesItsIndex: a pass finds its rows through memory_entries_updated.
func TestRetentionUsesItsIndex(t *testing.T) {
	e := newEnv(t)
	storetest.PlanUses(t, e.db, "memory_entries_updated", pruneSelect, int64(1), 200)
}
