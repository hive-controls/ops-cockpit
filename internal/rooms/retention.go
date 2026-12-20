package rooms

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/feature"
)

// The retention rule of rooms (internal/retention runs it, only when the
// operator sets --retain-rooms-days). The unit is a closed room, whole:
//
//   - A room is removed when it is closed (closing is final: a closed room
//     takes nothing more) and its closed_at, the server's time of the close,
//     is older than the age.
//   - It is kept while anything in it is still live, whatever its age: a turn
//     queued or running (closing ends them, so this is a guard), an open ask
//     (the owner may still dismiss it in a closed room), a failed turn that is
//     not dismissed and is its seat's latest in the room (the prompt rule of
//     qFailedByRoom; the owner may dismiss it), or a pending or open invite
//     (closing revokes them; a guard). Survey counts the rooms kept so.
//   - A closed room's "budget spent" prompt does not keep it: nothing can
//     clear it in a closed room and it never matters, as a closed room takes
//     no turn.
//   - Open and paused rooms are never removed, whatever their age.
//
// With the room go its messages, asks, reactions, pins, turns, members (and
// each seat's read cursor there) and invites; the room row goes last. Seats,
// relays and requests stay: a request may then name a room that is gone. A
// pass removes at most limit rows per batch, so a large room takes several
// batches; one cut short by a crash is still a closed room past its age, with
// fewer rows, and the next pass finishes it.

// roomOld and roomLive are the rule, over a room aliased r. @cut is the cutoff.
const (
	roomOld  = `r.status = 'closed' AND r.closed_at < @cut`
	roomLive = `(EXISTS (SELECT 1 FROM rooms_turns t WHERE t.room_id = r.id AND t.status IN ('queued', 'running'))
	OR EXISTS (SELECT 1 FROM rooms_turns t WHERE t.room_id = r.id AND t.status = 'failed' AND t.dismissed = 0` + laterNone + `)
	OR EXISTS (SELECT 1 FROM rooms_asks a WHERE a.room_id = r.id AND a.state = 'open')
	OR EXISTS (SELECT 1 FROM rooms_invites i WHERE i.room_id = r.id AND i.status IN ('pending', 'open')))`
	roomGoes = roomOld + ` AND NOT ` + roomLive
	// roomBytes is the stored text of the room row itself.
	roomBytes = `length(CAST(r.purpose AS BLOB)) + length(CAST(r.brief_text AS BLOB))`
)

// roomParts are the tables that go with a room, in the order a pass empties
// them, each with the stored text of one row.
var roomParts = []struct{ table, bytes string }{
	{"rooms_messages", `length(CAST(body AS BLOB)) + length(CAST(doing AS BLOB))`},
	{"rooms_asks", `0`},
	{"rooms_reactions", `0`},
	{"rooms_pins", `length(CAST(text AS BLOB))`},
	{"rooms_turns", `length(CAST(reason AS BLOB))`},
	{"rooms_members", `length(CAST(doing AS BLOB))`},
	{"rooms_invites", `length(CAST(brief AS BLOB))`},
}

func retention() *feature.Retention {
	return &feature.Retention{Kind: "rooms", Unit: "closed rooms", Kept: "closed rooms past the age in which something still waits", Survey: surveyRooms, Prune: pruneRooms, Latest: latestRoom}
}

func surveyRooms(ctx context.Context, q feature.Querier, cutoff time.Time) (feature.Tally, error) {
	var t feature.Tally
	cut := sql.Named("cut", stamp(cutoff))
	var oldest, newest sql.NullString
	err := q.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(`+roomBytes+`), 0), MIN(r.closed_at), MAX(r.closed_at)
		FROM rooms_rooms r WHERE `+roomGoes, cut).Scan(&t.Rows, &t.Bytes, &oldest, &newest)
	if err != nil {
		return t, err
	}
	t.Oldest, t.Newest = parseStamp(oldest.String), parseStamp(newest.String)
	for _, p := range roomParts {
		var n, size int64
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(`+p.bytes+`), 0) FROM `+p.table+`
			WHERE room_id IN (SELECT r.id FROM rooms_rooms r WHERE `+roomGoes+`)`, cut).Scan(&n, &size); err != nil {
			return t, err
		}
		t.Inside += n
		t.Bytes += size
	}
	err = q.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms_rooms r WHERE `+roomOld+` AND `+roomLive, cut).Scan(&t.Kept)
	return t, err
}

// pruneRooms empties the oldest room that goes, at most limit rows, and
// removes the room row once nothing is left in it.
func pruneRooms(ctx context.Context, tx *sql.Tx, cutoff time.Time, limit int) (feature.Tally, error) {
	var t feature.Tally
	var id, closedAt string
	var size int64
	err := tx.QueryRowContext(ctx, `SELECT r.id, r.closed_at, `+roomBytes+` FROM rooms_rooms r WHERE `+roomGoes+`
		ORDER BY r.closed_at, r.id LIMIT 1`, sql.Named("cut", stamp(cutoff))).Scan(&id, &closedAt, &size)
	if errors.Is(err, sql.ErrNoRows) {
		return t, nil
	}
	if err != nil {
		return t, err
	}
	budget := limit
	for _, p := range roomParts {
		if budget <= 0 {
			return t, nil
		}
		n, bytes, err := deleteSome(ctx, tx, p.table, p.bytes, id, budget)
		if err != nil {
			return t, err
		}
		t.Inside += n
		t.Bytes += bytes
		budget -= int(n)
	}
	if budget <= 0 {
		// The batch is spent: the room row waits for the next one, which finds
		// whatever is left (perhaps nothing) and then the row.
		return t, nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM rooms_rooms WHERE id = ?`, id); err != nil {
		return t, err
	}
	at := parseStamp(closedAt)
	t.Add(feature.Tally{Rows: 1, Bytes: size, Oldest: at, Newest: at})
	return t, nil
}

// deleteSome removes at most n rows of one room from table and returns how
// many and the size of their text.
func deleteSome(ctx context.Context, tx *sql.Tx, table, bytes, room string, n int) (int64, int64, error) {
	// Oldest first: a seat's later turn outlives its earlier ones, so no failed
	// turn becomes its seat's latest (a prompt, which would keep the room) while
	// the room is being emptied.
	rows, err := tx.QueryContext(ctx, `SELECT rowid, `+bytes+` FROM `+table+` WHERE room_id = ? ORDER BY rowid LIMIT ?`, room, n)
	if err != nil {
		return 0, 0, err
	}
	var ids []any
	var total int64
	for rows.Next() {
		var rowid, size int64
		if err := rows.Scan(&rowid, &size); err != nil {
			_ = rows.Close()
			return 0, 0, err
		}
		ids = append(ids, rowid)
		total += size
	}
	if err := rows.Close(); err != nil {
		return 0, 0, err
	}
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return 0, 0, err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE rowid IN (?`+strings.Repeat(", ?", len(ids)-1)+`)`, ids...)
	return int64(len(ids)), total, err
}

// latestRoom is the newest time the server wrote on a room row, its creation
// or its close (rooms_rooms is small: one row per room).
func latestRoom(ctx context.Context, q feature.Querier) (time.Time, error) {
	var made, closed sql.NullString
	err := q.QueryRowContext(ctx, `SELECT MAX(created_at), MAX(closed_at) FROM rooms_rooms`).Scan(&made, &closed)
	a, b := parseStamp(made.String), parseStamp(closed.String)
	if b.After(a) {
		a = b
	}
	return a, err
}
