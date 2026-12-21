package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/app"
	"github.com/hive-controls/ops-cockpit/internal/webpush"
)

func webPushCmd(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), append([]string{"web-push"}, args...), noenv, &out, &errb)
	return code, out.String(), errb.String()
}

// seedDevices stores subscriptions directly, as the PUT route would have.
func seedDevices(t *testing.T, dir string, ids ...string) {
	t.Helper()
	db, err := app.OpenStore(context.Background(), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i, id := range ids {
		// The first device's last send was refused with 403.
		status, failure := any(nil), any(nil)
		if i == 0 {
			status, failure = 403, "auth"
		}
		if _, err := db.Unguarded().Exec(`INSERT INTO webpush_subscriptions (id, endpoint, p256dh, auth, key_id, created_at, created_ns,
			last_status, last_failure) VALUES (?, ?, zeroblob(65), zeroblob(16), 'abcd1234', '2026-12-21T09:00:00Z', ?, ?, ?)`,
			id, "https://push.example.com/send/secretPathSegment"+id, i, status, failure); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWebPushListAndForget(t *testing.T) {
	dir := t.TempDir()
	a, b, c := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	seedDevices(t, dir, a, b, c)
	code, out, errOut := webPushCmd(t, "list", "--data-dir", dir)
	if code != 0 || !strings.Contains(out, "LAST_STATUS") || !strings.Contains(out, a) || !strings.Contains(out, "push.example.com") ||
		!strings.Contains(out, "present-inert") || !strings.Contains(out, "403") || !strings.Contains(out, "auth") {
		t.Fatalf("list %d %q %q", code, out, errOut)
	}
	if strings.Contains(out, "secretPathSegment") || strings.Contains(out, "/send/") {
		t.Fatalf("list shows the endpoint's path: %s", out)
	}
	code, out, _ = webPushCmd(t, "list", "--json", "--data-dir", dir)
	var list []webpush.Record
	if code != 0 || json.Unmarshal([]byte(out), &list) != nil || len(list) != 3 || strings.Contains(out, "secretPathSegment") ||
		list[0].LastStatus != 403 || list[0].LastFailure != "auth" || list[1].LastStatus != 0 {
		t.Fatalf("list --json %d %q", code, out)
	}
	code, out, _ = webPushCmd(t, "forget", a, "--data-dir", dir)
	if code != 0 || !strings.Contains(out, "forgot device "+a) {
		t.Fatalf("forget %d %q", code, out)
	}
	code, out, _ = webPushCmd(t, "forget", a, "--data-dir", dir)
	if code != 0 || !strings.Contains(out, "no device") {
		t.Fatalf("forget again %d %q", code, out)
	}
	code, out, _ = webPushCmd(t, "forget", "--all", "--data-dir", dir)
	if code != 0 || !strings.Contains(out, "forgot 2 devices") {
		t.Fatalf("forget --all %d %q", code, out)
	}
	code, out, _ = webPushCmd(t, "list", "--json", "--data-dir", dir)
	if code != 0 || strings.TrimSpace(out) != "[]" {
		t.Fatalf("list after forget --all: %q", out)
	}
}

func TestWebPushCommandUsage(t *testing.T) {
	dir := t.TempDir()
	seedDevices(t, dir)
	for name, args := range map[string][]string{
		"no verb":           nil,
		"unknown verb":      {"bogus"},
		"forget no id":      {"forget", "--data-dir", dir},
		"forget two ids":    {"forget", "a", "b", "--data-dir", dir},
		"forget --all + id": {"forget", "--all", "a", "--data-dir", dir},
		"list with an arg":  {"list", "x", "--data-dir", dir},
	} {
		if code, _, _ := webPushCmd(t, args...); code != 2 {
			t.Errorf("%s: exit %d, want 2", name, code)
		}
	}
	if code, out, _ := webPushCmd(t, "help"); code != 0 || !strings.Contains(out, "web-push forget --all") {
		t.Errorf("help %d %q", code, out)
	}
	// A data directory with no database: an error, and nothing is created.
	empty := t.TempDir()
	if code, _, errOut := webPushCmd(t, "list", "--data-dir", empty); code != 1 || errOut == "" {
		t.Errorf("no database: %d %q", code, errOut)
	}
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Errorf("list created %v", entries)
	}
}

// TestServeRefusesWebPushWithoutApprovals: the server does not start, and
// says which rule.
func TestServeRefusesWebPushWithoutApprovals(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	var out bytes.Buffer
	code := run(refusalCtx(t), serveArgs(dir, "--web-push", "--public-origin", "https://cockpit.example.com"), noenv, &out, &out)
	if code != 2 || !strings.Contains(out.String(), "--web-push needs --approvals") {
		t.Fatalf("exit %d %q", code, out.String())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the refused server touched the data directory: %v", err)
	}
}
