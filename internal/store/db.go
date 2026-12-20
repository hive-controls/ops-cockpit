package store

import (
	"context"
	"database/sql"
	"errors"
)

// DB is the server's handle on its database, made by Open or OpenExisting. It
// owns the database's write gate, so the gate and the database cannot be
// separated: one handle, one gate.
//
// It does not embed *sql.DB. What a lane can do with it is read (QueryContext,
// QueryRowContext, Query, QueryRow) and write through the gate (Writes().Do);
// Exec and BeginTx are not there, so a write that skips the gate is not
// something a lane can write by accident. The one way round is Unguarded,
// which names itself; the lanes use it for nothing, and a guard test in
// internal/app lists the few callers that may.
//
// What the gate covers is one process. Two handles on the same file, in
// this process or another, have a gate each and are held off from each other
// only by SQLite's own lock (and the busy_timeout of the connection). The
// operator commands (token issue and revoke, nodes forget) open a handle of
// their own in a process of their own, so they write on that lock, as they
// always have; the server opens its file once (app.Run), and a guard test
// fails if a lane opens it again. A Query can still carry a statement that
// writes (INSERT ... RETURNING): the type does not stop it, and a lane does not
// do it.
type DB struct {
	sql    *sql.DB
	writes *Writes
}

// newDB wraps an opened, migrated handle with its gate.
func newDB(db *sql.DB) *DB {
	d := &DB{sql: db}
	d.writes = &Writes{db: db}
	return d
}

// Writes returns the database's write gate.
func (d *DB) Writes() *Writes { return d.writes }

// Check reports why d cannot serve a lane: it was not made by Open or
// OpenExisting (a zero DB has no handle and no gate).
func (d *DB) Check() error {
	if d == nil || d.sql == nil || d.writes == nil {
		return errors.New("store: the database handle has no write gate (it was not made by store.Open)")
	}
	return nil
}

// QueryContext runs a query that returns rows; it never waits for the gate.
func (d *DB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return d.sql.QueryContext(ctx, query, args...)
}

// QueryRowContext runs a query that returns at most one row.
func (d *DB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return d.sql.QueryRowContext(ctx, query, args...)
}

// Query is QueryContext with a background context.
func (d *DB) Query(query string, args ...any) (*sql.Rows, error) {
	return d.sql.Query(query, args...)
}

// QueryRow is QueryRowContext with a background context.
func (d *DB) QueryRow(query string, args ...any) *sql.Row {
	return d.sql.QueryRow(query, args...)
}

// Close closes the handle.
func (d *DB) Close() error { return d.sql.Close() }

// Unguarded returns the underlying *sql.DB: a write made on it skips the write
// gate and waits on SQLite's lock alone. It is the one escape hatch, for what
// runs outside a request of the server: start-up (the pepper check), the
// operator commands, and tests that need the raw handle. Nothing that serves a
// request may use it.
func (d *DB) Unguarded() *sql.DB { return d.sql }
