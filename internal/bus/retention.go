package bus

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/feature"
)

// The retention rule of the bus (internal/retention runs it, only when the
// operator sets --retain-bus-days):
//
//   - A message is removed when it is finished (done or failed) and its
//     completed_at, the server's time of the completion, is older than the
//     age. Nothing else decides: not created_at, which is the sender's.
//   - An unread or in_progress message is never removed, whatever its age: it
//     is work that someone still holds or has not seen. Survey reports how
//     many open messages arrived before the cutoff (Tally.Kept).
//   - bus_meta is never touched, so list cursors stay valid; a cursor pages
//     by seq below its own (cursor.go) and needs no row to exist.
//
// A pruned message sent again (the same id from an outbox that never saw the
// first 2xx) is stored again as a new unread message, like any first send,
// and the outbox then marks it delivered: it comes back once, never in a loop.

// finishedOld is the rows a pass removes. Its status term must stay
// identical to the WHERE of the index bus_messages_finished_age (migration
// 0003), or the planner cannot use it.
const finishedOld = `status IN ('done', 'failed') AND completed_at < ?`

// messageBytes is the stored text of a message.
const messageBytes = `length(CAST(subject AS BLOB)) + length(CAST(body AS BLOB)) + length(CAST(last_error AS BLOB))`

// finishedFrom names the index: with no statistics the planner prefers
// bus_messages_status and sorts, so the two queries of a pass say which index
// serves them, as the rooms lane does for its partial indexes.
const finishedFrom = `FROM bus_messages INDEXED BY bus_messages_finished_age`

// pruneSelect picks one batch, oldest first (args: the cutoff, the limit).
const pruneSelect = `SELECT seq, ` + messageBytes + `, completed_at ` + finishedFrom + `
		WHERE ` + finishedOld + ` ORDER BY completed_at LIMIT ?`

func retention() *feature.Retention {
	return &feature.Retention{Kind: "bus", Unit: "finished messages", Kept: "open messages (unread or in progress) that arrived before the cutoff", Survey: surveyFinished, Prune: pruneFinished, Latest: latestStamp}
}

func surveyFinished(ctx context.Context, q feature.Querier, cutoff time.Time) (feature.Tally, error) {
	var t feature.Tally
	var oldest, newest sql.NullString
	cut := stamp(cutoff)
	err := q.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(`+messageBytes+`), 0), MIN(completed_at), MAX(completed_at)
		`+finishedFrom+` WHERE `+finishedOld, cut).Scan(&t.Rows, &t.Bytes, &oldest, &newest)
	if err != nil {
		return t, err
	}
	t.Oldest, _ = parseTime(oldest.String)
	t.Newest, _ = parseTime(newest.String)
	err = q.QueryRowContext(ctx, `SELECT COUNT(*) FROM bus_messages WHERE status IN ('unread', 'in_progress') AND received_at < ?`, cut).Scan(&t.Kept)
	return t, err
}

func pruneFinished(ctx context.Context, tx *sql.Tx, cutoff time.Time, limit int) (feature.Tally, error) {
	var t feature.Tally
	rows, err := tx.QueryContext(ctx, pruneSelect, stamp(cutoff), limit)
	if err != nil {
		return t, err
	}
	var seqs []any
	for rows.Next() {
		var seq, size int64
		var at string
		if err := rows.Scan(&seq, &size, &at); err != nil {
			_ = rows.Close()
			return t, err
		}
		seqs = append(seqs, seq)
		ts, _ := parseTime(at)
		t.Add(feature.Tally{Rows: 1, Bytes: size, Oldest: ts, Newest: ts})
	}
	if err := rows.Close(); err != nil {
		return t, err
	}
	if err := rows.Err(); err != nil || len(seqs) == 0 {
		return t, err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM bus_messages WHERE seq IN (?`+strings.Repeat(", ?", len(seqs)-1)+`)`, seqs...)
	return t, err
}

// latestStamp is the newest of the server's own times the bus can read from
// an index: the latest completion (bus_messages_finished_age) and the receipt
// of the newest message (by seq, the primary key).
func latestStamp(ctx context.Context, q feature.Querier) (time.Time, error) {
	var done, got sql.NullString
	err := q.QueryRowContext(ctx, `SELECT (SELECT MAX(completed_at) `+finishedFrom+` WHERE status IN ('done', 'failed')),
		(SELECT received_at FROM bus_messages ORDER BY seq DESC LIMIT 1)`).Scan(&done, &got)
	a, _ := parseTime(done.String)
	b, _ := parseTime(got.String)
	if b.After(a) {
		a = b
	}
	return a, err
}
