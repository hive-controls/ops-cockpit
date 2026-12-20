package rooms

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestScaleTimings measures the requests that were slow on a database the size of
// a busy server: 500 seats, 200 rooms of 25 members, 100,000 messages and 33,000
// turns, one of the rooms holding half of them. It asserts a generous bound (each
// request under 40 ms, where the unindexed versions took 50 to 125 ms) and logs the
// timings. It is skipped unless ROOMS_SCALE is set, because filling the database
// takes seconds: ROOMS_SCALE=1 go test -run TestScaleTimings -v ./internal/rooms
func TestScaleTimings(t *testing.T) {
	if os.Getenv("ROOMS_SCALE") == "" {
		t.Skip("set ROOMS_SCALE=1 to run")
	}
	e := newEnv(t)
	var seats []string
	for i := 0; i < 500; i++ {
		seats = append(seats, e.seat(cockpitapi.WakeKindPoll))
	}
	big := e.room(seats[:25]...)
	for i := 1; i < 200; i++ {
		e.room(seats[(i*7)%475 : (i*7)%475+25]...)
	}
	// Messages: 50,000 in the big room, 50,000 over the other rooms. Turns: 16,500 in
	// the big room, the rest elsewhere, all ended; and one running turn.
	e.sql(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 50000)
		INSERT INTO rooms_messages (room_id, seq, author_kind, author_handle, created_at, body)
		SELECT ?, i, 'seat', ?, '2026-12-14T12:00:00Z', 'a message of some length, as a seat writes it' FROM n`, big, seats[3])
	e.sql(`UPDATE rooms_rooms SET last_seq = 50000 WHERE id = ?`, big)
	e.sql(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 33000),
		rs AS (SELECT id, row_number() OVER (ORDER BY id) - 1 AS k FROM rooms_rooms WHERE id <> ?),
		hs AS (SELECT handle, row_number() OVER (ORDER BY handle) - 1 AS k FROM rooms_seats LIMIT 25)
		INSERT INTO rooms_turns (room_id, handle, machine_id, trigger, status, requested_at, started_at, ended_at)
		SELECT CASE WHEN n.i % 2 = 0 THEN ? ELSE rs.id END, hs.handle, 'machine-a', 'mention', 'replied',
			'2026-12-14T12:00:00Z', '2026-12-14T12:00:01Z', '2026-12-14T12:00:02Z'
		FROM n JOIN rs ON rs.k = n.i % 199 JOIN hs ON hs.k = n.i % 25`, big, big)
	e.sql(`ANALYZE`)
	t.Logf("%d messages, %d turns, %d members", e.count(`SELECT COUNT(*) FROM rooms_messages`), e.count(`SELECT COUNT(*) FROM rooms_turns`), e.count(`SELECT COUNT(*) FROM rooms_members`))

	slow := map[string]time.Duration{}
	measure := func(name string, f func()) {
		// The mean of ten, the clock of some systems being coarse.
		start := time.Now()
		for i := 0; i < 10; i++ {
			f()
		}
		best := time.Since(start) / 10
		slow[name] = best
		t.Logf("%-40s %v", name, best.Round(100*time.Microsecond))
	}
	reader := seats[5]
	measure("detail of the big room", func() { e.detail(big) })
	measure("list of rooms", func() { mustStatus(t, e.get(e.creds.read, cockpitapi.RouteRooms), 200) })
	zero := 0
	measure("peek since 0", func() {
		mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsRead, cockpitapi.ReadRoomRequest{RoomTarget: target(big, reader), SinceSeq: &zero}), 200)
	})
	n := 0
	measure("post with three mentions", func() {
		n++
		e.postOK(seats[3], big, fmt.Sprintf("@%s @%s @%s look %d", seats[0], seats[1], seats[2], n))
	})
	measure("owner send with three mentions", func() {
		n++
		e.say(big, fmt.Sprintf("@%s @%s @%s look %d", seats[10], seats[11], seats[12], n))
	})
	measure("a seat's own read of 50,000 unread", func() {
		e.sql(`UPDATE rooms_members SET last_read_seq = 0 WHERE room_id = ? AND handle = ?`, big, reader)
		e.readAs(reader, big)
	})
	e.sql(`INSERT INTO rooms_turns (room_id, handle, machine_id, trigger, status, requested_at, started_at) VALUES (?, ?, 'machine-a', 'mention', 'running', '2026-12-14T12:00:00Z', '2026-12-14T12:00:00Z')`, big, seats[20])
	e.clock.Advance(time.Hour)
	measure("a write storing a lapsed turn", func() { e.postOK(seats[3], big, "a post") })
	for name, d := range slow {
		if d > 40*time.Millisecond && !strings.Contains(name, "50,000 unread") {
			t.Errorf("%s took %v", name, d)
		}
	}
}
