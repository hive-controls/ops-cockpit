package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// liveRun is a real Run on a data directory, on a free loopback port.
type liveRun struct {
	t      *testing.T
	base   string
	cancel context.CancelFunc
	ended  chan struct{} // closed once Run has returned
	err    error         // what it returned, valid after ended is closed
}

func startRun(t *testing.T, dir, read string) *liveRun {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	cfg := config.Config{
		Listen: addr, DataDir: dir, Mode: cockpitapi.MetaModeFleet, ReadToken: config.Secret(read), PublicOrigin: "http://" + addr,
		SessionIdleTimeout: config.DefaultSessionIdleTimeout, SessionMaxLifetime: config.DefaultSessionMaxLifetime,
		Sources: map[string]string{"READ_TOKEN": config.SourceEnvironment},
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	s := &liveRun{t: t, base: "http://" + addr, cancel: cancel, ended: make(chan struct{})}
	go func() { s.err = Run(ctx, cfg, quiet, "test"); close(s.ended) }()
	t.Cleanup(func() { s.stop() })
	return s
}

// ready waits until the server answers, or fails with what Run returned.
func (s *liveRun) ready() {
	s.t.Helper()
	client := &http.Client{Timeout: 3 * time.Second}
	deadline := time.Now().Add(15 * time.Second)
	for {
		select {
		case <-s.ended:
			s.t.Fatalf("the server stopped: %v", s.err)
		default:
		}
		if resp, err := client.Get(s.base + "/healthz"); err == nil {
			resp.Body.Close()
			return
		}
		if time.Now().After(deadline) {
			s.t.Fatal("the server did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// refuses returns the error Run ended with, and fails when it keeps serving.
func (s *liveRun) refuses() error {
	s.t.Helper()
	select {
	case <-s.ended:
		if s.err == nil {
			s.t.Fatal("the server stopped without an error")
		}
		return s.err
	case <-time.After(15 * time.Second):
		s.t.Fatal("the server neither started nor refused")
		return nil
	}
}

func (s *liveRun) stop() {
	s.cancel()
	select {
	case <-s.ended:
	case <-time.After(15 * time.Second):
		s.t.Error("Run did not return after its context ended")
	}
}

func (s *liveRun) call(method, path, bearer string, body []byte) (int, string) {
	s.t.Helper()
	req, err := http.NewRequest(method, s.base+path, strings.NewReader(string(body)))
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// push writes a node, a memory entry and a bus message as machine.
func (s *liveRun) push(machine, bearer string) {
	s.t.Helper()
	for _, c := range []struct {
		path string
		body any
	}{
		{cockpitapi.RouteFleetNodes, cockpitapi.NodePushRequest{Label: "restore-node", Inventory: cockpitapi.NodeInventory{Version: 1, MachineID: machine,
			OpskitVersion: "v0.1.0", Commit: "abc1234", OS: "linux", Arch: "amd64", CollectedAt: "2026-03-04T05:06:00Z"}}},
		{cockpitapi.RouteMemory, []cockpitapi.MemoryPushEntry{{ID: "restore-entry", OriginID: "restore-entry", TopType: "memory", Subtype: "decision",
			Action: "decision", Summary: "restore marker entry", Narrative: "kept across a restore", ContentHash: "h-restore", CreatedAt: "2026-05-30T10:00:00Z", MachineID: machine}}},
		{cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{{ID: "restore-msg", FromProject: "sender", ToProject: "arena", MachineID: machine,
			Kind: "note", Subject: "restore marker message", Body: "kept across a restore", CreatedAt: "2026-12-14T10:00:00Z"}}},
	} {
		if code, body := s.call("POST", c.path, bearer, mustMarshal(s.t, c.body)); code/100 != 2 {
			s.t.Fatalf("push to %s: %d %s", c.path, code, body)
		}
	}
}

// served asserts the three rows push wrote are served, to the read token.
func (s *liveRun) served(read string) {
	s.t.Helper()
	for path, want := range map[string]string{
		cockpitapi.RouteFleetNodes + "/m-restore":   "m-restore",
		cockpitapi.RouteMemory + "/restore-entry":   "restore marker entry",
		cockpitapi.RouteBusMessages:                 "restore marker message",
		cockpitapi.RouteMemorySearch + "?q=restore": "restore-entry",
	} {
		if code, body := s.call("GET", path, read, nil); code != 200 || !strings.Contains(body, want) {
			s.t.Fatalf("GET %s: %d %s, want it to hold %q", path, code, body, want)
		}
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// backedUp starts a server, gives a machine a token, has it push a node, a
// memory entry and a bus message, and backs the database up WHILE THE SERVER
// RUNS. It returns the data directory, the backup file, the machine's token and
// the read token the servers use.
func backedUp(t *testing.T) (dir, backup, machineToken, read string) {
	t.Helper()
	dir = t.TempDir()
	read = secret(t)
	s := startRun(t, dir, read)
	s.ready()

	// The token is issued as `token issue` does, against the running server's data.
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := OpenStore(context.Background(), dir, quiet)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := session.OpenTokens(context.Background(), db, dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	_, machineToken, err = tokens.Issue(context.Background(), "m-restore")
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}
	s.push("m-restore", machineToken)
	s.served(read)

	backup = filepath.Join(t.TempDir(), "cockpit.backup")
	if _, err := store.Backup(context.Background(), dir, backup); err != nil {
		t.Fatalf("backup of a running server: %v", err)
	}
	return dir, backup, machineToken, read
}

// TestRestoreFromABackupWithItsKeys: a backup taken while the server runs,
// the two key files put beside it in a fresh data directory: the second server
// serves the rows and still accepts the first server's machine token.
func TestRestoreFromABackupWithItsKeys(t *testing.T) {
	dir, backup, machineToken, read := backedUp(t)

	restored := t.TempDir()
	copyFile(t, backup, filepath.Join(restored, store.FileName))
	copyFile(t, filepath.Join(dir, session.TokenPepperFile), filepath.Join(restored, session.TokenPepperFile))
	copyFile(t, filepath.Join(dir, session.SessionKeyFile), filepath.Join(restored, session.SessionKeyFile))

	s := startRun(t, restored, read)
	s.ready()
	s.served(read)
	// The machine token of the first server verifies on the second: it writes.
	s.push("m-restore", machineToken)
	if code, _ := s.call("POST", cockpitapi.RouteFleetNodes, machineToken[:len(machineToken)-1]+"x", nil); code != http.StatusUnauthorized {
		t.Fatalf("a token that was never issued: %d, want 401", code)
	}
}

// TestRestoreWithoutTheKeys is the documented behaviour of a database restored
// without its token pepper: the server refuses to start (it never generates a
// new pepper over a database that records one, so no token is silently
// unverifiable) and names the recovery; after `token revoke --all` it starts,
// the data is served, the old token is refused, and a new token works.
func TestRestoreWithoutTheKeys(t *testing.T) {
	_, backup, machineToken, read := backedUp(t)

	restored := t.TempDir()
	copyFile(t, backup, filepath.Join(restored, store.FileName))

	err := startRun(t, restored, read).refuses()
	if !errors.Is(err, session.ErrPepperMissing) || !strings.Contains(err.Error(), session.RecoveryCommand) {
		t.Fatalf("a database restored without its pepper: %v, want ErrPepperMissing naming %q", err, session.RecoveryCommand)
	}
	if _, serr := os.Stat(filepath.Join(restored, session.TokenPepperFile)); serr == nil {
		t.Fatal("a new pepper was generated over a database that records one")
	}

	// The recovery: revoke every token, as `token revoke --all` does.
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := OpenStore(context.Background(), restored, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := session.NewTokenStore(db).RevokeAll(context.Background()); err != nil || n != 1 {
		t.Fatalf("revoke --all: %d, %v", n, err)
	}
	_ = db.Close()

	s := startRun(t, restored, read)
	s.ready()
	s.served(read) // the rows are all there
	if code, _ := s.call("POST", cockpitapi.RouteFleetNodes, machineToken, nil); code != http.StatusUnauthorized {
		t.Fatalf("the old machine token after the recovery: %d, want 401", code)
	}
}

// TestRestoreWithThePepperButNotTheSessionKey: the one key whose loss costs
// nothing but the signed-in browsers. The server starts, serves the rows,
// still accepts the machine token, and has generated a new session key.
func TestRestoreWithThePepperButNotTheSessionKey(t *testing.T) {
	dir, backup, machineToken, read := backedUp(t)
	oldKey, err := os.ReadFile(filepath.Join(dir, session.SessionKeyFile))
	if err != nil {
		t.Fatal(err)
	}

	restored := t.TempDir()
	copyFile(t, backup, filepath.Join(restored, store.FileName))
	copyFile(t, filepath.Join(dir, session.TokenPepperFile), filepath.Join(restored, session.TokenPepperFile))

	s := startRun(t, restored, read)
	s.ready()
	s.served(read)
	s.push("m-restore", machineToken) // the token verifies: the pepper was enough
	newKey, err := os.ReadFile(filepath.Join(restored, session.SessionKeyFile))
	if err != nil || len(newKey) == 0 || string(newKey) == string(oldKey) {
		t.Fatalf("no new session key was generated (read %v)", err)
	}
}
