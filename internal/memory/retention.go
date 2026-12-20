package memory

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/feature"
)

// The retention rule of memory (internal/retention runs it, only when the
// operator sets --retain-memory-days):
//
//   - An entry is removed when updated_ms, the server's time of the latest
//     change it stored, is older than the age. An identical re-push changes
//     nothing, not even updated_ms (store.go), so it does not keep an entry;
//     an edit does. created_at, the pusher's own date, decides nothing.
//   - Nothing about an entry is live: the machine that pushed it holds the
//     original, and the server's copy is only for fleet search and reading.
//   - The full-text index follows through the delete trigger of migration
//     0001, in the same transaction.
//
// A pruned entry pushed again (the kit pushes an entry again only after a
// local edit) is a new entry: 201, a fresh updated_ms, so it stays for the
// whole age again. It is no duplicate, because the old row is gone, and no
// loop, because the kit marks it synced on the 2xx. Who owns its id starts
// over with that push.

const entryOld = `updated_ms < ?`

// entryBytes is the stored text of an entry, not counting its index.
const entryBytes = `length(CAST(summary AS BLOB)) + length(CAST(narrative AS BLOB)) + length(CAST(body AS BLOB)) + length(CAST(tags_json AS BLOB))`

// pruneSelect picks one batch, oldest first (args: the cutoff, the limit).
const pruneSelect = `SELECT seq, ` + entryBytes + `, updated_ms FROM memory_entries
		WHERE ` + entryOld + ` ORDER BY updated_ms, seq LIMIT ?`

func retention() *feature.Retention {
	return &feature.Retention{Kind: "memory", Unit: "entries", Survey: surveyEntries, Prune: pruneEntries, Latest: latestChange}
}

func msTime(ms sql.NullInt64) time.Time {
	if !ms.Valid {
		return time.Time{}
	}
	return time.UnixMilli(ms.Int64).UTC()
}

func surveyEntries(ctx context.Context, q feature.Querier, cutoff time.Time) (feature.Tally, error) {
	var t feature.Tally
	var oldest, newest sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(`+entryBytes+`), 0), MIN(updated_ms), MAX(updated_ms)
		FROM memory_entries WHERE `+entryOld, cutoff.UnixMilli()).Scan(&t.Rows, &t.Bytes, &oldest, &newest)
	t.Oldest, t.Newest = msTime(oldest), msTime(newest)
	return t, err
}

func pruneEntries(ctx context.Context, tx *sql.Tx, cutoff time.Time, limit int) (feature.Tally, error) {
	var t feature.Tally
	rows, err := tx.QueryContext(ctx, pruneSelect, cutoff.UnixMilli(), limit)
	if err != nil {
		return t, err
	}
	var seqs []any
	for rows.Next() {
		var seq, size int64
		var ms sql.NullInt64
		if err := rows.Scan(&seq, &size, &ms); err != nil {
			_ = rows.Close()
			return t, err
		}
		seqs = append(seqs, seq)
		at := msTime(ms)
		t.Add(feature.Tally{Rows: 1, Bytes: size, Oldest: at, Newest: at})
	}
	if err := rows.Close(); err != nil {
		return t, err
	}
	if err := rows.Err(); err != nil || len(seqs) == 0 {
		return t, err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM memory_entries WHERE seq IN (?`+strings.Repeat(", ?", len(seqs)-1)+`)`, seqs...)
	return t, err
}

// latestChange is the server's time of the newest stored change, from the
// index memory_entries_updated.
func latestChange(ctx context.Context, q feature.Querier) (time.Time, error) {
	var ms sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT MAX(updated_ms) FROM memory_entries`).Scan(&ms)
	return msTime(ms), err
}
