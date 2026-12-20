// Package store opens the server's single SQLite database and brings its
// schema up to date with a forward-only migration runner.
//
// # Migration sets
//
// Migrations are grouped in sets, one per owner: the store's own set (the
// bookkeeping table, owner "store") and one set per feature, embedded by the
// feature package as migrations/NNNN_name.sql. Within a set, versions run
// 0001..n with no gap or duplicate, so two features can each add their own
// 0001 independently. Sets are applied in the order given (the store's set
// first, then the features in their fixed wiring order). A feature's
// migrations may reference only that feature's own tables; name them with
// the feature as prefix (bus_messages, memory_entries).
//
// Each migration runs in its own IMMEDIATE transaction together with its row
// in schema_migrations, and re-checks the recorded version inside that
// transaction, so concurrent openers apply it exactly once and a failed
// migration leaves the database unchanged. A database recording a version
// this binary does not know, for any owner, or an owner this binary does
// not know, is refused and never downgraded.
//
// # Writes
//
// Every write the server makes while serving a request goes through the
// database's one write gate, Writes (owned by the DB that Open returns): one writer at a time,
// first come first served, one budget (WriteTimeout) for the wait in the queue,
// the wait for SQLite's lock and the write itself. Reads never use it.
//
// # Permissions
//
// On Unix the data directory is kept at 0700 and the database and its -wal
// and -shm files at 0600: looser modes are tightened at every open, and the
// open fails if tightening fails. On Windows nothing is changed: POSIX mode
// bits do not express Windows access control, and the data directory's ACL
// is the deployer's to set.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver "sqlite"
)

// FileName is the database file inside the data directory.
const FileName = "ops-cockpit.db"

// StoreOwner is the owner name of the store's own migration set.
const StoreOwner = "store"

//go:embed migrations/*.sql
var embedded embed.FS

// ErrSchemaTooNew is returned when the database was written by a newer binary.
var ErrSchemaTooNew = errors.New("database schema is newer than this binary supports")

// MigrationSet is one owner's migrations. FS holds NNNN_name.sql files at its
// root; a nil FS is an empty set.
type MigrationSet struct {
	Owner string
	FS    fs.FS
}

// ErrNoDatabase is returned by OpenExisting when the data directory holds no
// database file. Nothing was created.
var ErrNoDatabase = errors.New("no database in the data directory")

// Open prepares the data directory and database file (see Permissions in
// the package comment), opens the database with WAL, foreign keys and a busy
// timeout, and applies the store's set and then sets, in order. It creates
// the directory and the file when they are missing: the server and the
// commands that issue data use it. The handle it returns owns the database's
// write gate (see DB).
func Open(ctx context.Context, dataDir string, sets []MigrationSet, log *slog.Logger) (*DB, error) {
	return openDB(ctx, dataDir, sets, log, true)
}

// OpenExisting is Open for a command that must not start a database: when
// the data directory or the database file is missing it returns
// ErrNoDatabase and has created nothing (no directory, no file). A mistyped
// data directory is thereby an error and not an empty database that answers
// "nothing found". Otherwise it behaves as Open (an existing database is
// brought up to date and its permissions tightened).
func OpenExisting(ctx context.Context, dataDir string, sets []MigrationSet, log *slog.Logger) (*DB, error) {
	return openDB(ctx, dataDir, sets, log, false)
}

func openDB(ctx context.Context, dataDir string, sets []MigrationSet, log *slog.Logger, create bool) (*DB, error) {
	if log == nil {
		log = slog.Default()
	}
	if dataDir == "" {
		return nil, errors.New("store: empty data directory")
	}
	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("data directory: %w", err)
	}
	file := filepath.Join(dataDir, FileName)
	if create {
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			return nil, fmt.Errorf("create data directory: %w", err)
		}
		// Create the file ourselves so it starts owner-only; SQLite gives its
		// -wal and -shm files the database file's permissions.
		f, err := os.OpenFile(file, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			return nil, fmt.Errorf("create database file: %w", err)
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	} else if has, err := hasDatabase(file); err != nil {
		return nil, fmt.Errorf("database file: %w", err)
	} else if !has {
		return nil, ErrNoDatabase
	}
	tightened, err := tighten(dataDir, file)
	if err != nil {
		return nil, err
	}
	if len(tightened) > 0 {
		log.Warn("tightened data permissions to owner-only", "paths", tightened)
	}

	all := append([]MigrationSet{{Owner: StoreOwner, FS: ownFS()}}, sets...)
	plan, err := loadSets(all)
	if err != nil {
		return nil, err
	}

	db, err := connect(ctx, file, !create)
	if err != nil {
		if !create && !errors.Is(err, ErrNoDatabase) {
			if has, herr := hasDatabase(file); herr == nil && !has {
				return nil, ErrNoDatabase // it went away after the check
			}
		}
		return nil, err
	}
	if err := migrate(ctx, db, plan); err != nil {
		_ = db.Close()
		return nil, err
	}
	return newDB(db), nil
}

func ownFS() fs.FS {
	sub, err := fs.Sub(embedded, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// hasDatabase reports whether file holds a database: a regular file that is
// not empty (a zero-byte file is what a failed or interrupted create leaves,
// and opening it would make it a full database), or an empty one with a
// write-ahead log still to be checkpointed into it.
func hasDatabase(file string) (bool, error) {
	fi, err := os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, nil
	}
	if fi.Size() > 0 {
		return true, nil
	}
	wal, err := os.Stat(file + "-wal")
	return err == nil && wal.Size() > 0, nil
}

// dsn applies the pragmas to every pooled connection, busy_timeout first so
// the journal-mode switch also waits. Transactions begin IMMEDIATE so two
// writers queue on busy_timeout instead of failing on a read-to-write
// upgrade. With readWrite the file is opened mode=rw: SQLite never creates
// it, so a file that is gone is an error and not a new database.
func dsn(file string) string { return dsnMode(file, false) }

func dsnMode(file string, readWrite bool) string {
	q := url.Values{}
	if readWrite {
		q.Set("mode", "rw")
	}
	for _, p := range []string{busyPragma(BusyTimeout), "journal_mode(WAL)", "foreign_keys(1)", "synchronous(NORMAL)"} {
		q.Add("_pragma", p)
	}
	q.Set("_txlock", "immediate")
	return fileURL(file, q)
}

// fileURL is the file: URL of a database file with the given query.
func fileURL(file string, q url.Values) string {
	u := url.URL{Scheme: "file", RawQuery: q.Encode()}
	slashed := filepath.ToSlash(file)
	if rest, ok := strings.CutPrefix(slashed, "//"); ok { // Windows UNC path
		host, p, _ := strings.Cut(rest, "/")
		u.Host, u.Path = host, "/"+p
	} else {
		u.Path = "/" + strings.TrimPrefix(slashed, "/") // file:///C:/... on Windows
	}
	return u.String()
}

type migration struct {
	owner   string
	version int
	name    string
	sql     string
}

type set struct {
	owner      string
	migrations []migration
}

var (
	migrationName = regexp.MustCompile(`^(\d{4})_([a-z0-9_]+)\.sql$`)
	ownerName     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

func loadSets(in []MigrationSet) ([]set, error) {
	seen := map[string]bool{}
	var out []set
	for _, s := range in {
		if !ownerName.MatchString(s.Owner) {
			return nil, fmt.Errorf("migration owner %q must match %s", s.Owner, ownerName)
		}
		if seen[s.Owner] {
			return nil, fmt.Errorf("migration owner %q appears twice", s.Owner)
		}
		seen[s.Owner] = true
		ms, err := loadMigrations(s.Owner, s.FS)
		if err != nil {
			return nil, err
		}
		out = append(out, set{owner: s.Owner, migrations: ms})
	}
	return out, nil
}

// loadMigrations reads and checks one set: every file matches the naming
// rule and versions run 1..n with no gap or duplicate.
func loadMigrations(owner string, fsys fs.FS) ([]migration, error) {
	if fsys == nil {
		return nil, nil
	}
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("%s migrations: %w", owner, err)
	}
	var out []migration
	for _, e := range entries {
		m := migrationName.FindStringSubmatch(e.Name())
		if e.IsDir() || m == nil {
			return nil, fmt.Errorf("%s migration file %q does not match NNNN_name.sql", owner, e.Name())
		}
		v, _ := strconv.Atoi(m[1])
		b, err := fs.ReadFile(fsys, path.Clean(e.Name()))
		if err != nil {
			return nil, err
		}
		out = append(out, migration{owner: owner, version: v, name: m[2], sql: string(b)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	for i, m := range out {
		if m.version != i+1 {
			return nil, fmt.Errorf("%s migrations must be numbered 1..n without gaps or duplicates; found %04d at position %d", owner, m.version, i+1)
		}
	}
	return out, nil
}

// Versions returns the applied version of every owner recorded in the
// database.
func Versions(ctx context.Context, db *DB) (map[string]int, error) {
	return versions(ctx, db.sql)
}

func versions(ctx context.Context, db *sql.DB) (map[string]int, error) {
	rows, err := db.QueryContext(ctx, "SELECT owner, MAX(version) FROM schema_migrations GROUP BY owner")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var o string
		var v int
		if err := rows.Scan(&o, &v); err != nil {
			return nil, err
		}
		out[o] = v
	}
	return out, rows.Err()
}

func migrate(ctx context.Context, db *sql.DB, plan []set) error {
	if err := refuseNewer(ctx, db, plan); err != nil {
		return err
	}
	for _, s := range plan {
		for _, m := range s.migrations {
			if err := apply(ctx, db, m); err != nil {
				return err
			}
		}
	}
	return nil
}

// refuseNewer fails before anything is applied when the database records an
// owner or a version this binary does not know.
func refuseNewer(ctx context.Context, db *sql.DB, plan []set) error {
	var exists int
	if err := db.QueryRowContext(ctx,
		"SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'").Scan(&exists); err != nil {
		return fmt.Errorf("read schema: %w", err)
	}
	if exists == 0 {
		return nil
	}
	recorded, err := versions(ctx, db)
	if err != nil {
		return fmt.Errorf("read schema versions: %w", err)
	}
	known := map[string]int{}
	for _, s := range plan {
		known[s.owner] = len(s.migrations)
	}
	owners := make([]string, 0, len(recorded))
	for o := range recorded {
		owners = append(owners, o)
	}
	sort.Strings(owners)
	for _, o := range owners {
		max, ok := known[o]
		if !ok {
			return fmt.Errorf("%w: the database has migrations for %q, which this binary does not include; run a newer ops-cockpit or restore a backup", ErrSchemaTooNew, o)
		}
		if recorded[o] > max {
			return fmt.Errorf("%w: %q is at version %d, this binary knows up to %d; run a newer ops-cockpit or restore a backup",
				ErrSchemaTooNew, o, recorded[o], max)
		}
	}
	return nil
}

func apply(ctx context.Context, db *sql.DB, m migration) error {
	tx, err := db.BeginTx(ctx, nil) // IMMEDIATE: holds the write lock from here
	if err != nil {
		return fmt.Errorf("%s migration %04d: %w", m.owner, m.version, err)
	}
	defer func() { _ = tx.Rollback() }()

	// Re-check inside the write transaction: another opener may have applied
	// this migration since we planned.
	current := 0
	var exists int
	if err := tx.QueryRowContext(ctx,
		"SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'").Scan(&exists); err != nil {
		return fmt.Errorf("%s migration %04d: %w", m.owner, m.version, err)
	}
	if exists == 1 {
		if err := tx.QueryRowContext(ctx,
			"SELECT COALESCE(MAX(version), 0) FROM schema_migrations WHERE owner = ?", m.owner).Scan(&current); err != nil {
			return fmt.Errorf("%s migration %04d: %w", m.owner, m.version, err)
		}
	}
	if current >= m.version {
		return nil
	}
	if current != m.version-1 {
		return fmt.Errorf("%s migration %04d: database is at version %d", m.owner, m.version, current)
	}
	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		return fmt.Errorf("%s migration %04d_%s: %w", m.owner, m.version, m.name, err)
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO schema_migrations (owner, version, name, applied_at) VALUES (?, ?, ?, ?)",
		m.owner, m.version, m.name, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("%s migration %04d_%s: record: %w", m.owner, m.version, m.name, err)
	}
	return tx.Commit()
}

// BusyTimeout is how long a connection of the store waits on SQLite's lock
// before it fails with a busy error (IsBusy).
const BusyTimeout = 10 * time.Second

func busyPragma(d time.Duration) string {
	return "busy_timeout(" + strconv.FormatInt(d.Milliseconds(), 10) + ")"
}

// openRetryWindow bounds how long connect retries a busy database.
const openRetryWindow = 10 * time.Second

// connect opens the database and its first connection. Switching a new
// database to WAL needs an exclusive lock and SQLite reports SQLITE_BUSY for
// it without waiting on busy_timeout, so when several openers race (two
// processes starting together) the losers retry with a short backoff.
// With existing the file is opened mode=rw (see dsnMode).
func connect(ctx context.Context, file string, existing bool) (*sql.DB, error) {
	deadline := time.Now().Add(openRetryWindow)
	for wait := 5 * time.Millisecond; ; wait = min(wait*2, 200*time.Millisecond) {
		db, err := sql.Open("sqlite", dsnMode(file, existing))
		if err != nil {
			return nil, fmt.Errorf("open database: %w", err)
		}
		err = db.PingContext(ctx)
		if err == nil {
			return db, nil
		}
		_ = db.Close()
		if !IsBusy(err) || time.Now().After(deadline) {
			return nil, fmt.Errorf("open database: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("open database: %w", ctx.Err())
		case <-time.After(wait):
		}
	}
}

// IsBusy reports a SQLITE_BUSY or SQLITE_LOCKED result (primary codes 5, 6):
// the one busy-database test of the server. A caller answers it with
// httpapi.WriteBusy.
func IsBusy(err error) bool {
	var coded interface{ Code() int }
	if errors.As(err, &coded) {
		switch coded.Code() & 0xff {
		case 5, 6:
			return true
		}
	}
	return false
}
