package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/hive-controls/ops-cockpit/internal/testproc"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func scalar(t *testing.T, db *DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func sqlFile(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

// featureSets are two features that each start at their own 0001, as two
// lanes would.
func featureSets() []MigrationSet {
	return []MigrationSet{
		{Owner: "alpha", FS: fstest.MapFS{
			"0001_items.sql": sqlFile("CREATE TABLE alpha_items (id INTEGER PRIMARY KEY) STRICT;"),
			"0002_label.sql": sqlFile("ALTER TABLE alpha_items ADD COLUMN label TEXT;"),
			"0003_index.sql": sqlFile("CREATE INDEX alpha_items_label ON alpha_items(label);"),
		}},
		{Owner: "beta", FS: fstest.MapFS{
			"0001_things.sql": sqlFile("CREATE TABLE beta_things (id INTEGER PRIMARY KEY) STRICT;"),
		}},
	}
}

func open(t *testing.T, dir string, sets []MigrationSet) *DB {
	t.Helper()
	db, err := Open(context.Background(), dir, sets, quiet())
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func assertAppliedOnce(t *testing.T, db *DB) {
	t.Helper()
	want := map[string]int{StoreOwner: 1, "alpha": 3, "beta": 1}
	for owner, n := range want {
		if got := scalar(t, db, "SELECT count(*) FROM schema_migrations WHERE owner = ?", owner); got != n {
			t.Errorf("%s: %d ledger rows, want %d", owner, got, n)
		}
	}
	if got := scalar(t, db, "SELECT count(*) FROM schema_migrations"); got != 5 {
		t.Errorf("%d ledger rows in total, want 5", got)
	}
}

func TestOpenAppliesEachSetOnceAndIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	db := open(t, dir, featureSets())
	assertAppliedOnce(t, db)
	v, err := Versions(context.Background(), db)
	if err != nil || v["alpha"] != 3 || v["beta"] != 1 || v[StoreOwner] != 1 {
		t.Fatalf("versions %v err %v", v, err)
	}
	_ = db.Close()

	db = open(t, dir, featureSets()) // restart
	defer db.Close()
	assertAppliedOnce(t, db)
}

func TestNoFeaturesOnlyBookkeeping(t *testing.T) {
	db := open(t, t.TempDir(), nil)
	defer db.Close()
	if n := scalar(t, db, "SELECT count(*) FROM sqlite_master WHERE type = 'table'"); n != 1 {
		t.Fatalf("%d tables, want only schema_migrations", n)
	}
}

func TestPragmas(t *testing.T) {
	db := open(t, t.TempDir(), nil)
	defer db.Close()
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q (%v)", mode, err)
	}
	if n := scalar(t, db, "PRAGMA foreign_keys"); n != 1 {
		t.Fatalf("foreign_keys = %d", n)
	}
	if n := scalar(t, db, "PRAGMA busy_timeout"); n != 10000 {
		t.Fatalf("busy_timeout = %d", n)
	}
}

// TestRefusesNewerSchema is the negative control for downgrades, per owner.
func TestRefusesNewerSchema(t *testing.T) {
	dir := t.TempDir()
	db := open(t, dir, featureSets())
	if _, err := db.Unguarded().Exec("INSERT INTO schema_migrations VALUES ('beta', 2, 'future', 'x')"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	_, err := Open(context.Background(), dir, featureSets(), quiet())
	if !errors.Is(err, ErrSchemaTooNew) || !strings.Contains(err.Error(), `"beta" is at version 2`) {
		t.Fatalf("err = %v", err)
	}
}

func TestRefusesUnknownOwner(t *testing.T) {
	dir := t.TempDir()
	_ = open(t, dir, featureSets()).Close()
	_, err := Open(context.Background(), dir, featureSets()[:1], quiet()) // a binary without "beta"
	if !errors.Is(err, ErrSchemaTooNew) || !strings.Contains(err.Error(), `"beta"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestFailedMigrationLeavesNoTrace(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	broken := []MigrationSet{{Owner: "alpha", FS: fstest.MapFS{
		"0001_items.sql":  sqlFile("CREATE TABLE alpha_items (id INTEGER PRIMARY KEY) STRICT;"),
		"0002_broken.sql": sqlFile("CREATE TABLE alpha_half (id INTEGER); THIS IS NOT SQL;"),
	}}}
	if _, err := Open(ctx, dir, broken, quiet()); err == nil {
		t.Fatal("broken migration applied")
	}
	db := open(t, dir, featureSets()) // the good alpha set continues from version 1
	defer db.Close()
	if n := scalar(t, db, "SELECT count(*) FROM sqlite_master WHERE name = 'alpha_half'"); n != 0 {
		t.Fatal("partial migration left a table behind")
	}
	assertAppliedOnce(t, db)
}

func TestMigrationSetRefusals(t *testing.T) {
	one := sqlFile("SELECT 1;")
	cases := map[string][]MigrationSet{
		"gap":            {{Owner: "a", FS: fstest.MapFS{"0001_a.sql": one, "0003_c.sql": one}}},
		"duplicate":      {{Owner: "a", FS: fstest.MapFS{"0001_a.sql": one, "0001_b.sql": one}}},
		"bad file name":  {{Owner: "a", FS: fstest.MapFS{"0001_a.sql": one, "2_b.sql": one}}},
		"not from 1":     {{Owner: "a", FS: fstest.MapFS{"0002_b.sql": one}}},
		"stray file":     {{Owner: "a", FS: fstest.MapFS{"0001_a.sql": one, "README.md": one}}},
		"owner twice":    {{Owner: "a"}, {Owner: "a"}},
		"reserved owner": {{Owner: StoreOwner}},
		"bad owner name": {{Owner: "Bus"}},
		"empty owner":    {{Owner: ""}},
	}
	for name, sets := range cases {
		all := append([]MigrationSet{{Owner: StoreOwner, FS: ownFS()}}, sets...)
		if _, err := loadSets(all); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestConcurrentOpen: many openers on one data directory apply every
// migration exactly once.
func TestConcurrentOpen(t *testing.T) {
	dir := t.TempDir()
	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			db, err := Open(context.Background(), dir, featureSets(), quiet())
			if err == nil {
				err = db.Close()
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	db := open(t, dir, featureSets())
	defer db.Close()
	assertAppliedOnce(t, db)
}

const helperEnv = "OPS_COCKPIT_STORE_HELPER_DIR"

// TestHelperProcess is not a test: TestConcurrentOpenAcrossProcesses runs
// the test binary with it to open the store from another process.
func TestHelperProcess(t *testing.T) {
	dir := os.Getenv(helperEnv)
	if dir == "" {
		t.Skip("helper process only")
	}
	for i := 0; i < 5; i++ {
		db, err := Open(context.Background(), dir, featureSets(), quiet())
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(3)
		}
		_ = db.Close()
	}
}

func TestConcurrentOpenAcrossProcesses(t *testing.T) {
	dir := t.TempDir()
	var cmds []*exec.Cmd
	for i := 0; i < 3; i++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$", "-test.count=1")
		cmd.Env = append(os.Environ(), helperEnv+"="+dir)
		testproc.Start(t, cmd)
		cmds = append(cmds, cmd)
	}
	db, err := Open(context.Background(), dir, featureSets(), quiet()) // and this process too
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	for _, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Fatalf("helper process: %v", err)
		}
	}
	db = open(t, dir, featureSets())
	defer db.Close()
	assertAppliedOnce(t, db)
}

func TestOwnerOnlyPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode bits do not apply on Windows; Open changes nothing there")
	}
	dir := filepath.Join(t.TempDir(), "data")
	_ = open(t, dir, featureSets()).Close()
	file := filepath.Join(dir, FileName)

	// Loosen everything, as a careless restore or umask might.
	for p, mode := range map[string]os.FileMode{dir: 0o755, file: 0o644, file + "-wal": 0o666, file + "-shm": 0o644} {
		if err := os.WriteFile(p, nil, 0o600); err != nil && p != dir && p != file {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	var log strings.Builder
	db, err := Open(context.Background(), dir, nil, slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for p, want := range map[string]os.FileMode{dir: 0o700, file: 0o600, file + "-wal": 0o600, file + "-shm": 0o600} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != want {
			t.Errorf("%s mode %v, want %v", p, st.Mode().Perm(), want)
		}
	}
	if strings.Count(log.String(), "tightened data permissions") != 1 {
		t.Fatalf("want exactly one log line: %s", log.String())
	}
}

func TestDSN(t *testing.T) {
	cases := map[string]string{
		"/srv/data/ops-cockpit.db":      "file:///srv/data/ops-cockpit.db?",
		`C:\data\ops-cockpit.db`:        "file:///C:/data/ops-cockpit.db?",
		`\\server\share\ops-cockpit.db`: "file://server/share/ops-cockpit.db?",
	}
	for in, prefix := range cases {
		if runtime.GOOS != "windows" && strings.Contains(in, `\`) {
			continue // backslash paths are Windows-only
		}
		if got := dsn(in); !strings.HasPrefix(got, prefix) || !strings.Contains(got, "_txlock=immediate") {
			t.Errorf("dsn(%q) = %q", in, got)
		}
	}
}

// TestIsBusy reaches a real SQLITE_BUSY (a second writer on a held lock with
// no wait) and checks the one busy test of the server against it, wrapped as
// callers wrap errors, and against errors that are not busy.
func TestIsBusy(t *testing.T) {
	dir := t.TempDir()
	db := open(t, dir, nil)
	defer db.Close()
	holder, err := db.Unguarded().BeginTx(context.Background(), nil) // BEGIN IMMEDIATE: holds the write lock
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(1)")
	q.Set("_txlock", "immediate")
	file := filepath.ToSlash(filepath.Join(dir, FileName))
	other, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(file, "/"), RawQuery: q.Encode()}).String())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	_, err = other.BeginTx(context.Background(), nil)
	if err == nil {
		t.Fatal("a second writer got the lock")
	}
	if !IsBusy(err) || !IsBusy(fmt.Errorf("write: %w", err)) {
		t.Fatalf("a real SQLITE_BUSY is not busy: %v", err)
	}
	for _, e := range []error{nil, errors.New("database is locked"), sql.ErrNoRows, context.DeadlineExceeded} {
		if IsBusy(e) {
			t.Errorf("%v reported busy", e)
		}
	}
}

// TestOpenExistingCreatesNothing: a data directory with no database is an
// error that has created no directory and no file; with the database in place
// it opens and migrates like Open.
func TestOpenExistingCreatesNothing(t *testing.T) {
	parent := t.TempDir()
	missing := filepath.Join(parent, "mistyped", "data")
	if _, err := OpenExisting(context.Background(), missing, nil, quiet()); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("missing directory: %v", err)
	}
	if entries, _ := os.ReadDir(parent); len(entries) != 0 {
		t.Fatalf("OpenExisting created %v", entries)
	}
	empty := t.TempDir()
	if _, err := OpenExisting(context.Background(), empty, featureSets(), quiet()); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("empty directory: %v", err)
	}
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Fatalf("OpenExisting created %v in an existing directory", entries)
	}
	// A directory where the file should be is no database either.
	if err := os.Mkdir(filepath.Join(empty, FileName), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenExisting(context.Background(), empty, nil, quiet()); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("directory in place of the file: %v", err)
	}
	// Control: once Open has made the database, OpenExisting opens it.
	dir := t.TempDir()
	open(t, dir, featureSets()).Close()
	db, err := OpenExisting(context.Background(), dir, featureSets(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertAppliedOnce(t, db)
}

// codedError is an error with a SQLite result code, the shape the driver's
// errors have (an interface{ Code() int }).
type codedError struct{ code int }

func (e codedError) Error() string { return fmt.Sprintf("sqlite result %d", e.code) }
func (e codedError) Code() int     { return e.code }

// TestIsBusyByResultCode: SQLITE_BUSY (5) and SQLITE_LOCKED (6) are busy,
// with or without an extended code, wrapped or not; every other code is not.
func TestIsBusyByResultCode(t *testing.T) {
	for code, want := range map[int]bool{
		5: true, 6: true, 5 | 1<<8: true, 5 | 2<<8: true, 6 | 1<<8: true, 5 | 3<<8: true,
		0: false, 1: false, 4: false, 7: false, 8: false, 13: false, 19: false, 19 | 5<<8: false,
	} {
		for _, err := range []error{codedError{code}, fmt.Errorf("write: %w", codedError{code})} {
			if got := IsBusy(err); got != want {
				t.Errorf("IsBusy(code %d, %v) = %v, want %v", code, err, got, want)
			}
		}
	}
}

// TestExistingOnlyConnectionNeverCreatesTheFile: the no-create open uses
// mode=rw, so a database file that goes away between the existence check and
// the connection is an error and no file is made; the same connection without
// it would create one (the control).
func TestExistingOnlyConnectionNeverCreatesTheFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), FileName)
	if !strings.Contains(dsnMode(file, true), "mode=rw") || strings.Contains(dsn(file), "mode=") {
		t.Fatalf("dsn %q, existing-only %q", dsn(file), dsnMode(file, true))
	}
	if db, err := connect(context.Background(), file, true); err == nil {
		db.Close()
		t.Fatal("connected to a file that is not there")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("the existing-only connection created %s: %v", file, err)
	}
	// Control: the ordinary connection creates it.
	db, err := connect(context.Background(), file, false)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("control: the ordinary connection made no file: %v", err)
	}
}

// TestOpenExistingRefusesAZeroByteFile: an empty file is what an interrupted
// create leaves, not a database. OpenExisting says so and neither fills it
// with a schema nor adds a -wal or -shm beside it; Open (the control) does turn
// it into a database.
func TestOpenExistingRefusesAZeroByteFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, FileName)
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenExisting(context.Background(), dir, featureSets(), quiet()); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("zero-byte file: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	fi, err := os.Stat(file)
	if len(entries) != 1 || err != nil || fi.Size() != 0 {
		t.Fatalf("the zero-byte file was changed: %v, size %d, err %v", entries, fi.Size(), err)
	}
	// Control: Open makes it a database.
	open(t, dir, featureSets()).Close()
	if fi, _ := os.Stat(file); fi.Size() == 0 {
		t.Fatal("control: Open left the file empty")
	}
	// A zero-byte main file with a log still to be checkpointed is a database.
	if has, err := hasDatabase(file); err != nil || !has {
		t.Fatalf("hasDatabase of a real database: %v %v", has, err)
	}
	empty := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(empty+"-wal", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if has, _ := hasDatabase(empty); !has {
		t.Fatal("an empty main file with a non-empty -wal is a database waiting for a checkpoint")
	}
}
