package rooms

import (
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
)

// TestMigrationKeepsRoomsAndTheirRows: a database made by the first rooms
// migration, holding a room with members, messages, asks, turns, pins,
// reactions and requests, keeps every row and every foreign key through the
// second one, which rebuilds rooms_rooms and rooms_requests; afterwards a room
// may have a budget of 30, a lead and an invite request.
func TestMigrationKeepsRoomsAndTheirRows(t *testing.T) {
	dir := t.TempDir()
	first, err := fs.ReadFile(migrationsFS(), "0001_rooms_tables.sql")
	if err != nil {
		t.Fatal(err)
	}
	db := storetest.Open(t, dir, store.MigrationSet{Owner: "rooms", FS: fstest.MapFS{"0001_rooms_tables.sql": {Data: first}}})
	for _, q := range []string{
		`INSERT INTO rooms_seats (handle, machine_id, session_key, wake_kind, last_seen, created_at) VALUES ('alpha', 'm', 'poll:1', 'poll', 'x', 'x')`,
		`INSERT INTO rooms_rooms (id, name, turn_budget, last_seq, created_at) VALUES ('r1', 'R1', 10, 2, 'x')`,
		`INSERT INTO rooms_members (room_id, handle, joined_at) VALUES ('r1', 'alpha', 'x')`,
		`INSERT INTO rooms_messages (room_id, seq, author_kind, author_handle, created_at, body) VALUES ('r1', 1, 'seat', 'alpha', 'x', '@owner hi')`,
		`INSERT INTO rooms_asks (room_id, seq, handle) VALUES ('r1', 1, 'alpha')`,
		`INSERT INTO rooms_turns (room_id, handle, machine_id, trigger, requested_at) VALUES ('r1', 'alpha', 'm', 'mention', 'x')`,
		`INSERT INTO rooms_pins (room_id, author, text, created_at) VALUES ('r1', 'alpha', 'pin', 'x')`,
		`INSERT INTO rooms_reactions (room_id, seq, actor, value) VALUES ('r1', 1, 'alpha', 'up')`,
		`INSERT INTO rooms_requests (handle, kind, name, created_at) VALUES ('alpha', 'create', 'Later', 'x')`,
		`INSERT INTO rooms_relays (machine_id, epoch, last_claim_at) VALUES ('m', 'e', 'x')`,
	} {
		if _, err := db.Unguarded().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db = storetest.Open(t, dir, store.MigrationSet{Owner: "rooms", FS: migrationsFS()})
	defer db.Close()
	count := func(q string) int {
		t.Helper()
		var n int
		if err := db.QueryRow(q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	for table, want := range map[string]int{"rooms_rooms": 1, "rooms_members": 1, "rooms_messages": 1, "rooms_asks": 1,
		"rooms_turns": 1, "rooms_pins": 1, "rooms_reactions": 1, "rooms_requests": 1, "rooms_relays": 1} {
		if n := count(`SELECT COUNT(*) FROM ` + table); n != want {
			t.Errorf("%s holds %d rows after the migration, want %d", table, n, want)
		}
	}
	if n := count(`SELECT COUNT(*) FROM pragma_foreign_key_check`); n != 0 {
		t.Errorf("%d foreign key violations after the migration", n)
	}
	if n := count(`SELECT COUNT(*) FROM sqlite_master WHERE instr(sql, 'rooms_rooms_keep') > 0 OR instr(sql, 'rooms_rooms_new') > 0 OR instr(sql, 'rooms_requests_old') > 0`); n != 0 {
		t.Errorf("%d schema entries still name a table of the migration's own", n)
	}
	for _, q := range []string{
		`UPDATE rooms_rooms SET turn_budget = 30, lead = 'alpha' WHERE id = 'r1'`,
		`INSERT INTO rooms_requests (handle, kind, room_id, created_at) VALUES ('alpha', 'invite', 'r1', 'x')`,
	} {
		if _, err := db.Unguarded().Exec(q); err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}
	if n := count(`SELECT MAX(n) FROM rooms_requests`); n != 2 {
		t.Errorf("the request numbers go on at %d, want 2", n)
	}
	if _, err := db.Unguarded().Exec(`INSERT INTO rooms_members (room_id, handle, joined_at) VALUES ('no-room', 'alpha', 'x')`); err == nil {
		t.Error("a member of a room that does not exist was stored: the foreign key to rooms_rooms is gone")
	}
}

// TestADataFolderOfV010UpgradesToDiscussions: a database made by the migrations of
// v0.1.0 (0001 and 0002), holding a room with members, messages and turns, keeps
// every row through 0003; afterwards the room has no discussion, its turns are not
// discussion turns, and a discussion can be stored, within the checks.
func TestADataFolderOfV010UpgradesToDiscussions(t *testing.T) {
	dir := t.TempDir()
	old := fstest.MapFS{}
	for _, name := range []string{"0001_rooms_tables.sql", "0002_invites_and_lead.sql"} {
		b, err := fs.ReadFile(migrationsFS(), name)
		if err != nil {
			t.Fatal(err)
		}
		old[name] = &fstest.MapFile{Data: b}
	}
	db := storetest.Open(t, dir, store.MigrationSet{Owner: "rooms", FS: old})
	for _, q := range []string{
		`INSERT INTO rooms_seats (handle, machine_id, session_key, wake_kind, last_seen, created_at) VALUES ('alpha', 'm', 'poll:1', 'poll', 'x', 'x')`,
		`INSERT INTO rooms_rooms (id, name, turn_budget, turns_used, last_seq, created_at, lead) VALUES ('r1', 'R1', 20, 3, 1, 'x', 'alpha')`,
		`INSERT INTO rooms_members (room_id, handle, joined_at) VALUES ('r1', 'alpha', 'x')`,
		`INSERT INTO rooms_messages (room_id, seq, author_kind, author_handle, created_at, body) VALUES ('r1', 1, 'seat', 'alpha', 'x', 'hi')`,
		`INSERT INTO rooms_turns (room_id, handle, machine_id, trigger, requested_at) VALUES ('r1', 'alpha', 'm', 'mention', 'x')`,
	} {
		if _, err := db.Unguarded().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db = storetest.Open(t, dir, store.MigrationSet{Owner: "rooms", FS: migrationsFS()})
	defer db.Close()
	room, err := loadRoom(t.Context(), db, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if room.Budget != 20 || room.Used != 3 || room.Lead != "alpha" || room.LastSeq != 1 || room.Disc != (discRow{}) {
		t.Errorf("the room after 0003 reads %+v", room)
	}
	turns, err := loadTurns(t.Context(), db, qLiveByRoom, "r1")
	if err != nil || len(turns) != 1 || turns[0].Disc || turns[0].Status != "queued" {
		t.Errorf("the turn after 0003 reads %+v (%v)", turns, err)
	}
	for _, q := range []string{
		`UPDATE rooms_rooms SET discussion_until = 'x', discussion_away_at = 'x', discussion_turns = 60, discussion_ended = 'turns' WHERE id = 'r1'`,
		`UPDATE rooms_turns SET discussion = 1`,
	} {
		if _, err := db.Unguarded().Exec(q); err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}
	for _, q := range []string{
		`UPDATE rooms_rooms SET discussion_turns = 61`,
		`UPDATE rooms_rooms SET discussion_ended = 'later'`,
		`UPDATE rooms_turns SET discussion = 2`,
	} {
		if _, err := db.Unguarded().Exec(q); err == nil {
			t.Errorf("%s was stored: the check is missing", q)
		}
	}
}
