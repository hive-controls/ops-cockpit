package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/app"
	"github.com/hive-controls/ops-cockpit/internal/store"
)

func nodesCmd(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), append([]string{"nodes"}, args...), noenv, &out, &errb)
	return code, out.String(), errb.String()
}

// seed stores inventory rows directly, as pushes would have.
func seed(t *testing.T, dir string, ids ...string) {
	t.Helper()
	db, err := app.OpenStore(context.Background(), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, id := range ids {
		if _, err := db.Unguarded().Exec("INSERT INTO nodes_inventory (machine_id, label, inventory, received_at) VALUES (?, '', '{}', 1)", id); err != nil {
			t.Fatal(err)
		}
	}
}

func stored(t *testing.T, dir string) []string {
	t.Helper()
	db, err := app.OpenStore(context.Background(), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	return ids(t, db)
}

func ids(t *testing.T, db *store.DB) []string {
	rows, err := db.Query("SELECT machine_id FROM nodes_inventory ORDER BY machine_id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

func TestNodesForget(t *testing.T) {
	dir := t.TempDir()
	seed(t, dir, "m-1", "m-2")
	code, out, errOut := nodesCmd(t, "forget", "m-1", "--data-dir", dir)
	if code != 0 || !strings.Contains(out, "forgot the stored inventory of machine m-1") || strings.Contains(errOut, "note:") {
		t.Fatalf("forget %d %q %q", code, out, errOut)
	}
	if got := strings.Join(stored(t, dir), ","); got != "m-2" {
		t.Fatalf("stored %s, want only m-2", got)
	}
	// Forgetting again, or an unknown machine, is not an error and changes nothing.
	code, out, _ = nodesCmd(t, "forget", "m-1", "--data-dir", dir)
	if code != 0 || !strings.Contains(out, "no stored inventory for machine m-1") || strings.Join(stored(t, dir), ",") != "m-2" {
		t.Fatalf("again %d %q", code, out)
	}
	// The flag may come first.
	if code, _, errOut := nodesCmd(t, "forget", "--data-dir", dir, "m-2"); code != 0 || len(stored(t, dir)) != 0 {
		t.Fatalf("flag first %d %q", code, errOut)
	}
}

func TestNodesForgetWarnsWhenTheMachineWillReturn(t *testing.T) {
	dir := t.TempDir()
	if code, _, errOut := token(t, noenv, "issue", "--machine-id", "m-1", "--data-dir", dir); code != 0 {
		t.Fatalf("issue: %s", errOut)
	}
	seed(t, dir, "m-1")
	code, _, errOut := nodesCmd(t, "forget", "m-1", "--data-dir", dir)
	if code != 0 || !strings.Contains(errOut, "reappears on its next push") || !strings.Contains(errOut, "token revoke") {
		t.Fatalf("no warning for a machine with an active token: %d %q", code, errOut)
	}
	// After the token is revoked there is nothing to warn about.
	_, list, _ := token(t, noenv, "list", "--data-dir", dir)
	tokenID := strings.Fields(strings.Split(list, "\n")[1])[0]
	if code, _, e := token(t, noenv, "revoke", tokenID, "--data-dir", dir); code != 0 {
		t.Fatalf("revoke: %s", e)
	}
	seed(t, dir, "m-1")
	if code, _, errOut := nodesCmd(t, "forget", "m-1", "--data-dir", dir); code != 0 || strings.Contains(errOut, "note:") {
		t.Fatalf("a warning for a machine with no active token: %d %q", code, errOut)
	}
}

// A mistyped data directory must not create an empty database and answer
// "no stored inventory".
func TestNodesForgetNeedsAnExistingDatabase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mistyped")
	code, out, errOut := nodesCmd(t, "forget", "m-1", "--data-dir", dir)
	if code != 1 || out != "" || !strings.Contains(errOut, "no database") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the data directory was created: %v", err)
	}
	// An existing directory with no database is the same.
	empty := t.TempDir()
	if code, _, _ := nodesCmd(t, "forget", "m-1", "--data-dir", empty); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Fatalf("a database was created in %v", entries)
	}
	// Control: with the database in place the same command works.
	seed(t, empty, "m-1")
	if code, out, _ := nodesCmd(t, "forget", "m-1", "--data-dir", empty); code != 0 || !strings.Contains(out, "forgot") {
		t.Fatalf("%d %q", code, out)
	}
}

func TestNodesUsageErrors(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{},
		{"nope"},
		{"forget"},
		{"forget", "a", "b", "--data-dir", dir},
		{"forget", "bad id", "--data-dir", dir},
		{"forget", "..", "--data-dir", dir},
	} {
		if code, _, errOut := nodesCmd(t, args...); code != 2 || errOut == "" {
			t.Errorf("%v: exit %d %q, want 2 and a message", args, code, errOut)
		}
	}
	if code, out, _ := nodesCmd(t, "help"); code != 0 || !strings.Contains(out, "reappears on its next push") || !strings.Contains(out, "revoke its token first") {
		t.Errorf("help: %d %q", code, out)
	}
}
