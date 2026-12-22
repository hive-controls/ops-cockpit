package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
)

// pairSets is a feature whose two tables are always written together, in one
// transaction, so that a copy that is not one snapshot shows.
func pairSets() []MigrationSet {
	return []MigrationSet{{Owner: "pair", FS: fstest.MapFS{
		"0001_pair.sql": sqlFile(`
			CREATE TABLE pair_a (n INTEGER PRIMARY KEY, pad TEXT NOT NULL) STRICT;
			CREATE TABLE pair_b (n INTEGER PRIMARY KEY, pad TEXT NOT NULL) STRICT;`),
	}}}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// openCopy opens a backup file on its own, read-only, as a restore reader would.
func openCopy(t *testing.T, file string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", fileURL(file, map[string][]string{"mode": {"ro"}}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func count(t *testing.T, db *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestBackupWhileAWriterIsActive: a writer commits pairs of rows (the same n in
// pair_a and pair_b, in one transaction, n counting up from 1) without pause
// while backups are taken. Each copy must open on its own, pass the integrity
// check, and be one snapshot: both tables hold exactly the rows 1..N (a prefix:
// no gap, no row in one table and not in the other, no torn page), with N at
// least what had been committed when the backup began (the write-ahead log was
// read, not only the main file) and at most what the writer had begun to commit
// when it ended. No -wal or -shm lies beside it.
func TestBackupWhileAWriterIsActive(t *testing.T) {
	dir := t.TempDir()
	db := open(t, dir, append(featureSets(), pairSets()...))
	defer db.Close()
	pad := string(make([]byte, 300))
	insert := func(from, to int) {
		tx, err := db.Unguarded().Begin()
		if err != nil {
			t.Fatal(err)
		}
		for n := from; n <= to; n++ {
			for _, table := range []string{"pair_a", "pair_b"} {
				if _, err := tx.Exec("INSERT INTO "+table+" (n, pad) VALUES (?, ?)", n, pad); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	insert(1, 3000) // enough that a copy takes a moment

	// committed is the last n whose Commit returned: a copy holds at least that.
	// begun is the last n the writer has begun to commit: a transaction is seen
	// by a backup as soon as its commit lands in the write-ahead log, before
	// Commit returns, so a copy can hold one pair more than committed, never
	// more than begun.
	var committed, begun atomic.Int64
	committed.Store(3000)
	begun.Store(3000)
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for n := 3001; ; n++ {
			select {
			case <-stop:
				return
			default:
			}
			tx, err := db.Unguarded().Begin()
			if err != nil {
				t.Error(err)
				return
			}
			for _, table := range []string{"pair_a", "pair_b"} {
				if _, err := tx.Exec("INSERT INTO "+table+" (n, pad) VALUES (?, ?)", n, pad); err != nil {
					t.Error(err)
					return
				}
			}
			begun.Store(int64(n))
			if err := tx.Commit(); err != nil {
				t.Error(err)
				return
			}
			committed.Store(int64(n))
		}
	}()
	defer func() { close(stop); <-stopped }()

	out := t.TempDir()
	start := committed.Load()
	for i := 0; i < 6; i++ {
		dest := filepath.Join(out, "backup-"+string(rune('a'+i))+".db")
		before := committed.Load()
		v, err := Backup(context.Background(), dir, dest)
		after := begun.Load()
		if err != nil {
			t.Fatal(err)
		}
		if v[StoreOwner] != 1 || v["alpha"] != 3 || v["beta"] != 1 || v["pair"] != 1 {
			t.Fatalf("schema versions of the copy %v", v)
		}
		c := openCopy(t, dest)
		if got := count(t, c, "SELECT count(*) FROM pragma_integrity_check WHERE integrity_check <> 'ok'"); got != 0 {
			t.Fatalf("copy %d fails the integrity check", i)
		}
		a, b := count(t, c, "SELECT count(*) FROM pair_a"), count(t, c, "SELECT count(*) FROM pair_b")
		maxA, maxB := count(t, c, "SELECT max(n) FROM pair_a"), count(t, c, "SELECT max(n) FROM pair_b")
		if a != b || maxA != maxB || maxA != a {
			t.Fatalf("copy %d is not a prefix: pair_a has %d rows up to %d, pair_b %d rows up to %d", i, a, maxA, b, maxB)
		}
		if int64(a) < before || int64(a) > after {
			t.Fatalf("copy %d holds %d pairs; %d were committed when it began and %d begun when it ended", i, a, before, after)
		}
		for _, side := range []string{"-wal", "-shm", "-journal"} {
			if _, err := os.Stat(dest + side); err == nil {
				t.Fatalf("copy %d has a %s file beside it", i, side)
			}
		}
	}
	if committed.Load() == start {
		t.Fatal("the writer committed nothing while the backups ran: the test did not overlap them")
	}
	if got := len(names(t, out)); got != 6 {
		t.Fatalf("the destination directory holds %v, want the six backups only", names(t, out))
	}

	// The copy is a database a server can start on: Open (as the server does)
	// brings it up to date and finds every row.
	dir2 := t.TempDir()
	b, err := os.ReadFile(filepath.Join(out, "backup-a.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, FileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	db2 := open(t, dir2, append(featureSets(), pairSets()...))
	defer db2.Close()
	if n := scalar(t, db2, "SELECT count(*) FROM pair_a"); n < 3000 {
		t.Fatalf("restored copy holds %d pairs, want at least the 3000 seeded", n)
	}
}

func TestBackupRefusesAnExistingDestination(t *testing.T) {
	dir := t.TempDir()
	open(t, dir, featureSets()).Close()
	out := t.TempDir()

	file := filepath.Join(out, "b.db")
	if err := os.WriteFile(file, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Backup(context.Background(), dir, file); !errors.Is(err, ErrBackupExists) {
		t.Fatalf("an existing file: %v", err)
	}
	if b, _ := os.ReadFile(file); string(b) != "precious" {
		t.Fatalf("the existing file was changed: %q", b)
	}
	sub := filepath.Join(out, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Backup(context.Background(), dir, sub); !errors.Is(err, ErrBackupExists) {
		t.Fatalf("an existing directory: %v", err)
	}
	if got := names(t, out); len(got) != 2 {
		t.Fatalf("the destination directory holds %v: a refusal leaves nothing", got)
	}
}

// TestPublishNeverReplaces: the destination that appears while the copy is
// made (the check before it is not the last word) is not replaced.
func TestPublishNeverReplaces(t *testing.T) {
	out := t.TempDir()
	tmp, dest := filepath.Join(out, "tmp"), filepath.Join(out, "dest")
	for name, body := range map[string]string{tmp: "new", dest: "old"} {
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := publish(tmp, dest); !errors.Is(err, ErrBackupExists) {
		t.Fatalf("publish over an existing file: %v", err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "old" {
		t.Fatalf("the destination was replaced: %q", b)
	}
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	if err := publish(tmp, dest); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "new" {
		t.Fatalf("published %q", b)
	}
	if _, err := os.Stat(tmp); err == nil {
		t.Fatal("the temporary name is still there")
	}
}

func TestBackupWithoutADatabaseCreatesNothing(t *testing.T) {
	out := t.TempDir()
	dest := filepath.Join(out, "b.db")

	missing := filepath.Join(t.TempDir(), "no-such-dir")
	if _, err := Backup(context.Background(), missing, dest); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("missing data directory: %v", err)
	}
	if _, err := os.Stat(missing); err == nil {
		t.Fatal("the data directory was created")
	}

	empty := t.TempDir()
	if _, err := Backup(context.Background(), empty, dest); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("data directory without a database: %v", err)
	}
	// A zero-byte file is what an interrupted create leaves, not a database.
	if err := os.WriteFile(filepath.Join(empty, FileName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Backup(context.Background(), empty, dest); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("zero-byte database file: %v", err)
	}
	if got := names(t, empty); len(got) != 1 {
		t.Fatalf("the data directory holds %v: nothing may be added", got)
	}
	if got := names(t, out); len(got) != 0 {
		t.Fatalf("the destination directory holds %v", got)
	}
}

func TestBackupToAMissingDirectoryCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	open(t, dir, featureSets()).Close()
	before := names(t, dir)
	base := t.TempDir()
	dest := filepath.Join(base, "no-such-dir", "b.db")
	if _, err := Backup(context.Background(), dir, dest); !errors.Is(err, ErrBackupDir) {
		t.Fatalf("missing destination directory: %v", err)
	}
	if got := names(t, base); len(got) != 0 {
		t.Fatalf("the base directory holds %v", got)
	}
	// And the data directory is as it was: Backup adds no file to it.
	if got := names(t, dir); len(got) != len(before) {
		t.Fatalf("the data directory held %v and now holds %v", before, got)
	}
}

// TestBackupThatFailsLeavesNothing: a copy that cannot be made (here the
// file is not a database; a full disk fails the same statement) leaves
// neither the destination nor a partial file, the temporary one included.
func TestBackupThatFailsLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("this is not a SQLite database, just text padding it out to look like one"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if _, err := Backup(context.Background(), dir, filepath.Join(out, "b.db")); err == nil {
		t.Fatal("a file that is not a database was backed up")
	}
	if got := names(t, out); len(got) != 0 {
		t.Fatalf("a failed backup left %v", got)
	}

	good := t.TempDir()
	open(t, good, featureSets()).Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Backup(ctx, good, filepath.Join(out, "b.db")); err == nil {
		t.Fatal("a cancelled backup succeeded")
	}
	if got := names(t, out); len(got) != 0 {
		t.Fatalf("a cancelled backup left %v", got)
	}
}

func TestBackupIsOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode bits do not express Windows access control; the destination directory's ACL applies")
	}
	dir := t.TempDir()
	open(t, dir, featureSets()).Close()
	out := t.TempDir()
	dest := filepath.Join(out, "b.db")
	if _, err := Backup(context.Background(), dir, dest); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("the backup is %v, want 0600", st.Mode().Perm())
	}
}

// TestBackupWhenTheDatabaseIsLocked: a process that holds the database
// exclusively (what no running server does) makes the copy wait for SQLite's
// lock for the busy timeout and then fail with the one busy error, leaving
// nothing behind.
func TestBackupWhenTheDatabaseIsLocked(t *testing.T) {
	dir := t.TempDir()
	open(t, dir, featureSets()).Close()
	file := filepath.Join(dir, FileName)

	holder, err := sql.Open("sqlite", dsn(file))
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	holder.SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA locking_mode = EXCLUSIVE", "CREATE TABLE IF NOT EXISTS held (x)", "INSERT INTO held VALUES (1)"} {
		if _, err := holder.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	old := backupBusyTimeout
	backupBusyTimeout = 150 * time.Millisecond
	defer func() { backupBusyTimeout = old }()
	out := t.TempDir()
	begin := time.Now()
	_, err = Backup(context.Background(), dir, filepath.Join(out, "b.db"))
	if err == nil || !IsBusy(err) {
		t.Fatalf("a locked database: %v, want a busy error", err)
	}
	if took := time.Since(begin); took < 100*time.Millisecond {
		t.Fatalf("gave up after %v: it did not wait on the lock", took)
	}
	if got := names(t, out); len(got) != 0 {
		t.Fatalf("a busy backup left %v", got)
	}
}

// TestBackupConcurrentBackupsDoNotCollide: two backups to the same name: one
// wins, the other is refused, and the winner is a whole database.
func TestBackupConcurrentBackupsDoNotCollide(t *testing.T) {
	dir := t.TempDir()
	open(t, dir, featureSets()).Close()
	out := t.TempDir()
	dest := filepath.Join(out, "b.db")
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = Backup(context.Background(), dir, dest)
		}()
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, ErrBackupExists):
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d backups won, want exactly one: %v", won, errs)
	}
	if got := names(t, out); len(got) != 1 {
		t.Fatalf("the destination directory holds %v", got)
	}
	if n := count(t, openCopy(t, dest), "SELECT count(*) FROM schema_migrations"); n != 5 {
		t.Fatalf("the winner has %d schema rows, want 5", n)
	}
}

// TestBackupRefusesTheDataDirectory: a backup in the data directory, named like
// a key file, would make the next serve refuse (or be taken for the database),
// so the directory is refused whatever the name, and whether the name is free or
// not; a link to the data directory is the same directory.
func TestBackupRefusesTheDataDirectory(t *testing.T) {
	dir := t.TempDir()
	open(t, dir, featureSets()).Close()
	if err := os.WriteFile(filepath.Join(dir, "session-key"), []byte("a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := names(t, dir)
	for _, name := range []string{"token-pepper", "session-key", "ordinary.db", FileName} {
		_, err := Backup(context.Background(), dir, filepath.Join(dir, name))
		if !errors.Is(err, ErrBackupInDataDir) {
			t.Fatalf("a backup to %s in the data directory: %v", name, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "session-key")); string(b) != "a key" {
		t.Fatalf("the key file was changed: %q", b)
	}
	if got := names(t, dir); len(got) != len(before) {
		t.Fatalf("the data directory held %v and now holds %v", before, got)
	}

	// The same directory by another name: a link, and a path with a dot segment.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Logf("no symbolic links here (%v): the link case is not run", err)
	} else if _, err := Backup(context.Background(), dir, filepath.Join(link, "token-pepper")); !errors.Is(err, ErrBackupInDataDir) {
		t.Fatalf("a backup through a link to the data directory: %v", err)
	}
	if _, err := Backup(context.Background(), dir, filepath.Join(dir, "sub", "..", "token-pepper")); !errors.Is(err, ErrBackupInDataDir) && !errors.Is(err, ErrBackupDir) {
		t.Fatalf("a backup through a dot segment: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "token-pepper")); err == nil {
		t.Fatal("token-pepper was created")
	}

	// Control: a sibling directory is fine.
	if _, err := Backup(context.Background(), dir, filepath.Join(t.TempDir(), "token-pepper")); err != nil {
		t.Fatalf("a backup elsewhere, whatever its name: %v", err)
	}
}

// TestBackupNeedsHardLinks: where the file system cannot link the finished copy
// into place there is no fallback to a rename (which would replace a file that
// appeared meanwhile): the backup fails, and leaves nothing.
func TestBackupNeedsHardLinks(t *testing.T) {
	dir := t.TempDir()
	open(t, dir, featureSets()).Close()
	out := t.TempDir()
	dest := filepath.Join(out, "b.db")

	old := linkFile
	defer func() { linkFile = old }()
	linkFile = func(tmp, name string) error {
		// A file appears between the check and the move, and linking is not possible.
		if err := os.WriteFile(name, []byte("appeared meanwhile"), 0o600); err != nil {
			t.Error(err)
		}
		return errors.New("operation not supported")
	}
	if _, err := Backup(context.Background(), dir, dest); !errors.Is(err, ErrBackupNoLinks) {
		t.Fatalf("no hard links: %v", err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "appeared meanwhile" {
		t.Fatalf("the file that appeared was replaced: %q", b)
	}
	if got := names(t, out); len(got) != 1 {
		t.Fatalf("the destination directory holds %v: the temporary file must be gone", got)
	}
}

func TestBackupRefusesANetworkPath(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("UNC paths are Windows paths")
	}
	dir := t.TempDir()
	open(t, dir, featureSets()).Close()
	// The refusal comes before any access to the path: the host does not exist.
	for _, dest := range []string{`\\no-such-host.invalid\share\b.db`, `\\?\` + filepath.Join(t.TempDir(), "b.db")} {
		begin := time.Now()
		if _, err := Backup(context.Background(), dir, dest); !errors.Is(err, ErrBackupNetworkPath) {
			t.Fatalf("%s: %v", dest, err)
		}
		if time.Since(begin) > 2*time.Second {
			t.Fatalf("%s: the path was accessed before it was refused", dest)
		}
	}
}

// TestBackupOfAFileThatIsNotACockpitDatabase: valid SQLite, but not the store's
// (no schema_migrations): refused, and nothing is left.
func TestBackupOfAFileThatIsNotACockpitDatabase(t *testing.T) {
	dir := t.TempDir()
	other, err := sql.Open("sqlite", dsn(filepath.Join(dir, FileName)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec("CREATE TABLE unrelated (x); INSERT INTO unrelated VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	other.Close()
	out := t.TempDir()
	_, err = Backup(context.Background(), dir, filepath.Join(out, "b.db"))
	if err == nil || !strings.Contains(err.Error(), "not a Cockpit database") {
		t.Fatalf("a database that is not Cockpit's: %v", err)
	}
	if got := names(t, out); len(got) != 0 {
		t.Fatalf("left %v", got)
	}
}

// TestBackupReadsWithoutWriting: the source connection is read-only. With a
// database left with an uncheckpointed -wal and no server (what a crash
// leaves), a read-write connection would checkpoint it into the main file when
// it closed: the main file and the log would change. The backup holds every
// committed row, and neither file changes.
func TestBackupReadsWithoutWriting(t *testing.T) {
	src := t.TempDir()
	open(t, src, featureSets()).Close()
	file := filepath.Join(src, FileName)
	live, err := sql.Open("sqlite", dsn(file))
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	live.SetMaxOpenConns(1)
	if _, err := live.Exec("PRAGMA wal_autocheckpoint = 0"); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 50; i++ {
		if _, err := live.Exec("INSERT INTO alpha_items (id, label) VALUES (?, 'row')", i); err != nil {
			t.Fatal(err)
		}
	}
	// What a crashed server leaves: the database and its log, no -shm, no process.
	dir := t.TempDir()
	for _, suffix := range []string{"", "-wal"} {
		b, err := os.ReadFile(file + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if suffix == "-wal" && len(b) == 0 {
			t.Fatal("the test has no log to leave")
		}
		if err := os.WriteFile(filepath.Join(dir, FileName+suffix), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func() (string, string) {
		db, _ := os.ReadFile(filepath.Join(dir, FileName))
		wal, _ := os.ReadFile(filepath.Join(dir, FileName+"-wal"))
		return string(db), string(wal)
	}
	db0, wal0 := read()

	out := t.TempDir()
	dest := filepath.Join(out, "b.db")
	if _, err := Backup(context.Background(), dir, dest); err != nil {
		t.Fatal(err)
	}
	if n := count(t, openCopy(t, dest), "SELECT count(*) FROM alpha_items"); n != 50 {
		t.Fatalf("the backup holds %d rows of the log, want 50", n)
	}
	if db1, wal1 := read(); db1 != db0 || wal1 != wal0 {
		t.Fatalf("the backup changed the source (database changed: %v, log changed: %v)", db1 != db0, wal1 != wal0)
	}
}

// TestBackupCancelledWhileItCopies: the context ends while the copy is under
// way (here: waiting for a lock another process holds, the one state a test
// can hold still), the command returns at once, not after the busy timeout,
// with an error that is the context's and not "busy", and leaves nothing. The
// temporary file exists by then, so this is the clean-up of an interrupted copy.
func TestBackupCancelledWhileItCopies(t *testing.T) {
	dir := t.TempDir()
	open(t, dir, featureSets()).Close()
	holder, err := sql.Open("sqlite", dsn(filepath.Join(dir, FileName)))
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	holder.SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA locking_mode = EXCLUSIVE", "CREATE TABLE IF NOT EXISTS held (x)", "INSERT INTO held VALUES (1)"} {
		if _, err := holder.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	old := backupBusyTimeout
	backupBusyTimeout = time.Minute
	defer func() { backupBusyTimeout = old }()

	out := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(200*time.Millisecond, cancel)
	begin := time.Now()
	_, err = Backup(ctx, dir, filepath.Join(out, "b.db"))
	if err == nil || ctx.Err() == nil || IsBusy(err) {
		t.Fatalf("a cancelled copy: %v (context error %v)", err, ctx.Err())
	}
	if took := time.Since(begin); took > 20*time.Second {
		t.Fatalf("the copy ran on for %v after it was cancelled", took)
	}
	if got := names(t, out); len(got) != 0 {
		t.Fatalf("a cancelled backup left %v", got)
	}
}
