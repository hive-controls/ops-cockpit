package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

func (e *env) issue(machineID string) (MachineToken, string) {
	e.t.Helper()
	rec, tok, err := e.tokens.Issue(context.Background(), machineID)
	if err != nil {
		e.t.Fatal(err)
	}
	return rec, tok
}

func (e *env) write(bearer, machineID string) (int, string) {
	e.t.Helper()
	w := e.do(req{method: "POST", path: "/v1/probe/write", bearer: bearer, body: `{"machine_id":"` + machineID + `"}`})
	var out map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out["machine_id"]
}

func TestMachineTokenVerifiesBoundPrincipal(t *testing.T) {
	e := newEnv(t)
	_, tok := e.issue("m-1")
	if !strings.HasPrefix(tok, MachineTokenPrefix) || len(tok) < config.MinSecretLength {
		t.Fatalf("token shape: %d bytes", len(tok))
	}
	if !e.metaFull(req{bearer: tok}) {
		t.Fatal("machine token did not reach the full meta form")
	}
	// Binding rule through a real write route.
	if code, id := e.write(tok, "m-1"); code != 200 || id != "m-1" {
		t.Fatalf("matching id: %d %q", code, id)
	}
	if code, id := e.write(tok, ""); code != 200 || id != "m-1" {
		t.Fatalf("empty id not stamped: %d %q", code, id)
	}
	if code, _ := e.write(tok, "m-2"); code != http.StatusForbidden {
		t.Fatalf("another machine's id: %d, want 403", code)
	}
	// The shared machine token is not bound: body passes through.
	if code, id := e.write(e.mach, "m-2"); code != 200 || id != "m-2" {
		t.Fatalf("shared machine token: %d %q", code, id)
	}
	// Static tier tokens still come first and still work.
	if !e.metaFull(req{bearer: e.read}) {
		t.Fatal("static read token broken")
	}
}

func TestMachineTokenRefusals(t *testing.T) {
	e := newEnv(t)
	rec, tok := e.issue("m-1")
	_, other := e.issue("m-2")
	cases := map[string]string{
		"wrong token with our prefix":     MachineTokenPrefix + randSecret(t),
		"wrong token without prefix":      randSecret(t),
		"our token with one byte changed": tok[:len(tok)-1] + string(rune('A'+(tok[len(tok)-1]+1)%26)),
		"prefix alone":                    MachineTokenPrefix,
	}
	for name, bad := range cases {
		if w := e.do(req{method: "GET", path: cockpitapi.RouteMeta, bearer: bad}); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", name, w.Code)
		} else if strings.Contains(w.Body.String(), bad) {
			t.Errorf("%s: error body echoes the credential", name)
		}
	}
	// Another machine's token cannot write for m-1.
	if code, _ := e.write(other, "m-1"); code != http.StatusForbidden {
		t.Fatalf("another machine's token: %d, want 403", code)
	}
	// Revoked: 401 on the very next request.
	if _, err := e.tokens.Revoke(context.Background(), rec.ID); err != nil {
		t.Fatal(err)
	}
	if w := e.do(req{method: "GET", path: cockpitapi.RouteMeta, bearer: tok}); w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token: %d, want 401", w.Code)
	}
	if code, _ := e.write(other, "m-2"); code != 200 {
		t.Fatalf("revoking one token touched another: %d", code)
	}
	if _, err := e.tokens.Revoke(context.Background(), "mt-nope"); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	for _, id := range []string{"", ".", "..", "has space", "a/b", strings.Repeat("x", 129)} {
		if _, _, err := e.tokens.Issue(context.Background(), id); err == nil {
			t.Errorf("machine_id %q accepted", id)
		}
	}
}

// TestTokenStoredAsHashOnly searches every database file for the token.
func TestTokenStoredAsHashOnly(t *testing.T) {
	e := newEnv(t)
	_, tok := e.issue("m-1")
	e.do(req{method: "GET", path: cockpitapi.RouteMeta, bearer: tok})
	secretPart := strings.TrimPrefix(tok, MachineTokenPrefix)
	var all []byte
	for _, suffix := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(filepath.Join(e.cfg.DataDir, store.FileName+suffix))
		if err == nil {
			all = append(all, b...)
		}
	}
	if len(all) == 0 {
		t.Fatal("read no database bytes")
	}
	if bytes.Contains(all, []byte(secretPart)) || bytes.Contains(all, []byte(tok)) {
		t.Fatal("the token is stored in the database")
	}
	// Positive control: the search does find what is stored.
	if !bytes.Contains(all, []byte("m-1")) {
		t.Fatal("search found not even the machine id; the check is blind")
	}
}

func TestListNeverHoldsASecret(t *testing.T) {
	e := newEnv(t)
	rec, tok := e.issue("m-1")
	e.do(req{method: "GET", path: cockpitapi.RouteMeta, bearer: tok})
	if err := e.tokens.act.flush(context.Background(), e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	list, err := e.tokens.List(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %v %v", list, err)
	}
	got := list[0]
	if got.ID != rec.ID || got.MachineID != "m-1" || got.CreatedAt.IsZero() || got.LastUsedAt.IsZero() || got.Revoked() {
		t.Fatalf("record %+v", got)
	}
	b, _ := json.Marshal(list)
	if bytes.Contains(b, []byte(strings.TrimPrefix(tok, MachineTokenPrefix))) || bytes.Contains(b, []byte("hash")) {
		t.Fatalf("list output holds a secret: %s", b)
	}
}

// TestLastUsedFlushedFromMemory: verifying records the use in memory only;
// the flush writes it, keeping the latest time.
func TestLastUsedFlushedFromMemory(t *testing.T) {
	e := newEnv(t)
	_, tok := e.issue("m-1")
	used := func() time.Time {
		l, _ := e.tokens.List(context.Background())
		return l[0].LastUsedAt
	}
	e.metaFull(req{bearer: tok})
	if !used().IsZero() {
		t.Fatal("verify wrote to the database")
	}
	e.clock.Advance(time.Second)
	e.metaFull(req{bearer: tok})
	if err := e.tokens.act.flush(context.Background(), e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if got := used(); !got.Equal(e.clock.Now().Truncate(time.Millisecond)) {
		t.Fatalf("last used %v, want %v", got, e.clock.Now())
	}
}

// TestRevocationReachesRunningServer revokes through a second database
// handle, as the admin subcommand does, while the server keeps its own.
func TestRevocationReachesRunningServer(t *testing.T) {
	e := newEnv(t)
	_, tok := e.issue("m-1")
	if !e.metaFull(req{bearer: tok}) {
		t.Fatal("token does not work")
	}
	admin := openDB(t, e.cfg.DataDir)
	cli, err := OpenTokens(context.Background(), admin, e.cfg.DataDir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	list, _ := cli.List(context.Background())
	if _, err := cli.Revoke(context.Background(), list[0].ID); err != nil {
		t.Fatal(err)
	}
	if w := e.do(req{method: "GET", path: cockpitapi.RouteMeta, bearer: tok}); w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked through another handle: %d, want 401", w.Code)
	}
	// And a token issued by the other handle works at once.
	_, fresh, err := cli.Issue(context.Background(), "m-3")
	if err != nil {
		t.Fatal(err)
	}
	if !e.metaFull(req{bearer: fresh}) {
		t.Fatal("token issued by another handle not accepted")
	}
}

func TestConcurrentIssueVerifyRevoke(t *testing.T) {
	e := newEnv(t)
	var wg sync.WaitGroup
	errs := make(chan string, 64)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := "m-" + string(rune('a'+i))
			rec, tok, err := e.tokens.Issue(context.Background(), id)
			if err != nil {
				errs <- err.Error()
				return
			}
			for j := 0; j < 5; j++ {
				if code, got := e.write(tok, ""); code != 200 || got != id {
					errs <- "verify before revoke"
				}
			}
			if _, err := e.tokens.Revoke(context.Background(), rec.ID); err != nil {
				errs <- err.Error()
			}
			if code, _ := e.write(tok, ""); code != http.StatusUnauthorized {
				errs <- "verify after revoke"
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestPepperGeneratedOnceAndChecked(t *testing.T) {
	e := newEnv(t)
	path := filepath.Join(e.cfg.DataDir, TokenPepperFile)
	b1, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("pepper not generated: %v", err)
	}
	if runtime.GOOS != "windows" {
		if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
			t.Fatalf("pepper file mode %v", st.Mode().Perm())
		}
	}
	// Reopening reuses the file.
	again, err := OpenTokens(context.Background(), e.db, e.cfg.DataDir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := os.ReadFile(path)
	if !bytes.Equal(b1, b2) || again.source != sourceReused {
		t.Fatal("pepper regenerated")
	}
	// A different pepper is refused while an active token exists...
	rec, _ := e.issue("m-1")
	other := config.Secret(randSecret(t))
	if _, err := OpenTokens(context.Background(), e.db, e.cfg.DataDir, other, config.SourceEnvironment); !errors.Is(err, ErrPepperMismatch) {
		t.Fatalf("other pepper with an active token: %v", err)
	} else if strings.Contains(err.Error(), other.Reveal()) || strings.Contains(err.Error(), strings.TrimSpace(string(b1))) {
		t.Fatal("error reveals a pepper")
	} else if !strings.Contains(err.Error(), RecoveryCommand) {
		t.Fatalf("refusal does not name the recovery: %v", err)
	}
	// ...and accepted once none is active.
	if _, err := e.tokens.Revoke(context.Background(), rec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenTokens(context.Background(), e.db, e.cfg.DataDir, other, config.SourceEnvironment); err != nil {
		t.Fatalf("other pepper with no active token: %v", err)
	}
}

func TestShortGeneratedSecretFileRefused(t *testing.T) {
	dir := t.TempDir()
	db := openDB(t, dir)
	if err := os.WriteFile(filepath.Join(dir, TokenPepperFile), []byte("short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenTokens(context.Background(), db, dir, "", ""); err == nil || strings.Contains(err.Error(), "short\n") {
		t.Fatalf("short pepper file: %v", err)
	}
}
