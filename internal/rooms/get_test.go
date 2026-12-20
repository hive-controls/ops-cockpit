package rooms

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// richState builds a database that every kind of row of the lane is in: seats of
// both kinds, rooms open, paused and closed, messages, asks, turns in several
// states (one expired), pins, reactions and requests.
func richState(e *env) (room string, poll, t3seat string) {
	poll, t3seat = e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindT3)
	room = e.room(poll, t3seat)
	e.say(room, "@"+poll+" and @"+t3seat+" hello")
	e.postOK(poll, room, "@owner may I?")
	e.readAs(poll, room)
	txt := "pinned"
	e.post(e.tokA, cockpitapi.RouteRoomsPin, cockpitapi.PinRoomRequest{Room: room, Seat: poll, Text: &txt})
	e.post(e.tokA, cockpitapi.RouteRoomsReact, cockpitapi.ReactRoomRequest{Room: room, Seat: poll, Seq: 1, Reaction: "+1"})
	e.post(e.tokA, cockpitapi.RouteRoomsBrief, cockpitapi.BriefRoomRequest{Room: room, Seat: poll, Text: "brief"})
	e.post(e.tokA, cockpitapi.RouteRoomsRequest, cockpitapi.RequestRoomPayload{RoomTarget: target("", poll), Kind: "create", Name: "an idea room"})
	closed := e.room(poll)
	e.sql(`UPDATE rooms_rooms SET status = 'closed', closed_at = '2026-12-14T00:00:00Z' WHERE id = ?`, closed)
	paused := e.room(t3seat)
	e.sql(`UPDATE rooms_rooms SET status = 'paused', listed = 1 WHERE id = ?`, paused)
	e.sql(`INSERT INTO rooms_relays (machine_id, epoch, last_claim_at) VALUES ('machine-a', 'e1', '2026-12-14T11:59:50Z')`)
	return room, poll, t3seat
}

// TestGETsWriteNothing: every GET, with every credential that may call it, leaves
// every table of the lane as it was (no cursor, no expiry, no contact time).
func TestGETsWriteNothing(t *testing.T) {
	e := newEnv(t)
	room, poll, _ := richState(e)
	e.clock.Advance(25 * time.Minute) // the running turn has expired: a GET reports it, and stores nothing
	cookie := e.humanCookie()
	e.wakes.take()
	before := e.dump()
	paths := []string{
		cockpitapi.RouteRooms, cockpitapi.RouteRooms + "?status=closed", cockpitapi.RouteRooms + "?seat=" + poll,
		cockpitapi.RouteRoomsListed, cockpitapi.RouteRoomsRequests, cockpitapi.RouteRoomsRequests + "?status=all&seat=" + poll,
		cockpitapi.RouteRooms + "/" + room,
		cockpitapi.RouteRooms + "/" + room + cockpitapi.RoomsMessagesSuffix,
		cockpitapi.RouteRooms + "/" + room + cockpitapi.RoomsMessagesSuffix + "?since_seq=1&limit=2",
		cockpitapi.RouteRooms + "/" + room + cockpitapi.RoomsMessagesSuffix + "?before_seq=3",
	}
	for _, p := range paths {
		for _, c := range []call{{bearer: e.creds.read}, {bearer: e.tokA}, {bearer: e.creds.admin}, {cookie: cookie}} {
			c.method, c.path = "GET", p
			mustStatus(t, e.do(c), 200)
		}
	}
	if after := e.dump(); after != before {
		t.Fatalf("a GET wrote:\n%s\n--- then ---\n%s", before, after)
	}
	if got := e.wakes.take(); len(got) != 0 {
		t.Fatalf("GETs published %v", got)
	}
}

// TestAHumanReadLeavesTheSeatsUnreadUnchanged is G9: the seat's next own read
// returns what it would have returned had nobody looked.
func TestAHumanReadLeavesTheSeatsUnreadUnchanged(t *testing.T) {
	e := newEnv(t)
	a := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	e.say(room, "one")
	e.say(room, "two")
	cookie := e.humanCookie()
	for _, p := range []string{"", cockpitapi.RoomsMessagesSuffix} {
		for _, c := range []call{{bearer: e.creds.read}, {bearer: e.tokB}, {bearer: e.creds.admin}, {cookie: cookie}} {
			c.method, c.path = "GET", cockpitapi.RouteRooms+"/"+room+p
			mustStatus(t, e.do(c), 200)
		}
	}
	mustStatus(t, e.do(call{method: "GET", path: cockpitapi.RouteRooms, cookie: cookie}), 200)
	if got := texts(e.readAs(a, room).Messages); !slices.Equal(got, []string{"one", "two"}) {
		t.Fatalf("the seat's read after people looked: %q", got)
	}
	if n := e.count(`SELECT last_read_seq FROM rooms_members WHERE room_id = ? AND handle = ?`, room, a); n != 2 {
		t.Fatalf("cursor %d", n)
	}
}

// TestGETHandlersHoldNoWriteHandle: get.go calls nothing that writes. It cannot
// hold the write gate (the read handle has no Exec), and it calls none of this
// package's functions that take a transaction to change a row.
func TestGETHandlersHoldNoWriteHandle(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "get.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	writers := map[string]bool{
		"Writes": true, "Do": true, "Exec": true, "ExecContext": true, "BeginTx": true, "Begin": true, "Unguarded": true,
		"appendMessage": true, "systemLine": true, "queueTurn": true, "moveTurn": true, "expireTurns": true,
		"cancelQueued": true, "settleOwn": true, "startTurns": true, "touchSeat": true, "insertSeat": true, "take": true,
		"expireRequests": true, "takeTurnByRead": true, "write": true, "publish": true, "Publish": true,
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			name := ""
			switch fn := x.Fun.(type) {
			case *ast.Ident:
				name = fn.Name
			case *ast.SelectorExpr:
				name = fn.Sel.Name
			}
			if writers[name] {
				t.Errorf("%s: get.go calls %s, which writes", fset.Position(x.Pos()), name)
			}
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && id.Name == "sql" && x.Sel.Name == "Tx" {
				t.Errorf("%s: get.go names *sql.Tx", fset.Position(x.Pos()))
			}
		}
		return true
	})
}

// TestMessageRecordsCarryAskReactionsAndTurns.
func TestMessageRecordsCarryAskReactionsAndTurns(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a, b)
	ask := e.postOK(a, room, "@owner shall I? @"+b).Seq
	for _, r := range []struct {
		tok, seat, v string
	}{{e.tokA, a, "+1"}, {e.tokA, b, "+1"}} {
		mustStatus(t, e.post(r.tok, cockpitapi.RouteRoomsReact, cockpitapi.ReactRoomRequest{Room: room, Seat: r.seat, Seq: ask, Reaction: r.v}), 200)
	}
	var m cockpitapi.RoomMessageRecord
	for _, x := range e.transcript(room, "").Messages {
		if x.Seq == ask {
			m = x
		}
	}
	if m.Ask != cockpitapi.AskOpen || m.Up != 2 || m.Down != 0 || !slices.Equal(m.Mentions, []string{"owner", b}) || m.Body == "" {
		t.Fatalf("%+v", m)
	}
	// An owner message that does not mention the asker answers nothing; one that does, answers.
	e.say(room, "unrelated")
	e.say(room, "@"+b+" not the asker")
	for _, x := range e.transcript(room, "").Messages {
		if x.Seq == ask && x.Ask != cockpitapi.AskOpen {
			t.Fatalf("the ask is %q after messages that do not mention the asker", x.Ask)
		}
	}
	e.say(room, "yes, @"+a)
	for _, x := range e.transcript(room, "").Messages {
		if x.Seq == ask && x.Ask != cockpitapi.AskAnswered {
			t.Fatalf("the ask is %q after the owner answered it", x.Ask)
		}
	}
	if p := e.detail(room).Prompts; len(p) != 0 {
		t.Fatalf("prompts %+v after the answer", p)
	}
}

func TestListFilters(t *testing.T) {
	e := newEnv(t)
	room, poll, t3seat := richState(e)
	names := func(path string) []string {
		w := e.get(e.creds.read, path)
		mustStatus(t, w, 200)
		var out []string
		for _, r := range decode[cockpitapi.RoomListResponse](t, w).Rooms {
			out = append(out, r.ID)
		}
		return out
	}
	closed := e.count(`SELECT COUNT(*) FROM rooms_rooms WHERE status = 'closed'`)
	if all := names(cockpitapi.RouteRooms); len(all) != 3-closed || slices.Contains(all, "") {
		t.Fatalf("the open and paused rooms: %v", all)
	}
	if c := names(cockpitapi.RouteRooms + "?status=closed"); len(c) != 1 {
		t.Fatalf("closed: %v", c)
	}
	if mine := names(cockpitapi.RouteRooms + "?seat=" + t3seat); len(mine) != 2 || slices.Contains(mine, "") {
		t.Fatalf("t3 seat's rooms: %v", mine)
	}
	if mine := names(cockpitapi.RouteRooms + "?seat=" + poll); len(mine) != 1 || mine[0] != room {
		t.Fatalf("the poll seat's open rooms: %v", mine)
	}
	if mine := names(cockpitapi.RouteRooms + "?seat=nobody"); len(mine) != 0 {
		t.Fatalf("%v", mine)
	}
	if got := names(cockpitapi.RouteRoomsListed); len(got) != 1 {
		t.Fatalf("listed: %v (only the paused, listed room)", got)
	}
	refused(t, e.get(e.creds.read, cockpitapi.RouteRooms+"?status=bogus"), http.StatusBadRequest)
	w := e.get(e.creds.read, cockpitapi.RouteRooms)
	var list cockpitapi.RoomListResponse = decode[cockpitapi.RoomListResponse](t, w)
	if !strings.Contains(w.Body.String(), `"rooms":[`) || len(list.Rooms) == 0 {
		t.Fatal(w.Body.String())
	}
	for _, r := range list.Rooms {
		if r.State == "" || r.Status == "" || r.MemberCount != len(r.Members) || r.MemberCount == 0 {
			t.Errorf("room %+v: state and status are both sent, with the members", r)
		}
		for _, m := range r.Members {
			if m.State != "" || m.WakeKind != "" || m.Doing != "" || m.Handle == "" || m.MachineID == "" || m.Repo == "" {
				t.Errorf("a member in a list is plain: %+v", m)
			}
		}
	}
	if w := e.get(e.creds.read, cockpitapi.RouteRooms+"?status=closed"); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"closed"`) {
		t.Fatalf("%s", w.Body.String())
	}
	// An empty list is [], never null.
	e2 := newEnv(t)
	if w := e2.get(e2.creds.read, cockpitapi.RouteRooms); !strings.Contains(w.Body.String(), `{"rooms":[]}`) {
		t.Fatalf("empty list: %s", w.Body.String())
	}
	for _, p := range []string{cockpitapi.RouteRoomsListed, cockpitapi.RouteRoomsRequests} {
		if w := e2.get(e2.creds.read, p); !strings.Contains(w.Body.String(), `[]`) {
			t.Fatalf("empty %s: %s", p, w.Body.String())
		}
	}
}

func TestDetailCarriesSeatStateBudgetAndTurns(t *testing.T) {
	e := newEnv(t)
	p, x := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindT3)
	budget := 4
	room := decode[cockpitapi.RoomOwnerResponse](t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "detail room", Purpose: "the purpose", Members: []string{p, x}, Budget: &budget})).Room
	d := e.detail(room)
	if *d.TurnBudget != 4 || *d.TurnsUsed != 0 || d.LastSeq != 0 || d.Room.State != "quiet" || d.Room.Status != "open" || d.Room.Purpose != "the purpose" || d.Brief != nil || len(d.Turns) != 0 || len(d.Prompts) != 0 {
		t.Fatalf("a new room: %+v", d)
	}
	for _, m := range d.Members {
		if m.State != cockpitapi.SeatStateIdle || m.WakeKind == "" {
			t.Errorf("%+v", m)
		}
	}
	if len(d.Room.Members) != 2 || d.Room.Members[0].State != "" {
		t.Errorf("the room's own member list is plain: %+v", d.Room.Members)
	}
	// busy_until shows while it lasts.
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsBusy, cockpitapi.BusyRoomRequest{Seat: p, Minutes: 10}), 200)
	if m, _ := memberOf(e.detail(room), p); m.BusyUntil != "2026-12-14T12:10:00Z" {
		t.Fatalf("busy_until %q", m.BusyUntil)
	}
	e.clock.Advance(11 * time.Minute)
	if m, _ := memberOf(e.detail(room), p); m.BusyUntil != "" {
		t.Fatalf("busy_until %q after it passed", m.BusyUntil)
	}
	// A daemon that claimed a moment ago is not "not answering".
	e.sql(`INSERT INTO rooms_relays (machine_id, epoch, last_claim_at) VALUES ('machine-a', 'e', ?)`, stamp(e.clock.Now().Add(-5*time.Second)))
	e.say(room, "@"+x)
	if m, _ := memberOf(e.detail(room), x); m.State != cockpitapi.SeatStateWaking || m.StateDetail != "" {
		t.Fatalf("%+v", m)
	}
	e.clock.Advance(time.Minute)
	if m, _ := memberOf(e.detail(room), x); m.StateDetail != cockpitapi.SeatDetailDaemonSilent {
		t.Fatalf("%+v", m)
	}
}

// TestDetailKeepsEveryOpenTurnAndTheRecentEndedOnes.
func TestDetailKeepsEveryOpenTurnAndTheRecentEndedOnes(t *testing.T) {
	e := newEnv(t)
	p := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(p)
	for i := 0; i < cockpitapi.RoomRecentTurns+5; i++ {
		e.sql(`INSERT INTO rooms_turns (room_id, handle, machine_id, trigger, status, requested_at, ended_at, trigger_seq)
			VALUES (?, ?, 'machine-a', 'mention', 'silent', '2026-12-14T12:00:00Z', '2026-12-14T12:00:01Z', ?)`, room, p, i)
	}
	e.say(room, "@"+p)
	d := e.detail(room)
	if len(d.Turns) != cockpitapi.RoomRecentTurns+1 {
		t.Fatalf("%d turns, want the queued one and the %d newest ended", len(d.Turns), cockpitapi.RoomRecentTurns)
	}
	if d.Turns[0].TriggerSeq != 5 || d.Turns[len(d.Turns)-1].Status != cockpitapi.TurnQueued {
		t.Fatalf("turns %+v ... %+v", d.Turns[0], d.Turns[len(d.Turns)-1])
	}
	if !slices.IsSortedFunc(d.Turns, func(a, b cockpitapi.RoomTurn) int { return int(a.ID - b.ID) }) {
		t.Fatal("turns are in id order")
	}
}

// TestFailedTurnWaitsOnTheOwnerUntilDismissedOrSuperseded: the prompt and the seat
// state of a failed turn.
func TestFailedTurnWaitsOnTheOwner(t *testing.T) {
	e := newEnv(t)
	p := e.seat(cockpitapi.WakeKindT3)
	room := e.room(p)
	e.sql(`INSERT INTO rooms_turns (room_id, handle, machine_id, trigger, status, reason, requested_at, ended_at) VALUES (?, ?, 'machine-a', 'mention', 'failed', 'agent crashed', '2026-12-14T12:00:00Z', '2026-12-14T12:00:05Z')`, room, p)
	d := e.detail(room)
	m, _ := memberOf(d, p)
	if m.State != cockpitapi.SeatStateUnreachable || d.Room.State != cockpitapi.RoomStateWaiting || len(d.Prompts) != 1 || d.Prompts[0].Kind != cockpitapi.PromptFailed || d.Prompts[0].TurnID != d.Turns[0].ID {
		t.Fatalf("%+v %+v %q", m, d.Prompts, d.Room.State)
	}
	e.sql(`UPDATE rooms_turns SET dismissed = 1`)
	d = e.detail(room)
	if m, _ := memberOf(d, p); m.State != cockpitapi.SeatStateIdle || len(d.Prompts) != 0 || d.Room.State != cockpitapi.RoomStateQuiet {
		t.Fatalf("a dismissed failure: %+v %+v", m, d.Prompts)
	}
}
