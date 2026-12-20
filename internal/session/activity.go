package session

import (
	"context"
	"database/sql"
	"log/slog"
	"sync"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/store"
)

// Activity timing. The request path never writes to SQLite: verifying a
// token or a session cookie records its use in memory, and one goroutine
// per server writes the records every flushInterval in a single
// transaction, then deletes expired sessions. The flusher stops with the
// server's base context; Service.Close then waits for it (at most
// finalFlushTimeout) and makes one final flush, after in-flight requests
// have drained, bounded by finalFlushTimeout. A crash or a forced
// stop loses at most one interval of "last used" times; idle-timeout
// decisions never depend on a flush, because they read memory first and
// the database second.
const (
	flushInterval     = 30 * time.Second
	finalFlushTimeout = 2 * time.Second
)

type seen struct {
	at    int64 // Unix milliseconds
	dirty bool  // not yet written
}

// activity holds the in-memory use records of one database.
type activity struct {
	db *store.DB

	mu       sync.Mutex
	tokens   map[string]int64 // token id -> last used, pending write
	flushing map[string]int64 // token id -> last used, being written by the flush in progress
	sessions map[string]*seen // session id hash -> last seen, for every live session seen by this process
	ended    map[string]bool  // sessions found expired, until the flush deletes their rows
	idle     time.Duration    // session idle timeout, for the sweep
}

func newActivity(db *store.DB) *activity {
	return &activity{db: db, tokens: map[string]int64{}, sessions: map[string]*seen{}, ended: map[string]bool{}}
}

func (a *activity) tokenUsed(id string, now time.Time) {
	ms := now.UnixMilli()
	a.mu.Lock()
	if ms > a.tokens[id] {
		a.tokens[id] = ms
	}
	a.mu.Unlock()
}

// lastContacts returns, per machine_id, the latest use of any of its tokens
// and whether it holds an unrevoked one: the pending and in-flight records in
// memory, then the database's last_used_at. The memory is read first. A flush
// moves a record from memory to the database and clears it from memory only
// after its write has committed, so a record is always in one of the two
// places this reads, in this order; read the other way round, a flush landing
// between the two reads would hide a use. It only reads. Flushes do not
// overlap (the flusher, then Service.Close once the flusher has stopped), so
// flushing has one writer.
func (a *activity) lastContacts(ctx context.Context) (map[string]feature.Contact, error) {
	a.mu.Lock()
	pending := make(map[string]int64, len(a.tokens)+len(a.flushing))
	for _, m := range []map[string]int64{a.flushing, a.tokens} {
		for id, ms := range m {
			if ms > pending[id] {
				pending[id] = ms
			}
		}
	}
	a.mu.Unlock()

	rows, err := a.db.QueryContext(ctx,
		"SELECT id, machine_id, COALESCE(last_used_at, 0), revoked_at IS NULL FROM session_machine_tokens")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	latest := map[string]int64{}
	active := map[string]bool{}
	for rows.Next() {
		var id, machine string
		var ms int64
		var live bool
		if err := rows.Scan(&id, &machine, &ms, &live); err != nil {
			return nil, err
		}
		ms = max(ms, pending[id])
		if ms > latest[machine] {
			latest[machine] = ms
		}
		active[machine] = active[machine] || live
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make(map[string]feature.Contact, len(latest))
	for machine, ms := range latest {
		if ms > 0 {
			out[machine] = feature.Contact{At: time.UnixMilli(ms).UTC(), Active: active[machine]}
		}
	}
	return out, nil
}

func (a *activity) sessionSeen(hash []byte, now time.Time) {
	ms := now.UnixMilli()
	a.mu.Lock()
	if s := a.sessions[string(hash)]; s == nil {
		a.sessions[string(hash)] = &seen{at: ms, dirty: true}
	} else if ms > s.at {
		s.at, s.dirty = ms, true
	}
	a.mu.Unlock()
}

// lastSeen returns the in-memory last-seen time of a session, or 0.
func (a *activity) lastSeen(hash []byte) int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s := a.sessions[string(hash)]; s != nil {
		return s.at
	}
	return 0
}

// endSession marks a session found expired: it stays ended (a clock step back
// cannot revive it) and the next flush deletes its row.
func (a *activity) endSession(hash []byte) {
	a.mu.Lock()
	delete(a.sessions, string(hash))
	a.ended[string(hash)] = true
	a.mu.Unlock()
}

func (a *activity) isEnded(hash []byte) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ended[string(hash)]
}

func (a *activity) forgetSession(hash []byte) {
	a.mu.Lock()
	delete(a.sessions, string(hash))
	a.mu.Unlock()
}

// flush writes the pending records and sweeps expired sessions in one
// transaction. On failure the records stay pending for the next flush.
func (a *activity) flush(ctx context.Context, now time.Time) error {
	a.mu.Lock()
	tokens := a.tokens
	a.tokens = map[string]int64{}
	a.flushing = tokens // still visible to lastContacts until the write has finished
	dirty := map[string]int64{}
	for h, s := range a.sessions {
		if s.dirty {
			dirty[h] = s.at
			s.dirty = false
		}
	}
	ended := make([]string, 0, len(a.ended))
	for h := range a.ended {
		ended = append(ended, h)
	}
	idle := a.idle
	a.mu.Unlock()

	err := a.write(ctx, tokens, dirty, ended, now, idle)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.flushing = nil
	if err != nil {
		for id, ms := range tokens {
			if ms > a.tokens[id] {
				a.tokens[id] = ms
			}
		}
		for h := range dirty {
			if s := a.sessions[h]; s != nil {
				s.dirty = true
			}
		}
		return err
	}
	for _, h := range ended {
		delete(a.ended, h)
	}
	if idle > 0 {
		cutoff := now.Add(-idle).UnixMilli()
		for h, s := range a.sessions {
			if s.at <= cutoff && !s.dirty {
				delete(a.sessions, h) // idle in memory; its row was swept
			}
		}
	}
	return nil
}

func (a *activity) write(ctx context.Context, tokens, sessions map[string]int64, ended []string, now time.Time, idle time.Duration) error {
	return a.db.Writes().Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return a.writeTx(ctx, tx, tokens, sessions, ended, now, idle)
	})
}

func (a *activity) writeTx(ctx context.Context, tx *sql.Tx, tokens, sessions map[string]int64, ended []string, now time.Time, idle time.Duration) error {
	for id, ms := range tokens {
		if _, err := tx.ExecContext(ctx,
			"UPDATE session_machine_tokens SET last_used_at = max(coalesce(last_used_at, 0), ?) WHERE id = ?", ms, id); err != nil {
			return err
		}
	}
	for h, ms := range sessions {
		if _, err := tx.ExecContext(ctx,
			"UPDATE session_human_sessions SET last_seen_at = max(last_seen_at, ?) WHERE id_hash = ?", ms, []byte(h)); err != nil {
			return err
		}
	}
	for _, h := range ended {
		if _, err := tx.ExecContext(ctx, "DELETE FROM session_human_sessions WHERE id_hash = ?", []byte(h)); err != nil {
			return err
		}
	}
	if idle > 0 {
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM session_human_sessions WHERE expires_at <= ? OR last_seen_at <= ?",
			now.UnixMilli(), now.Add(-idle).UnixMilli()); err != nil {
			return err
		}
	}
	return nil
}

// run flushes every interval until ctx is done. The final flush is
// Service.Close's.
func (a *activity) run(ctx context.Context, interval time.Duration, now func() time.Time, log *slog.Logger) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return // the final flush is Service.Close's, after requests drain
		case <-t.C:
			if err := a.flush(ctx, now()); err != nil && ctx.Err() == nil {
				log.Warn("sessions: activity flush failed; retrying next interval", "err", err)
			}
		}
	}
}
