package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/app"
)

func pruneCmd(t *testing.T, getenv func(string) string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), append([]string{"prune"}, args...), getenv, &out, &errb)
	return code, out.String(), errb.String()
}

// seedOld stores two finished bus messages from long ago and an open one.
func seedOld(t *testing.T, dir string) {
	t.Helper()
	db, err := app.OpenStore(context.Background(), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`INSERT INTO bus_messages (id, to_project, status, claimed_by, completed_at, created_at, received_at, subject, body) VALUES ('d1', 'p', 'done', 'w', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 's', 'body')`,
		`INSERT INTO bus_messages (id, to_project, status, claimed_by, completed_at, created_at, received_at, subject, body) VALUES ('d2', 'p', 'failed', 'w', '2026-02-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 's', 'body')`,
		`INSERT INTO bus_messages (id, to_project, created_at, received_at, subject) VALUES ('open', 'p', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 's')`,
	} {
		if _, err := db.Unguarded().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

func busCount(t *testing.T, dir string) int {
	t.Helper()
	db, err := app.OpenStore(context.Background(), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM bus_messages`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPruneLooksFirstThenCuts: --dry-run prints what would go and removes
// nothing; with neither flag the command prints the same and removes nothing
// either; with --yes it removes exactly that.
func TestPruneLooksFirstThenCuts(t *testing.T) {
	dir := t.TempDir()
	seedOld(t, dir)
	code, out, errOut := pruneCmd(t, noenv, "--dry-run", "--data-dir", dir, "--retain-bus-days", "30")
	if code != 0 {
		t.Fatalf("dry run: %d %s", code, errOut)
	}
	for _, want := range []string{"Dry run: nothing was removed", "2 finished messages", "2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z", "1 open messages", "memory  off", "No pass has run yet"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run output lacks %q:\n%s", want, out)
		}
	}
	if busCount(t, dir) != 3 {
		t.Fatal("the dry run removed something")
	}
	busEnv := func(k string) string {
		if k == "OPS_COCKPIT_RETAIN_BUS_DAYS" {
			return "30"
		}
		return ""
	}
	code, out, errOut = pruneCmd(t, busEnv, "--data-dir", dir)
	if code != 0 || !strings.Contains(out, "2 finished messages") || !strings.HasSuffix(out, "Nothing was removed: run again with --yes to remove it.\n") || strings.Contains(out, "Removed") {
		t.Fatalf("no flag: %d\n%s\n%s", code, out, errOut)
	}
	if busCount(t, dir) != 3 {
		t.Fatal("prune without --yes removed something")
	}
	if code, _, errOut := pruneCmd(t, busEnv, "--data-dir", dir, "--dry-run", "--yes"); code != 2 || !strings.Contains(errOut, "together") {
		t.Fatalf("--dry-run --yes: %d %s", code, errOut)
	}
	code, out, errOut = pruneCmd(t, busEnv, "--data-dir", dir, "--yes")
	if code != 0 || !strings.Contains(out, "Removed") || !strings.Contains(out, "2 finished messages") {
		t.Fatalf("pass: %d\n%s\n%s", code, out, errOut)
	}
	if busCount(t, dir) != 1 {
		t.Fatal("the pass did not remove the two finished messages")
	}
	if _, out, _ = pruneCmd(t, noenv, "--dry-run", "--data-dir", dir); !strings.Contains(out, "bus 2 finished messages by command") || !strings.Contains(out, "Every kind is off") {
		t.Fatalf("after the pass:\n%s", out)
	}
}

// TestPruneRefusals: an age under the minimum, a stray argument and
// --dry-run with --yes are usage errors; a missing database is an error and creates nothing.
func TestPruneRefusals(t *testing.T) {
	dir := t.TempDir()
	if code, _, errOut := pruneCmd(t, noenv, "--data-dir", dir, "--retain-memory-days", "3"); code != 2 || !strings.Contains(errOut, "minimum of 7 days") {
		t.Fatalf("short age: %d %s", code, errOut)
	}
	if code, _, _ := pruneCmd(t, noenv, "--data-dir", dir, "now"); code != 2 {
		t.Fatalf("stray argument: %d", code)
	}
	if code, _, _ := pruneCmd(t, noenv, "--data-dir", dir, "--dry-run", "--yes", "--retain-bus-days", "30"); code != 2 {
		t.Fatalf("--dry-run --yes: %d", code)
	}
	if code, _, errOut := pruneCmd(t, noenv, "--data-dir", dir, "--retain-bus-days", "30"); code != 1 || !strings.Contains(errOut, "no database") {
		t.Fatalf("no database: %d %s", code, errOut)
	}
}

// TestPruneSkipsWhenTheClockIsBehind: a time the server stored after this
// host's clock means the clock ran back; the dry run says a pass would skip,
// --yes removes nothing and exits 1, and the skip is recorded.
func TestPruneSkipsWhenTheClockIsBehind(t *testing.T) {
	dir := t.TempDir()
	seedOld(t, dir)
	db, err := app.OpenStore(context.Background(), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Unguarded().Exec(`INSERT INTO bus_messages (id, to_project, status, claimed_by, completed_at, created_at, received_at, subject, body)
		VALUES ('ahead', 'p', 'done', 'w', '2999-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 's', 'body')`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	code, out, errOut := pruneCmd(t, noenv, "--dry-run", "--data-dir", dir, "--retain-bus-days", "30")
	if code != 0 || !strings.Contains(out, "would skip and remove nothing: the clock") || !strings.Contains(out, "2999-01-01T00:00:00.000Z") || strings.Contains(out, "finished messages") {
		t.Fatalf("dry run: %d\n%s\n%s", code, out, errOut)
	}
	code, out, errOut = pruneCmd(t, noenv, "--yes", "--data-dir", dir, "--retain-bus-days", "30")
	if code != 1 || !strings.Contains(out, "Skipped, nothing was removed: the clock") {
		t.Fatalf("--yes: %d\n%s\n%s", code, out, errOut)
	}
	if busCount(t, dir) != 4 {
		t.Fatal("a skipped pass removed something")
	}
	if _, out, _ = pruneCmd(t, noenv, "--dry-run", "--data-dir", dir); !strings.Contains(out, "did not finish bus: skipped: the clock") || !strings.Contains(out, "No pass has run yet") {
		t.Fatalf("after the skip:\n%s", out)
	}
}
