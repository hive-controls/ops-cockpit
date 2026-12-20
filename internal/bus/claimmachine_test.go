package bus

import (
	"io/fs"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestAnotherMachineIsNotTheClaimant: a per-machine token of another machine
// cannot complete or release a message that machine-b holds under a live
// claim or has finished, whatever agent it names; machine-b can. The refusal
// is the wrong claimant's 409 and says "on another machine".
func TestAnotherMachineIsNotTheClaimant(t *testing.T) {
	e := newEnv(t)
	e.sendOK(env1("cm1", "p"))
	mustStatus(t, e.claim(e.tokB, "cm1", worker), 200)
	before := e.one("cm1")

	w := e.complete(e.tokA, "cm1", worker, "done")
	mustStatus(t, w, http.StatusConflict)
	if b := errorBody(t, w); b.Error != "the caller is not the message's claimant" || !strings.Contains(b.Hint, "on another machine") {
		t.Errorf("complete from another machine: %+v", b)
	}
	w = e.release(e.tokA, "cm1", worker)
	mustStatus(t, w, http.StatusConflict)
	if b := errorBody(t, w); !strings.Contains(b.Hint, "on another machine") || !strings.Contains(b.Hint, "releases a claim") {
		t.Errorf("release from another machine: %+v", b)
	}
	if got := e.one("cm1"); got != before {
		t.Fatalf("a refused request changed the message:\n before %+v\n after  %+v", before, got)
	}

	mustStatus(t, e.complete(e.tokB, "cm1", worker, "done"), 200)
	finished := e.one("cm1")
	// Another machine can neither repeat the completion nor replay it.
	mustStatus(t, e.complete(e.tokA, "cm1", worker, "done"), http.StatusConflict)
	w = e.release(e.tokA, "cm1", worker)
	mustStatus(t, w, http.StatusConflict)
	if b := errorBody(t, w); !strings.Contains(b.Hint, "finished by") {
		t.Errorf("replay from another machine: %+v", b)
	}
	if got := e.one("cm1"); got != finished {
		t.Fatalf("a refused replay changed the message:\n before %+v\n after  %+v", finished, got)
	}
	// The machine that finished it replays it, under any agent name, as before.
	mustStatus(t, e.complete(e.tokB, "cm1", worker, "done"), 200)
	mustStatus(t, e.release(e.tokB, "cm1", other), 200)
	// Released, it is anyone's again.
	mustStatus(t, e.claim(e.tokA, "cm1", worker), 200)
	mustStatus(t, e.complete(e.tokA, "cm1", worker, "done"), 200)
}

// TestClaimingMachineKeepsTheOtherRules: what the claiming machine does not
// change. A passed lease is released and claimed by any machine; a
// never-claimed message is completed by any caller and then belongs to that
// caller's machine; the admin tier and the shared machine token are fenced by
// the agent string alone; a claim made by an unbound credential binds no
// machine; a message addressed to an agent of another machine can be claimed.
func TestClaimingMachineKeepsTheOtherRules(t *testing.T) {
	e := newEnv(t)
	for _, id := range []string{"k1", "k2", "k3", "k4", "k5"} {
		e.sendOK(env1(id, "p"))
	}
	addressed := env1("k6", "p")
	addressed.ToAgent = target
	e.sendOK(addressed)

	// A passed lease.
	mustStatus(t, e.post(e.tokB, cockpitapi.RouteBusClaim, cockpitapi.BusClaimRequest{ID: "k1", Agent: worker, LeaseSeconds: 30}), 200)
	mustStatus(t, e.release(e.tokA, "k1", worker), http.StatusConflict)
	e.clock.Advance(31 * time.Second)
	mustStatus(t, e.release(e.tokA, "k1", other), 200)
	mustStatus(t, e.claim(e.tokA, "k1", other), 200)
	mustStatus(t, e.complete(e.tokA, "k1", other, "done"), 200)

	// The outbox path: complete without a claim, from machine-a.
	mustStatus(t, e.complete(e.tokA, "k2", "redeliver-local-only", "failed"), 200)
	mustStatus(t, e.release(e.tokB, "k2", "redeliver-local-only"), http.StatusConflict)
	mustStatus(t, e.release(e.tokA, "k2", "redeliver-local-only"), 200)

	// The admin tier keeps its power over machine-b's claim, and the
	// message stays machine-b's.
	mustStatus(t, e.claim(e.tokB, "k3", worker), 200)
	mustStatus(t, e.complete(e.creds.admin, "k3", other, "done"), http.StatusConflict)
	mustStatus(t, e.complete(e.creds.admin, "k3", worker, "done"), 200)
	mustStatus(t, e.release(e.tokA, "k3", worker), http.StatusConflict)
	mustStatus(t, e.release(e.creds.admin, "k3", other), 200)

	// The shared machine token is fenced by the agent string alone.
	mustStatus(t, e.claim(e.tokB, "k4", worker), 200)
	mustStatus(t, e.complete(e.creds.mach, "k4", other, "done"), http.StatusConflict)
	mustStatus(t, e.complete(e.creds.mach, "k4", worker, "done"), 200)

	// A claim by the shared token records no machine: any machine naming the
	// claimant completes it, as before.
	mustStatus(t, e.claim(e.creds.mach, "k5", worker), 200)
	mustStatus(t, e.complete(e.tokA, "k5", worker, "done"), 200)

	// claim is not bound to a machine.
	mustStatus(t, e.claim(e.tokA, "k6", target), 200)
}

// TestRowsClaimedBeforeTheMigrationHaveNoMachine: a database made by the
// first bus migration keeps its rows, their seq, the seq counter and the
// indexes through the second, which rebuilds the table; and a claim stored
// before it is fenced by the agent string alone, as it was.
func TestRowsClaimedBeforeTheMigrationHaveNoMachine(t *testing.T) {
	dir := t.TempDir()
	first, err := fs.ReadFile(migrationsFS(), "0001_bus_tables.sql")
	if err != nil {
		t.Fatal(err)
	}
	db := storetest.Open(t, dir, store.MigrationSet{Owner: "bus", FS: fstest.MapFS{"0001_bus_tables.sql": {Data: first}}})
	for _, q := range []string{
		`INSERT INTO bus_messages (seq, id, to_project, status, claimed_by, claimed_at, lease_until, created_at, received_at, subject)
		 VALUES (7, 'old1', 'p', 'in_progress', 'worker', '2026-12-14T11:00:00Z', '2026-12-14T13:00:00Z', '2026-12-14T11:00:00Z', '2026-12-14T11:00:00Z', 's')`,
		`INSERT INTO bus_messages (seq, id, to_project, status, claimed_by, claimed_at, lease_until, completed_at, read_at, created_at, received_at, subject, body)
		 VALUES (9, 'old2', 'p', 'done', 'worker', '2026-12-14T11:00:00Z', '2026-12-14T13:00:00Z', '2026-12-14T11:30:00Z', '2026-12-14T11:30:00Z', '2026-12-14T11:00:00Z', '2026-12-14T11:00:00Z', 's', 'the body')`,
		// A row with seq 12 was stored and is gone: 12 is never used again.
		`UPDATE sqlite_sequence SET seq = 12 WHERE name = 'bus_messages'`,
	} {
		if _, err := db.Unguarded().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	e := newEnv(t, inDir(dir, newCreds(t), newClock()))
	if n := e.total(); n != 2 {
		t.Fatalf("%d messages after the migration, want 2", n)
	}
	if got := e.one("old2"); got.Body != "the body" || got.Status != "done" || got.ClaimedBy != worker {
		t.Fatalf("old2 after the migration: %+v", got)
	}
	query := func(q string) string {
		t.Helper()
		var out string
		if err := e.db.QueryRow(q).Scan(&out); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return out
	}
	if got := query(`SELECT group_concat(seq) FROM (SELECT seq FROM bus_messages ORDER BY seq)`); got != "7,9" {
		t.Errorf("seq after the migration: %s, want 7,9", got)
	}
	if got := query(`SELECT group_concat(name) FROM (SELECT name FROM sqlite_master WHERE tbl_name = 'bus_messages' AND type = 'index' AND sql IS NOT NULL ORDER BY name)`); got != "bus_messages_finished_age,bus_messages_open,bus_messages_open_project,bus_messages_project,bus_messages_project_status,bus_messages_status" {
		t.Errorf("indexes after the migration: %s", got)
	}
	if got := query(`SELECT count(*) FROM sqlite_master WHERE instr(sql, 'bus_messages_old') > 0`); got != "0" {
		t.Errorf("%s schema entries still name the migration's own table", got)
	}
	e.sendOK(env1("new1", "p"))
	if got := query(`SELECT seq FROM bus_messages WHERE id = 'new1'`); got != "13" {
		t.Errorf("the next message got seq %s, want 13", got)
	}
	mustStatus(t, e.complete(e.tokA, "old1", other, "done"), http.StatusConflict)
	mustStatus(t, e.complete(e.tokA, "old1", worker, "done"), 200)
	mustStatus(t, e.release(e.tokB, "old2", other), 200)
}
