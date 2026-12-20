package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

func secret(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// TestRunWiresContactsToTheNodesLane runs the real server (Run) and shows the
// one line of wiring: a machine that used its per-machine token, and never
// pushed, is a fleet node whose last_seen is that use. Without the wiring the
// machine is unknown and the read answers 404.
func TestRunWiresContactsToTheNodesLane(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	dir := t.TempDir()
	read := secret(t)
	cfg := config.Config{
		Listen: addr, DataDir: dir, Mode: cockpitapi.MetaModeFleet, ReadToken: config.Secret(read),
		PublicOrigin: "http://" + addr, SessionIdleTimeout: config.DefaultSessionIdleTimeout, SessionMaxLifetime: config.DefaultSessionMaxLifetime,
		Sources: map[string]string{"READ_TOKEN": config.SourceEnvironment},
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, quiet, "test") }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("Run did not return after its context ended")
		}
	})

	base := "http://" + addr
	client := &http.Client{Timeout: 5 * time.Second}
	get := func(path, bearer string) (int, string) {
		t.Helper()
		r, _ := http.NewRequest("GET", base+path, nil)
		r.Header.Set("Authorization", "Bearer "+bearer)
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := client.Get(base + "/healthz")
		if err == nil {
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server did not start: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Issue a per-machine token as the admin subcommand does, against the
	// running server's database.
	db, err := OpenStore(context.Background(), dir, quiet)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := session.OpenTokens(context.Background(), db, dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	_, tok, err := tokens.Issue(context.Background(), "wired-machine")
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}

	if code, _ := get("/v1/fleet/nodes/wired-machine", read); code != http.StatusNotFound {
		t.Fatalf("before any use: %d, want 404", code)
	}
	before := time.Now().Add(-time.Second).Truncate(time.Second)
	if code, body := get("/v1/meta", tok); code != 200 {
		t.Fatalf("meta with the machine token: %d %s", code, body)
	}
	code, body := get("/v1/fleet/nodes/wired-machine", read)
	if code != 200 {
		t.Fatalf("after a use: %d %s", code, body)
	}
	var n cockpitapi.Node
	if err := json.Unmarshal([]byte(body), &n); err != nil {
		t.Fatal(err)
	}
	seen, err := time.Parse(time.RFC3339, n.LastSeen)
	if err != nil || seen.Before(before) || seen.After(time.Now().Add(time.Second)) || n.MachineID != "wired-machine" || n.Inventory != nil {
		t.Fatalf("node %s", body)
	}
	if code, body := get("/v1/meta", read); code != 200 || !strings.Contains(body, cockpitapi.CapabilityFleetNodes) {
		t.Fatalf("meta does not advertise %s: %d %s", cockpitapi.CapabilityFleetNodes, code, body)
	}
}
