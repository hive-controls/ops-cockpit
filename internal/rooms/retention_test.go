package rooms

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
)

// seeder writes rooms straight into the tables, in every state a pass must
// tell apart; the rows are what the lane's own writes would leave.
type seeder struct {
	t  *testing.T
	db *store.DB
	n  int
}

const (
	longAgo = "2026-01-01T00:00:00Z"
	recent  = "2026-07-01T00:00:00Z"
)

var retentionCut = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

func (s *seeder) exec(q string, args ...any) {
	s.t.Helper()
	if _, err := s.db.Unguarded().Exec(q, args...); err != nil {
		s.t.Fatalf("%s: %v", q, err)
	}
}

// room makes a room with a transcript of msgs messages, one member, a pin, a
// reaction, an answered ask, an ended turn and a revoked invite: nothing in it
// is live. status is open, paused or closed (closed at closedAt).
func (s *seeder) room(id, status, closedAt string, msgs int) {
	s.t.Helper()
	var closed any
	if status == "closed" {
		closed = closedAt
	}
	s.exec(`INSERT INTO rooms_rooms (id, name, status, purpose, brief_text, created_at, closed_at, last_seq) VALUES (?, ?, ?, 'purpose', 'brief', ?, ?, ?)`,
		id, id, status, longAgo, closed, msgs)
	for i := 1; i <= msgs; i++ {
		s.exec(`INSERT INTO rooms_messages (room_id, seq, author_kind, author_handle, created_at, body) VALUES (?, ?, 'seat', ?, ?, ?)`,
			id, i, "s-"+id, longAgo, fmt.Sprintf("message %d of %s", i, id))
	}
	s.exec(`INSERT INTO rooms_members (room_id, handle, joined_at, last_read_seq) VALUES (?, ?, ?, 1)`, id, "s-"+id, longAgo)
	s.exec(`INSERT INTO rooms_pins (room_id, author, seq, text, created_at) VALUES (?, 'owner', 1, 'a pin', ?)`, id, longAgo)
	s.exec(`INSERT INTO rooms_reactions (room_id, seq, actor, value) VALUES (?, 1, 'owner', 'up')`, id)
	s.exec(`INSERT INTO rooms_asks (room_id, seq, handle, state) VALUES (?, 1, ?, 'answered')`, id, "s-"+id)
	s.turn(id, "s-"+id, "replied", 0)
	s.invite(id, "revoked")
}

func (s *seeder) turn(room, handle, status string, dismissed int) {
	s.t.Helper()
	var started, ended any
	if status != "queued" {
		started = longAgo
	}
	if status != "queued" && status != "running" {
		ended = longAgo
	}
	s.exec(`INSERT INTO rooms_turns (room_id, handle, machine_id, trigger, status, requested_at, started_at, ended_at, dismissed)
		VALUES (?, ?, 'machine-a', 'mention', ?, ?, ?, ?, ?)`, room, handle, status, longAgo, started, ended, dismissed)
}

func (s *seeder) invite(room, status string) {
	s.t.Helper()
	s.n++
	var opened any
	if status == "open" {
		opened = longAgo
	}
	s.exec(`INSERT INTO rooms_invites (id, n, room_id, handle, machine_id, status, opened_at, created_at) VALUES (?, ?, ?, ?, 'machine-a', ?, ?, ?)`,
		fmt.Sprintf("iv-%d", s.n), s.n, room, fmt.Sprintf("new-%d", s.n), status, opened, longAgo)
}

func (s *seeder) count(q string, args ...any) int {
	s.t.Helper()
	var n int
	if err := s.db.QueryRow(q, args...).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n
}

// roomStays are the tables with a room_id column that a pass leaves alone on
// purpose (retention.go): a request outlives the room it names.
var roomStays = map[string]bool{"rooms_requests": true}

// roomTables are the tables that hold a room's rows, read from the schema
// itself (not from the list the delete uses): every table with a room_id
// column, but roomStays. A new room table is in it the day it is made.
func (s *seeder) roomTables() []string {
	s.t.Helper()
	rows, err := s.db.Query(`SELECT m.name FROM sqlite_master m, pragma_table_info(m.name) p
		WHERE m.type = 'table' AND p.name = 'room_id' ORDER BY m.name`)
	if err != nil {
		s.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			s.t.Fatal(err)
		}
		if !roomStays[name] {
			out = append(out, name)
		}
	}
	if err := rows.Err(); err != nil {
		s.t.Fatal(err)
	}
	return out
}

// rowsIn counts a room's rows per table: its row in rooms_rooms and its rows
// in every roomTables table.
func (s *seeder) rowsIn(room string) map[string]int {
	s.t.Helper()
	n := map[string]int{"rooms_rooms": s.count(`SELECT COUNT(*) FROM rooms_rooms WHERE id = ?`, room)}
	for _, table := range s.roomTables() {
		n[table] = s.count(`SELECT COUNT(*) FROM `+table+` WHERE room_id = ?`, room)
	}
	return n
}

// rowsOf counts a room's rows in every table that holds a room's data.
func (s *seeder) rowsOf(room string) int {
	s.t.Helper()
	n := 0
	for _, c := range s.rowsIn(room) {
		n += c
	}
	return n
}

func newSeeder(t *testing.T) *seeder {
	db := storetest.Open(t, t.TempDir(), store.MigrationSet{Owner: "rooms", FS: migrationsFS()})
	t.Cleanup(func() { _ = db.Close() })
	s := &seeder{t: t, db: db}
	s.exec(`INSERT INTO rooms_seats (handle, machine_id, session_key, wake_kind, last_seen, created_at) VALUES ('keeper', 'machine-a', 'poll:s1', 'poll', ?, ?)`, longAgo, longAgo)
	return s
}

// TestRetentionRemovesClosedRoomsWithNothingLive: a closed room past the age
// goes whole; every live thing keeps its room (one room per rule, so a rule
// that is removed lets its room go and fails the test); open, paused and
// recently closed rooms stay; seats stay.
func TestRetentionRemovesClosedRoomsWithNothingLive(t *testing.T) {
	s := newSeeder(t)
	goes := []string{"plain", "edge-before", "failed-dismissed", "failed-not-latest", "budget-spent", "ask-dismissed"}
	live := []string{"queued", "running", "open-ask", "failed-latest", "pending-invite", "open-invite"}
	stays := []string{"open-old", "paused-old", "closed-recent", "edge-at"}
	for _, id := range append(append([]string{}, goes...), live...) {
		closedAt := longAgo
		if id == "edge-before" {
			closedAt = retentionCut.Add(-time.Second).Format(tsLayout)
		}
		s.room(id, "closed", closedAt, 3)
	}
	s.room("open-old", "open", "", 3)
	s.room("paused-old", "paused", "", 3)
	s.room("closed-recent", "closed", recent, 3)
	s.room("edge-at", "closed", retentionCut.Format(tsLayout), 3)

	s.turn("failed-dismissed", "s-failed-dismissed", "failed", 1)
	s.turn("failed-not-latest", "s-failed-not-latest", "failed", 0)
	s.turn("failed-not-latest", "s-failed-not-latest", "replied", 0)
	s.exec(`UPDATE rooms_rooms SET budget_blocked_seat = 's-budget-spent' WHERE id = 'budget-spent'`)
	s.exec(`INSERT INTO rooms_asks (room_id, seq, handle, state) VALUES ('ask-dismissed', 2, 's-ask-dismissed', 'dismissed')`)

	s.turn("queued", "s-queued", "queued", 0)
	s.turn("running", "s-running", "running", 0)
	s.exec(`INSERT INTO rooms_asks (room_id, seq, handle, state) VALUES ('open-ask', 2, 's-open-ask', 'open')`)
	s.turn("failed-latest", "s-failed-latest", "failed", 0)
	s.invite("pending-invite", "pending")
	s.invite("open-invite", "open")

	before := map[string]int{}
	for _, id := range append(append(append([]string{}, goes...), live...), stays...) {
		before[id] = s.rowsOf(id)
	}

	r := retention()
	survey := storetest.Survey(t, s.db, r, retentionCut)
	if survey.Rows != int64(len(goes)) || survey.Kept != int64(len(live)) {
		t.Fatalf("survey %+v, want %d rooms to go and %d kept", survey, len(goes), len(live))
	}
	removed, _ := storetest.Prune(t, s.db, r, retentionCut, 200)
	if removed.Rows != survey.Rows || removed.Inside != survey.Inside || removed.Bytes != survey.Bytes ||
		!removed.Oldest.Equal(survey.Oldest) || !removed.Newest.Equal(survey.Newest) {
		t.Fatalf("removed %+v, the survey said %+v", removed, survey)
	}
	want := int64(0)
	for _, id := range goes {
		want += int64(before[id] - 1)
		if n := s.rowsOf(id); n != 0 {
			t.Errorf("room %s: %d rows left, want none", id, n)
		}
	}
	if removed.Inside != want {
		t.Errorf("removed %d rows inside the rooms, want %d", removed.Inside, want)
	}
	for _, id := range append(append([]string{}, live...), stays...) {
		if n := s.rowsOf(id); n != before[id] {
			t.Errorf("room %s: %d rows, want all %d kept", id, n, before[id])
		}
	}
	if n := s.count(`SELECT COUNT(*) FROM rooms_seats`); n != 1 {
		t.Errorf("%d seats, want the seat kept", n)
	}
}

// TestRetentionEmptiesALargeRoomInBatches: a room with more rows than one
// batch takes several write transactions, the room row goes last, and the
// dry run counted exactly what went.
func TestRetentionEmptiesALargeRoomInBatches(t *testing.T) {
	s := newSeeder(t)
	s.room("big", "closed", longAgo, 450)
	s.room("other", "open", "", 2)
	r := retention()
	survey := storetest.Survey(t, s.db, r, retentionCut)
	inside := int64(s.rowsOf("big") - 1)
	removed, batches := storetest.Prune(t, s.db, r, retentionCut, 200)
	if batches != 3 || removed != survey || removed.Rows != 1 || removed.Inside != inside || inside < 450 {
		t.Fatalf("removed %+v in %d batches; the survey said %+v", removed, batches, survey)
	}
	if s.rowsOf("big") != 0 || s.rowsOf("other") == 0 {
		t.Fatal("the wrong room was emptied")
	}
}

// TestARoomCutShortStaysClosedAndFinishes: after a batch that emptied only
// part of a room (a pass that stopped), the room is still closed and past its
// age, and the next pass removes the rest.
func TestARoomCutShortStaysClosedAndFinishes(t *testing.T) {
	s := newSeeder(t)
	s.room("big", "closed", longAgo, 300)
	r := retention()
	if err := s.db.Writes().Do(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := r.Prune(ctx, tx, retentionCut, 200)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := s.count(`SELECT COUNT(*) FROM rooms_rooms WHERE id = 'big' AND status = 'closed'`); n != 1 {
		t.Fatal("the room is gone or changed after one batch")
	}
	if got := storetest.Survey(t, s.db, r, retentionCut); got.Rows != 1 || got.Inside == 0 {
		t.Fatalf("survey after one batch: %+v", got)
	}
	storetest.Prune(t, s.db, r, retentionCut, 200)
	if s.rowsOf("big") != 0 {
		t.Fatal("the next pass did not finish the room")
	}
}

// TestRetentionLeavesNoRowOfARoomInAnyTable: a pruned room leaves no row in
// any table with a room_id column, as the schema lists them; so a room table
// the delete forgets fails here. The seeder must fill every such table, so a
// new table it does not know fails here too, until it does.
func TestRetentionLeavesNoRowOfARoomInAnyTable(t *testing.T) {
	s := newSeeder(t)
	s.room("gone", "closed", longAgo, 3)
	s.room("other", "open", "", 3)
	s.exec(`INSERT INTO rooms_requests (handle, kind, room_id, status, created_at) VALUES ('keeper', 'join', 'gone', 'denied', ?)`, longAgo)

	tables := s.roomTables()
	if len(tables) < 7 {
		t.Fatalf("the schema lists %v: the query no longer finds the room tables", tables)
	}
	for table, n := range s.rowsIn("gone") {
		if n == 0 {
			t.Fatalf("the seeder put no row of the room in %s: seed it, so this test can see the delete forget it", table)
		}
	}
	otherBefore := s.rowsIn("other")
	storetest.Prune(t, s.db, retention(), retentionCut, 200)
	for table, n := range s.rowsIn("gone") {
		if n != 0 {
			t.Errorf("%s holds %d rows of the pruned room", table, n)
		}
	}
	for table, n := range s.rowsIn("other") {
		if n != otherBefore[table] {
			t.Errorf("%s: %d rows of the open room, want %d", table, n, otherBefore[table])
		}
	}
	if n := s.count(`SELECT COUNT(*) FROM rooms_requests WHERE room_id = 'gone'`); n != 1 {
		t.Errorf("%d requests naming the pruned room, want the one kept", n)
	}
}
