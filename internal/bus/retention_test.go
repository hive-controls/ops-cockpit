package bus

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
)

// TestRetentionRemovesFinishedMessagesPastTheAge: a finished message goes
// when it finished before the cutoff and stays when it finished at it; an
// unread, an in_progress and a released message stay whatever their age.
func TestRetentionRemovesFinishedMessagesPastTheAge(t *testing.T) {
	e := newEnv(t)
	for _, id := range []string{"done-old", "failed-old", "done-edge", "unread", "claimed", "released"} {
		e.sendOK(env1(id, "p"))
	}
	mustStatus(t, e.claim(e.tokA, "claimed", worker), http.StatusOK)
	mustStatus(t, e.claim(e.tokA, "released", worker), http.StatusOK)
	mustStatus(t, e.release(e.tokA, "released", worker), http.StatusOK)
	mustStatus(t, e.complete(e.tokA, "done-old", worker, "done"), http.StatusOK)
	mustStatus(t, e.complete(e.tokA, "failed-old", worker, "failed"), http.StatusOK)
	e.clock.Advance(time.Hour)
	edge := e.clock.Now()
	mustStatus(t, e.complete(e.tokA, "done-edge", worker, "done"), http.StatusOK)

	r := retention()
	got := storetest.Survey(t, e.db, r, edge)
	if got.Rows != 2 || got.Kept != 3 || got.Bytes == 0 {
		t.Fatalf("survey at the edge: %+v, want 2 to remove and 3 open kept", got)
	}
	removed, _ := storetest.Prune(t, e.db, r, edge, 200)
	if removed.Rows != 2 || removed.Bytes != got.Bytes || !removed.Oldest.Equal(got.Oldest) || !removed.Newest.Equal(got.Newest) {
		t.Fatalf("removed %+v, the survey said %+v", removed, got)
	}
	for _, id := range []string{"done-edge", "unread", "claimed", "released"} {
		e.one(id)
	}
	if n := e.total(); n != 4 {
		t.Fatalf("%d messages left, want 4", n)
	}
	// One second later the edge message is past the age too; the open ones stay.
	removed, _ = storetest.Prune(t, e.db, r, edge.Add(time.Second), 200)
	if removed.Rows != 1 || e.total() != 3 {
		t.Fatalf("removed %+v, %d left, want 1 and 3", removed, e.total())
	}
	// However old: open work is never removed.
	removed, _ = storetest.Prune(t, e.db, r, edge.Add(10*365*24*time.Hour), 200)
	if removed.Rows != 0 || e.total() != 3 {
		t.Fatalf("open messages removed: %+v, %d left", removed, e.total())
	}
	if got := e.one("claimed").Status; got != "in_progress" {
		t.Fatalf("claimed message is %s", got)
	}
}

// TestRetentionKeepsListCursorsValid: a cursor taken before a pass still
// pages after it, to the messages that are left.
func TestRetentionKeepsListCursorsValid(t *testing.T) {
	e := newEnv(t)
	for _, id := range []string{"m1", "m2", "m3", "m4", "m5", "m6"} {
		e.sendOK(env1(id, "p"))
	}
	for _, id := range []string{"m2", "m3", "m4", "m5"} {
		mustStatus(t, e.complete(e.tokA, id, worker, "done"), http.StatusOK)
	}
	first := e.list("to_project=p&include_read=true&limit=2")
	if len(first.Messages) != 2 || first.Messages[0].ID != "m6" || first.NextCursor == "" {
		t.Fatalf("first page %+v", first)
	}
	if removed, _ := storetest.Prune(t, e.db, retention(), e.clock.Now().Add(time.Second), 200); removed.Rows != 4 {
		t.Fatalf("removed %d, want 4", removed.Rows)
	}
	next := e.list("to_project=p&include_read=true&limit=2&cursor=" + first.NextCursor)
	if len(next.Messages) != 1 || next.Messages[0].ID != "m1" || next.NextCursor != "" {
		t.Fatalf("the page after the cursor: %+v", next)
	}
}

// TestPrunedMessageSentAgainIsStoredOnce: the same id sent after its message
// was removed is a new unread message, and a repeat of it is a duplicate.
func TestPrunedMessageSentAgainIsStoredOnce(t *testing.T) {
	e := newEnv(t)
	e.sendOK(env1("m1", "p"))
	mustStatus(t, e.complete(e.tokA, "m1", worker, "done"), http.StatusOK)
	storetest.Prune(t, e.db, retention(), e.clock.Now().Add(time.Second), 200)
	if e.total() != 0 {
		t.Fatal("the finished message was not removed")
	}
	e.sendOK(env1("m1", "p"))
	e.sendOK(env1("m1", "p"))
	if got := e.one("m1"); got.Status != "unread" || got.Attempts != 0 {
		t.Fatalf("sent again: %+v", got)
	}
	if n := e.total(); n != 1 {
		t.Fatalf("%d messages, want 1", n)
	}
}

// TestRetentionWorksInBatches: more finished rows than one batch take
// several write transactions, each at most the limit, and all of them go.
func TestRetentionWorksInBatches(t *testing.T) {
	e := newEnv(t)
	tx := e.db.Unguarded()
	for i := 0; i < 450; i++ {
		if _, err := tx.Exec(`INSERT INTO bus_messages (id, to_project, status, claimed_by, completed_at, created_at, received_at, subject, body)
			VALUES (?, 'p', 'done', 'w', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 's', 'b')`, "x"+time.Duration(i).String()); err != nil {
			t.Fatal(err)
		}
	}
	e.sendOK(env1("open", "p"))
	removed, batches := storetest.Prune(t, e.db, retention(), e.clock.Now(), 200)
	if removed.Rows != 450 || batches != 3 {
		t.Fatalf("removed %d in %d batches, want 450 in 3", removed.Rows, batches)
	}
	if e.total() != 1 {
		t.Fatalf("%d left, want the open one", e.total())
	}
}

// TestRetentionUsesItsIndex: a pass finds its rows through the partial index
// of migration 0003, not by reading the table.
func TestRetentionUsesItsIndex(t *testing.T) {
	e := newEnv(t)
	storetest.PlanUses(t, e.db, "bus_messages_finished_age", pruneSelect, "2026-01-01T00:00:00Z", 200)
}

// TestRetentionPassDoesNotSort: the batch query reads the index in its order.
func TestRetentionPassDoesNotSort(t *testing.T) {
	e := newEnv(t)
	rows, err := e.db.Query("EXPLAIN QUERY PLAN "+pruneSelect, "2026-01-01T00:00:00Z", 200)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(detail, "TEMP B-TREE") {
			t.Fatalf("the batch query sorts: %s", detail)
		}
	}
}
