package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/session"
)

func backupCmd(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), append([]string{"backup"}, args...), noenv, &out, &errb)
	return code, out.String(), errb.String()
}

func listing(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return strings.Join(names, ",")
}

// A data directory with a token (so a pepper), a node and the database the
// server would have.
func seeded(t *testing.T) (dir string, secret string) {
	t.Helper()
	dir = t.TempDir()
	if code, _, errOut := token(t, noenv, "issue", "--machine-id", "m-1", "--data-dir", dir); code != 0 {
		t.Fatalf("issue: %s", errOut)
	}
	seed(t, dir, "m-1", "m-2")
	b, err := os.ReadFile(filepath.Join(dir, session.TokenPepperFile))
	if err != nil {
		t.Fatal(err)
	}
	return dir, strings.TrimSpace(string(b))
}

func TestBackupCommandWritesARestorableCopyAndNamesTheKeys(t *testing.T) {
	dir, pepper := seeded(t)
	files := func() map[string]string { // every file of the data directory and its content
		m := map[string]string{}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			m[e.Name()] = string(b)
		}
		return m
	}
	before := files()
	out := t.TempDir()
	dest := filepath.Join(out, "cockpit.backup")

	code, stdout, stderr := backupCmd(t, dest, "--data-dir", dir)
	if code != 0 || !strings.Contains(stdout, "backed up") || !strings.Contains(stdout, "nodes 1") {
		t.Fatalf("backup %d %q %q", code, stdout, stderr)
	}
	// The keys are named by path, with what each is for, and never printed.
	for _, want := range []string{filepath.Join(dir, session.TokenPepperFile), session.SessionKeyFile, "token revoke --all"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the note does not name %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(stdout+stderr, pepper) {
		t.Fatal("the token pepper was printed")
	}
	// None of the data directory's files changed; the only addition SQLite
	// itself may make beside a database nobody holds open is an empty -wal
	// and -shm.
	after := files()
	for name, content := range before {
		if after[name] != content {
			t.Fatalf("%s changed", name)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok && name != "ops-cockpit.db-wal" && name != "ops-cockpit.db-shm" {
			t.Fatalf("backup added %s", name)
		}
	}
	if got := listing(t, out); got != "cockpit.backup" {
		t.Fatalf("the destination directory holds %s", got)
	}

	// The copy is a database the commands open as they open any: put it in
	// a directory of its own, under the database's name.
	restored := t.TempDir()
	b, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(restored, "ops-cockpit.db"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(stored(t, restored), ","); got != "m-1,m-2" {
		t.Fatalf("restored nodes %q", got)
	}
	if code, list, _ := token(t, noenv, "list", "--data-dir", restored); code != 0 || !strings.Contains(list, "m-1") {
		t.Fatalf("restored tokens %d %q", code, list)
	}
}

func TestBackupCommandNamesAMissingKeyFile(t *testing.T) {
	dir, _ := seeded(t)
	if err := os.Remove(filepath.Join(dir, session.SessionKeyFile)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	_, _, stderr := backupCmd(t, filepath.Join(t.TempDir(), "b"), "--data-dir", dir)
	if !strings.Contains(stderr, "session-key: not in the data directory") {
		t.Fatalf("a missing key file is not said to be missing:\n%s", stderr)
	}
}

func TestBackupCommandNeverOverwrites(t *testing.T) {
	dir, _ := seeded(t)
	dest := filepath.Join(t.TempDir(), "b")
	if err := os.WriteFile(dest, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := backupCmd(t, dest, "--data-dir", dir)
	if code != 1 || out != "" || !strings.Contains(errOut, "already exists") || !strings.Contains(errOut, "never overwrites") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if b, _ := os.ReadFile(dest); string(b) != "precious" {
		t.Fatalf("the file was overwritten: %q", b)
	}
}

// Like every command that opens an existing database: a mistyped data
// directory is an error that names --data-dir, and nothing is created.
func TestBackupCommandNeedsAnExistingDatabase(t *testing.T) {
	out := t.TempDir()
	dest := filepath.Join(out, "b")
	dir := filepath.Join(t.TempDir(), "mistyped")
	code, stdout, errOut := backupCmd(t, dest, "--data-dir", dir)
	if code != 1 || stdout != "" || !strings.Contains(errOut, "no database in the data directory") || !strings.Contains(errOut, "--data-dir") {
		t.Fatalf("%d %q %q", code, stdout, errOut)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the data directory was created: %v", err)
	}
	empty := t.TempDir()
	if code, _, _ := backupCmd(t, dest, "--data-dir", empty); code != 1 || listing(t, empty) != "" {
		t.Fatalf("exit %d, data directory holds %q", code, listing(t, empty))
	}
	if got := listing(t, out); got != "" {
		t.Fatalf("the destination directory holds %q", got)
	}
}

func TestBackupCommandToAMissingDirectory(t *testing.T) {
	dir, _ := seeded(t)
	base := t.TempDir()
	code, _, errOut := backupCmd(t, filepath.Join(base, "missing", "b"), "--data-dir", dir)
	if code != 1 || !strings.Contains(errOut, "does not exist") || listing(t, base) != "" {
		t.Fatalf("%d %q, base holds %q", code, errOut, listing(t, base))
	}
}

func TestBackupCommandIsOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode bits do not express Windows access control; the destination directory's ACL applies")
	}
	dir, _ := seeded(t)
	dest := filepath.Join(t.TempDir(), "b")
	if code, _, errOut := backupCmd(t, dest, "--data-dir", dir); code != 0 {
		t.Fatal(errOut)
	}
	if st, err := os.Stat(dest); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the backup is %v (%v), want 0600", st.Mode().Perm(), err)
	}
}

func TestBackupUsage(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"--data-dir", dir},
		{"a", "b", "--data-dir", dir},
		{"--nope"},
	} {
		if code, _, errOut := backupCmd(t, args...); code != 2 || errOut == "" {
			t.Errorf("%v: exit %d %q, want 2 and a message", args, code, errOut)
		}
	}
	if code, out, _ := backupCmd(t, "help"); code != 0 || !strings.Contains(out, "never overwrites") || !strings.Contains(out, "delete it") || !strings.Contains(out, "sensitive") {
		t.Errorf("help: %d %q", code, out)
	}
	if got := listing(t, dir); got != "" {
		t.Errorf("a usage error created %q", got)
	}
}

// A backup named token-pepper in the data directory would make the next serve
// refuse with a message about the pepper: it is refused, with a message that
// says why, and nothing is created.
func TestBackupCommandRefusesTheDataDirectory(t *testing.T) {
	dir, _ := seeded(t)
	if err := os.Remove(filepath.Join(dir, session.TokenPepperFile)); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := backupCmd(t, filepath.Join(dir, session.TokenPepperFile), "--data-dir", dir)
	if code != 1 || out != "" || !strings.Contains(errOut, "in the data directory") || !strings.Contains(errOut, "another directory") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, session.TokenPepperFile)); err == nil {
		t.Fatal("token-pepper was created")
	}
}

func TestBackupCommandSaysWhatToDoForANetworkPath(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("UNC paths are Windows paths")
	}
	dir, _ := seeded(t)
	code, out, errOut := backupCmd(t, `\\no-such-host.invalid\share\b.db`, "--data-dir", dir)
	if code != 1 || out != "" || !strings.Contains(errOut, "local directory and copy the file from there") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
}
