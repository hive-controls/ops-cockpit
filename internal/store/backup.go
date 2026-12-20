package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Backup writes a consistent copy of the data directory's database to dest and
// may run while the server runs.
//
// # Mechanism
//
// The copy is made with SQLite's VACUUM INTO on a read-only connection of its
// own. In WAL mode a reader neither blocks a writer nor is blocked by one: the
// statement runs in one read transaction, so the copy is the database exactly
// as of one commit (a prefix of what the writers committed, never a torn row),
// and the server keeps writing meanwhile. It takes no part in the server's
// write gate (a gate covers one process, and Backup writes nothing to the
// database): the server's write budget (WriteTimeout) is not spent on it. The
// price is on the disk and not on the writers: while the statement runs the
// write-ahead log cannot be checkpointed past its snapshot, so the log grows by
// what the server writes in that time, and the file keeps that size (SQLite
// reuses it, it does not shrink it) until the server's clean shutdown. The copy is compacted (free pages are
// not carried over) and is a rollback-journal database: complete in one file,
// with no -wal or -shm. Copying the file itself would be neither
// consistent nor complete (committed pages may still be in the -wal).
//
// Backup never migrates the database it reads, never creates a data directory
// or database, changes no data and never needs the migration sets of the
// binary: it copies whatever schema version the database is at, so a newer
// database is copied by an older binary as it is. It does touch the files
// beside the database as any reader of a WAL database does: with a server
// running the reader writes to the -shm file; with none, SQLite creates an
// empty -wal and -shm that stay until a read-write connection next closes.
//
// # Busy
//
// The connection waits on SQLite's lock for at most BusyTimeout (10 s, the
// timeout every connection of the store has) and then fails with an error for
// which IsBusy is true: nothing is left behind. In WAL mode that wait is
// only needed when another process holds the database exclusively (for
// example one that opened it in exclusive locking mode, or that is recovering
// the log), which does not happen while a server is up.
//
// # The file
//
// The copy is written to a temporary file in dest's directory (created
// owner-only on Unix, with the directory's access rules on Windows), checked
// (it opens, PRAGMA integrity_check says ok, and it holds the store's
// schema_migrations table), flushed to disk and then hard-linked to dest, which
// is never overwritten: when dest exists, or appears while the copy is made,
// Backup returns ErrBackupExists and changes nothing. A file system without hard
// links is ErrBackupNoLinks: there is no way to move the file into place
// without the risk of replacing one, so there is no fallback. Any failure the
// process survives, a full disk included, removes the temporary file, so
// nothing that looks like a backup is left. A killed process cannot clean up:
// it leaves ".<name>.partial-*" (and a -journal) in dest's directory, which is
// not a backup and is deleted by hand. A missing data directory or database is
// ErrNoDatabase, a missing directory for dest ErrBackupDir, a dest in the data
// directory ErrBackupInDataDir and, on Windows, a network (UNC) dest
// ErrBackupNetworkPath, each with nothing created.
//
// It returns the schema versions of the copy, by owner.
func Backup(ctx context.Context, dataDir, dest string) (map[string]int, error) {
	if dataDir == "" {
		return nil, errors.New("store: empty data directory")
	}
	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("data directory: %w", err)
	}
	file := filepath.Join(dataDir, FileName)
	if has, err := hasDatabase(file); err != nil {
		return nil, fmt.Errorf("database file: %w", err)
	} else if !has {
		return nil, ErrNoDatabase
	}
	if dest == "" {
		return nil, errors.New("store: empty backup destination")
	}
	if dest, err = filepath.Abs(dest); err != nil {
		return nil, fmt.Errorf("backup destination: %w", err)
	}
	if strings.HasPrefix(filepath.VolumeName(dest), `\\`) {
		return nil, fmt.Errorf("%w: %s", ErrBackupNetworkPath, dest)
	}
	if err := checkDestination(dataDir, dest); err != nil {
		return nil, err
	}

	// A new, empty, owner-only file: VACUUM INTO accepts an empty file and
	// fills it, so the copy never has wider permissions than the file made here.
	tmp, err := os.CreateTemp(filepath.Dir(dest), "."+filepath.Base(dest)+".partial-*")
	if err != nil {
		return nil, fmt.Errorf("create the temporary backup file: %w", err)
	}
	tmpName := tmp.Name()
	done := false
	defer func() {
		if !done {
			removeDatabaseFiles(tmpName)
		}
	}()
	if err := tmp.Close(); err != nil {
		return nil, err
	}

	if err := vacuumInto(ctx, file, tmpName); err != nil {
		return nil, err
	}
	v, err := verifyCopy(ctx, tmpName)
	if err != nil {
		return nil, err
	}
	if err := syncFile(tmpName); err != nil {
		return nil, fmt.Errorf("flush the backup to disk: %w", err)
	}
	if err := publish(tmpName, dest); err != nil {
		return nil, err
	}
	done = true
	syncDir(filepath.Dir(dest))
	return v, nil
}

// ErrBackupExists is returned by Backup when the destination already exists
// (a file, a directory, a link). Nothing was written.
var ErrBackupExists = errors.New("backup destination already exists")

// ErrBackupDir is returned by Backup when the destination's directory does not
// exist or is not a directory. Nothing was created.
var ErrBackupDir = errors.New("backup destination's directory is not an existing directory")

// ErrBackupInDataDir is returned by Backup when the destination is in the data
// directory (the directory itself, or one that resolves to it through a link):
// a backup named like a key file or the database there would be taken for one.
// Nothing was created.
var ErrBackupInDataDir = errors.New("backup destination is in the data directory")

// ErrBackupNoLinks is returned by Backup when the file system of the
// destination does not hard-link the finished copy into place (the only way to
// do it without risking an overwrite). Nothing was left behind.
var ErrBackupNoLinks = errors.New("backup destination's file system cannot hard-link the finished file into place")

// ErrBackupNetworkPath is returned by Backup, on Windows, for a destination
// that is a network (UNC) or extended-length path: SQLite cannot open the copy
// there to check it. Nothing was created.
var ErrBackupNetworkPath = errors.New("backup destination is a network or extended-length path")

// linkFile makes the finished copy appear under its name (a variable so a test
// can make it fail).
var linkFile = os.Link

// backupBusyTimeout is how long the backup's connection waits on SQLite's
// lock: the store's busy timeout (a variable so a test can shorten it).
var backupBusyTimeout = BusyTimeout

func checkDestination(dataDir, dest string) error {
	dir := filepath.Dir(dest)
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("%w: %s", ErrBackupDir, dir)
	}
	// SameFile follows links and ignores case and short names, as the file
	// system does: it is the directory itself that is compared.
	if data, err := os.Stat(dataDir); err == nil && os.SameFile(st, data) {
		return fmt.Errorf("%w: %s", ErrBackupInDataDir, dir)
	}
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("%w: %s", ErrBackupExists, dest)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("backup destination: %w", err)
	}
	return nil
}

// vacuumInto copies the database at file into the empty file out, in one read
// transaction of a read-only connection.
func vacuumInto(ctx context.Context, file, out string) error {
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", busyPragma(backupBusyTimeout))
	db, err := sql.Open("sqlite", fileURL(file, q))
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", out); err != nil {
		return fmt.Errorf("copy the database: %w", err)
	}
	return nil
}

// verifyCopy opens the finished copy on its own and refuses one that does not
// pass SQLite's integrity check or is not a store database, and returns its
// schema versions.
func verifyCopy(ctx context.Context, file string) (map[string]int, error) {
	q := url.Values{}
	q.Set("mode", "ro")
	db, err := sql.Open("sqlite", fileURL(file, q))
	if err != nil {
		return nil, fmt.Errorf("open the copy: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	rows, err := db.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return nil, fmt.Errorf("check the copy: %w", err)
	}
	var problems []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("check the copy: %w", err)
		}
		if line != "ok" {
			problems = append(problems, line)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("check the copy: %w", err)
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("the copy failed SQLite's integrity check: %s", strings.Join(problems, "; "))
	}
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'").Scan(&n); err != nil {
		return nil, fmt.Errorf("check the copy: %w", err)
	}
	if n == 0 {
		return nil, errors.New("the database has no schema_migrations table: it is not a Cockpit database")
	}
	v, err := versions(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("read the copy's schema versions: %w", err)
	}
	return v, nil
}

// publish makes tmp the file dest without ever replacing an existing dest: a
// hard link fails when dest exists. Where it fails for any other reason there
// is no fallback, because a rename replaces an existing file on every platform
// and a file that appeared since the check would be lost; the caller removes
// tmp.
func publish(tmp, dest string) error {
	err := linkFile(tmp, dest)
	switch {
	case err == nil:
		_ = os.Remove(tmp)
		return nil
	case errors.Is(err, fs.ErrExist):
		return fmt.Errorf("%w: %s", ErrBackupExists, dest)
	}
	return fmt.Errorf("%w: %v", ErrBackupNoLinks, err)
}

// removeDatabaseFiles removes a database file and any journal, log or shared
// memory file SQLite made next to it.
func removeDatabaseFiles(name string) {
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		_ = os.Remove(name + suffix)
	}
}

func syncFile(name string) error {
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	serr := f.Sync()
	if cerr := f.Close(); serr == nil {
		serr = cerr
	}
	return serr
}

// syncDir flushes the directory entry of the new file where the platform lets
// a directory be flushed; it is best effort (Windows does not).
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}
