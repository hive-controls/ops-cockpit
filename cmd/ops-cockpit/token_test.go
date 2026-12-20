package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-cockpit/internal/store"
)

func token(t *testing.T, getenv func(string) string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), append([]string{"token"}, args...), getenv, &out, &errb)
	return code, out.String(), errb.String()
}

func TestTokenIssueListRevoke(t *testing.T) {
	dir := t.TempDir()
	code, out, errOut := token(t, noenv, "issue", "--machine-id", "m-1", "--data-dir", dir)
	if code != 0 {
		t.Fatalf("issue exit %d: %s", code, errOut)
	}
	// stdout is exactly the token and a newline, printed once.
	tok := strings.TrimSuffix(out, "\n")
	if strings.Count(out, "\n") != 1 || !strings.HasPrefix(tok, session.MachineTokenPrefix) || strings.ContainsAny(tok, " \t") {
		t.Fatalf("issue stdout %q", out)
	}
	if strings.Contains(errOut, tok) {
		t.Fatal("token repeated on stderr")
	}
	// Stored as a hash only.
	db, _ := os.ReadFile(filepath.Join(dir, store.FileName))
	wal, _ := os.ReadFile(filepath.Join(dir, store.FileName+"-wal"))
	if bytes.Contains(append(db, wal...), []byte(strings.TrimPrefix(tok, session.MachineTokenPrefix))) {
		t.Fatal("token in the database file")
	}

	code, out, _ = token(t, noenv, "list", "--data-dir", dir)
	if code != 0 || !strings.Contains(out, "m-1") || !strings.Contains(out, "MACHINE_ID") {
		t.Fatalf("list %d %q", code, out)
	}
	if strings.Contains(out, strings.TrimPrefix(tok, session.MachineTokenPrefix)) {
		t.Fatal("list prints the token")
	}
	code, out, _ = token(t, noenv, "list", "--json", "--data-dir", dir)
	var list []session.MachineToken
	if code != 0 || json.Unmarshal([]byte(out), &list) != nil || len(list) != 1 || list[0].Revoked() {
		t.Fatalf("list --json %d %q", code, out)
	}
	if strings.Contains(out, strings.TrimPrefix(tok, session.MachineTokenPrefix)) {
		t.Fatal("list --json prints the token")
	}

	// Flags may follow the id.
	code, out, errOut = token(t, noenv, "revoke", list[0].ID, "--data-dir", dir)
	if code != 0 || !strings.Contains(out, "revoked "+list[0].ID) {
		t.Fatalf("revoke %d %q %q", code, out, errOut)
	}
	code, out, _ = token(t, noenv, "revoke", "--data-dir", dir, list[0].ID)
	if code != 0 || !strings.Contains(out, "already revoked") {
		t.Fatalf("second revoke %d %q", code, out)
	}
	if code, _, _ := token(t, noenv, "revoke", "--data-dir", dir, "mt-unknown"); code != 1 {
		t.Fatalf("unknown id exit %d", code)
	}
	_, out, _ = token(t, noenv, "list", "--json", "--data-dir", dir)
	_ = json.Unmarshal([]byte(out), &list)
	if !list[0].Revoked() {
		t.Fatal("list does not show the revocation")
	}
}

func TestTokenUsageErrors(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		nil,
		{"bogus"},
		{"issue", "--data-dir", dir},
		{"issue", "--machine-id", "has space", "--data-dir", dir},
		{"issue", "--machine-id", "m", "extra", "--data-dir", dir},
		{"list", "extra", "--data-dir", dir},
		{"revoke", "--data-dir", dir},
		{"revoke", "a", "b", "--data-dir", dir},
		{"issue", "--machine-id", "m", "--token-pepper", "x", "--data-dir", dir},
	} {
		if code, _, _ := token(t, noenv, args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

// TestTokenPepperFromEnvIsUnsetAndMustMatch: the pepper arrives by
// environment and is removed after load; without it issue refuses (no
// pepper is generated over the recorded one) and names the recovery, while
// list works.
func TestTokenPepperFromEnvIsUnsetAndMustMatch(t *testing.T) {
	dir := t.TempDir()
	pepper := strings.Repeat("p", 40)
	t.Setenv("OPS_COCKPIT_TOKEN_PEPPER", pepper)
	code, _, errOut := token(t, os.Getenv, "issue", "--machine-id", "m-1", "--data-dir", dir)
	if code != 0 {
		t.Fatalf("issue: %s", errOut)
	}
	if _, set := os.LookupEnv("OPS_COCKPIT_TOKEN_PEPPER"); set {
		t.Fatal("pepper left in the environment")
	}
	if _, err := os.Stat(filepath.Join(dir, session.TokenPepperFile)); !os.IsNotExist(err) {
		t.Fatal("a supplied pepper must not also be generated")
	}
	code, _, errOut = token(t, noenv, "issue", "--machine-id", "m-2", "--data-dir", dir)
	if code != 1 || !strings.Contains(errOut, session.RecoveryCommand) || strings.Contains(errOut, pepper) {
		t.Fatalf("issue without the pepper: %d %q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, session.TokenPepperFile)); !os.IsNotExist(err) {
		t.Fatal("a pepper was generated over the recorded one")
	}
	if code, out, errOut := token(t, noenv, "list", "--data-dir", dir); code != 0 || !strings.Contains(out, "m-1") {
		t.Fatalf("list without the pepper: %d %q %q", code, out, errOut)
	}
}

// TestRevokeAllRecovers: a lost pepper file with an active token is
// recovered by revoke --all, after which issue adopts a new pepper.
func TestRevokeAllRecovers(t *testing.T) {
	dir := t.TempDir()
	if code, _, e := token(t, noenv, "issue", "--machine-id", "m-1", "--data-dir", dir); code != 0 {
		t.Fatal(e)
	}
	if err := os.Remove(filepath.Join(dir, session.TokenPepperFile)); err != nil {
		t.Fatal(err)
	}
	if code, _, e := token(t, noenv, "issue", "--machine-id", "m-2", "--data-dir", dir); code != 1 || !strings.Contains(e, "revoke --all") {
		t.Fatalf("lost pepper: %d %q", code, e)
	}
	if code, _, _ := token(t, noenv, "revoke", "--all", "x", "--data-dir", dir); code != 2 {
		t.Fatal("--all with an id accepted")
	}
	code, out, e := token(t, noenv, "revoke", "--all", "--data-dir", dir)
	if code != 0 || !strings.Contains(out, "revoked 1 token") {
		t.Fatalf("revoke --all: %d %q %q", code, out, e)
	}
	if code, _, e := token(t, noenv, "issue", "--machine-id", "m-2", "--data-dir", dir); code != 0 {
		t.Fatalf("issue after recovery: %q", e)
	}
	_, out, _ = token(t, noenv, "list", "--json", "--data-dir", dir)
	var list []session.MachineToken
	_ = json.Unmarshal([]byte(out), &list)
	if len(list) != 2 || !list[0].Revoked() || list[1].Revoked() {
		t.Fatalf("list after recovery: %s", out)
	}
}

// TestReadingCommandsNeverCreateADatabase: token list, token revoke (one and
// --all) and nodes forget only read or remove what is there. Against a data
// directory with no database they fail with a clear message and leave nothing
// behind: no database, no directory, no pepper file, no -wal or -shm. Control:
// token issue, which has data to write, starts the database.
func TestReadingCommandsNeverCreateADatabase(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
	}{
		{"token list", []string{"token", "list"}},
		{"token list --json", []string{"token", "list", "--json"}},
		{"token revoke", []string{"token", "revoke", "tok_missing"}},
		{"token revoke --all", []string{"token", "revoke", "--all"}},
		{"nodes forget", []string{"nodes", "forget", "m-1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			parent := t.TempDir()
			missing := filepath.Join(parent, "no-such-dir")
			for _, dir := range []string{missing, parent} { // a directory that is not there, and one that is, empty
				var out, errb bytes.Buffer
				code := run(context.Background(), append(append([]string(nil), c.args...), "--data-dir", dir), noenv, &out, &errb)
				if code != 1 || out.Len() != 0 || !strings.Contains(errb.String(), "no database in the data directory") ||
					!strings.Contains(errb.String(), "--data-dir") {
					t.Fatalf("%s in %q: exit %d, stdout %q, stderr %q", c.name, dir, code, out.String(), errb.String())
				}
			}
			if _, err := os.Stat(missing); !os.IsNotExist(err) {
				t.Fatalf("the data directory was created: %v", err)
			}
			if entries, _ := os.ReadDir(parent); len(entries) != 0 {
				names := []string{}
				for _, e := range entries {
					names = append(names, e.Name())
				}
				t.Fatalf("%s left files behind: %v", c.name, names)
			}
		})
	}
	dir := filepath.Join(t.TempDir(), "fresh")
	if code, _, errOut := token(t, noenv, "issue", "--machine-id", "m-1", "--data-dir", dir); code != 0 {
		t.Fatalf("issue on a fresh directory: %d %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, store.FileName)); err != nil {
		t.Fatalf("issue did not start the database: %v", err)
	}
	// And with the database in place the reading commands work.
	if code, out, errOut := token(t, noenv, "list", "--data-dir", dir); code != 0 || !strings.Contains(out, "m-1") {
		t.Fatalf("list: %d %q %q", code, out, errOut)
	}
}

// TestTokenListLeavesAZeroByteFileAlone: an empty ops-cockpit.db is no
// database. token list and token revoke say so and neither migrate it nor
// leave a -wal or -shm; the file stays as it was.
func TestTokenListLeavesAZeroByteFileAlone(t *testing.T) {
	for _, args := range [][]string{{"list"}, {"revoke", "tok_missing"}, {"revoke", "--all"}} {
		dir := t.TempDir()
		file := filepath.Join(dir, store.FileName)
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := token(t, noenv, append(append([]string(nil), args...), "--data-dir", dir)...)
		if code != 1 || out != "" || !strings.Contains(errOut, "no database in the data directory") {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", args, code, out, errOut)
		}
		entries, _ := os.ReadDir(dir)
		if fi, err := os.Stat(file); len(entries) != 1 || err != nil || fi.Size() != 0 {
			t.Fatalf("%v changed the empty file: %d entries, err %v", args, len(entries), err)
		}
	}
}
