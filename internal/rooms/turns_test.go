package rooms

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// lines is the system lines of a room's transcript.
func (e *env) lines(room string) []string {
	var out []string
	for _, m := range e.transcript(room, "?limit=200").Messages {
		if m.Kind == cockpitapi.MessageKindSystem {
			out = append(out, m.Body)
		}
	}
	return out
}

func (e *env) turnStatus(room, seat string) []string {
	var out []string
	for _, tu := range turnsOf(e.detail(room), seat) {
		out = append(out, tu.Status)
	}
	return out
}

// TestAMentionQueuesATurnAndNothingIsDelivered.
func TestAMentionQueuesATurnAndNothingIsDelivered(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindT3), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a, b)
	e.wakes.take()
	seq := e.say(room, "@"+a+" and @"+b+" look at this")
	d := e.detail(room)
	if len(d.Turns) != 2 || *d.TurnsUsed != 0 || d.Room.State != cockpitapi.RoomStateWorking {
		t.Fatalf("turns %+v, used %d, state %q: the owner's mentions queue two turns and spend nothing", d.Turns, *d.TurnsUsed, d.Room.State)
	}
	for _, tu := range d.Turns {
		if tu.Status != cockpitapi.TurnQueued || tu.Trigger != cockpitapi.TurnTriggerMention || tu.TriggerSeq != seq || tu.Room != room || tu.RequestedAt == "" || tu.StartedAt != "" || tu.EndedAt != "" {
			t.Errorf("turn %+v", tu)
		}
	}
	if !slices.Equal(e.lines(room), []string{"Waking @" + a, "Waking @" + b}) {
		t.Fatalf("lines %q", e.lines(room))
	}
	for _, m := range d.Members {
		if m.State != cockpitapi.SeatStateWaking {
			t.Errorf("%s is %q, want waking (a queued turn is not working)", m.Handle, m.State)
		}
		want := cockpitapi.SeatDetailDaemonSilent // nothing claims in this slice
		if m.Handle == b {
			want = cockpitapi.SeatDetailNotChecking
		}
		if m.StateDetail != want {
			t.Errorf("%s detail %q, want %q", m.Handle, m.StateDetail, want)
		}
	}
	// One rooms event for the room, one relay event (a t3 seat's turn).
	if got := e.wakes.take(); !slices.Equal(got, []string{"rooms:" + room, "relay:"}) {
		t.Fatalf("events %v", got)
	}
	// A poll seat's turn alone does not wake a relay.
	e.say(room, "@"+b)
	if got := e.wakes.take(); !slices.Equal(got, []string{"rooms:" + room}) {
		t.Fatalf("events %v: a poll seat's turn wakes no relay", got)
	}
}

func TestASecondMentionFolds(t *testing.T) {
	e := newEnv(t)
	a := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	e.say(room, "@"+a+" one")
	e.say(room, "@"+a+" two")
	if got := e.turnStatus(room, a); !slices.Equal(got, []string{cockpitapi.TurnQueued}) {
		t.Fatalf("turns %v, want one queued", got)
	}
	if !slices.Equal(e.lines(room), []string{"Waking @" + a, "@" + a + " already has a turn waiting"}) {
		t.Fatalf("lines %q", e.lines(room))
	}
}

func TestIneligibleMentionsStartNothing(t *testing.T) {
	e := newEnv(t)
	muted, left, ok := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(muted, left, ok)
	e.sql(`UPDATE rooms_members SET muted = 1 WHERE room_id = ? AND handle = ?`, room, muted)
	e.sql(`UPDATE rooms_members SET left_at = '2026-12-14T00:00:00Z' WHERE room_id = ? AND handle = ?`, room, left)
	e.say(room, "@"+muted+" @"+left+" @"+ok)
	d := e.detail(room)
	if len(d.Turns) != 1 || d.Turns[0].Seat != ok || *d.TurnsUsed != 0 {
		t.Fatalf("turns %+v: only the eligible seat gets one", d.Turns)
	}
	want := []string{"@" + muted + " was not woken: is muted", "@" + left + " was not woken: is not in the room", "Waking @" + ok}
	if got := e.lines(room); !slices.Equal(got, want) {
		t.Fatalf("lines %q\nwant %q", got, want)
	}
	// A seat's message mentioning the ineligible spends no budget either.
	e.postOK(ok, room, "@"+muted+" @"+left)
	if used := *e.detail(room).TurnsUsed; used != 0 {
		t.Fatalf("budget used %d", used)
	}
	// A seat with no session cannot be woken.
	e.sql(`UPDATE rooms_seats SET wake_address = '', session_id = '' WHERE handle = ?`, ok)
	e.sql(`UPDATE rooms_turns SET status = 'cancelled', ended_at = '2026-12-14T00:00:00Z' WHERE handle = ?`, ok)
	e.say(room, "@"+ok)
	if got := e.lines(room); got[len(got)-1] != "@"+ok+" was not woken: has no session to wake" {
		t.Fatalf("lines %q", got)
	}
	if m, _ := memberOf(e.detail(room), ok); m.State != cockpitapi.SeatStateEmpty {
		t.Fatalf("a seat with no session is %q, want empty", m.State)
	}
}

func TestAPausedRoomRecordsAndStartsNothing(t *testing.T) {
	e := newEnv(t)
	a := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	e.sql(`UPDATE rooms_rooms SET status = 'paused' WHERE id = ?`, room)
	e.say(room, "@"+a+" while paused")
	e.postOK(a, room, "@"+a+" a self mention")
	d := e.detail(room)
	if len(d.Turns) != 0 || len(e.lines(room)) != 0 || d.Room.State != cockpitapi.RoomStatePaused || d.Room.Status != cockpitapi.RoomStatusPaused {
		t.Fatalf("turns %+v lines %q state %q", d.Turns, e.lines(room), d.Room.State)
	}
	if n := len(e.transcript(room, "").Messages); n != 2 {
		t.Fatalf("%d messages recorded, want 2", n)
	}
}

// TestBudget: a seat-started turn spends one, a refused one marks the room as
// waiting on the owner, the owner's message resets it, and neither a fold nor an
// owner mention spends.
func TestBudget(t *testing.T) {
	e := newEnv(t)
	a, b, c, d := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	budget := 2
	w := e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "budget room", Members: []string{a, b, c, d}, Budget: &budget})
	room := decode[cockpitapi.RoomOwnerResponse](t, w).Room
	used := func() int { return *e.detail(room).TurnsUsed }

	e.postOK(a, room, "@"+b)
	e.postOK(a, room, "@"+b+" again") // folds: no spend
	if used() != 1 {
		t.Fatalf("used %d, want 1 (a fold spends nothing)", used())
	}
	e.postOK(a, room, "@"+c)
	if used() != 2 {
		t.Fatalf("used %d, want 2", used())
	}
	if st := e.detail(room).Room.State; st != cockpitapi.RoomStateWorking {
		t.Fatalf("state %q", st)
	}
	got := e.postOK(a, room, "@"+d)
	if len(got.Started) != 0 || len(got.Notes) != 1 || !strings.Contains(got.Notes[0], "the turn budget is spent") {
		t.Fatalf("a refused turn: %+v", got)
	}
	det := e.detail(room)
	if used() != 2 || len(turnsOf(det, d)) != 0 || det.Room.State != cockpitapi.RoomStateWaiting || det.Room.WaitingReason == "" {
		t.Fatalf("after the refusal: used %d, d's turns %v, state %q (%q)", used(), turnsOf(det, d), det.Room.State, det.Room.WaitingReason)
	}
	if p := det.Prompts; len(p) != 1 || p[0].Kind != cockpitapi.PromptBudget || p[0].Seat != d {
		t.Fatalf("prompts %+v", p)
	}
	// The owner's message resets the budget and the refusal; its mention spends nothing.
	e.say(room, "carry on @"+d)
	det = e.detail(room)
	if used() != 0 || len(det.Prompts) != 0 || len(turnsOf(det, d)) != 1 {
		t.Fatalf("after the owner spoke: used %d prompts %+v d's turns %v", used(), det.Prompts, turnsOf(det, d))
	}
	if *det.TurnBudget != 2 {
		t.Fatalf("budget %d", *det.TurnBudget)
	}
	// A room of budget 0 lets seats start nothing, and the owner everything.
	zero := 0
	z := decode[cockpitapi.RoomOwnerResponse](t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "zero room", Members: []string{a, b}, Budget: &zero})).Room
	if got := e.postOK(a, z, "@"+b); len(got.Started) != 0 {
		t.Fatalf("a seat started a turn in a room of budget 0: %+v", got)
	}
	e.say(z, "@"+b)
	if s := e.turnStatus(z, b); !slices.Equal(s, []string{cockpitapi.TurnQueued}) {
		t.Fatalf("turns of b: %v", s)
	}
}

func TestOnlyTheFirstEightMentionsStartTurns(t *testing.T) {
	e := newEnv(t)
	var seats []string
	var mention strings.Builder
	for i := 0; i < cockpitapi.RoomMaxMentions+2; i++ {
		s := e.seat(cockpitapi.WakeKindPoll)
		seats = append(seats, s)
		mention.WriteString("@" + s + " ")
	}
	room := e.room(seats...)
	e.say(room, mention.String())
	d := e.detail(room)
	if len(d.Turns) != cockpitapi.RoomMaxMentions {
		t.Fatalf("%d turns, want %d", len(d.Turns), cockpitapi.RoomMaxMentions)
	}
	for _, s := range seats[cockpitapi.RoomMaxMentions:] {
		if len(turnsOf(d, s)) != 0 {
			t.Fatalf("%s got a turn past the cap", s)
		}
	}
	lines := e.lines(room)
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, "Only the first 8 mentions start turns") {
		t.Fatalf("lines %q: the cap is said", lines)
	}
}

// TestASeatsOwnActsSettleItsTurns walks the poll and t3 paths of one seat.
func TestASeatsOwnActsSettleItsTurns(t *testing.T) {
	e := newEnv(t)
	p, x := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindT3)
	room := e.room(p, x)
	status := func(seat string) []string { return e.turnStatus(room, seat) }

	// poll: a read starts the turn, a post ends it as replied.
	e.say(room, "@"+p+" one")
	e.readAs(p, room)
	if got := status(p); !slices.Equal(got, []string{cockpitapi.TurnRunning}) {
		t.Fatalf("after the read: %v", got)
	}
	if m, _ := memberOf(e.detail(room), p); m.State != cockpitapi.SeatStateWorking {
		t.Fatalf("a running turn is %q", m.State)
	}
	e.postOK(p, room, "done")
	if got := status(p); !slices.Equal(got, []string{cockpitapi.TurnReplied}) {
		t.Fatalf("after the post: %v", got)
	}
	// poll: a pass ends a queued turn silent, and a running one too.
	e.say(room, "@"+p+" two")
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsPass, target(room, p)), 200)
	e.say(room, "@"+p+" three")
	e.readAs(p, room)
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsPass, target(room, p)), 200)
	if got := status(p); !slices.Equal(got[1:], []string{cockpitapi.TurnSilent, cockpitapi.TurnSilent}) {
		t.Fatalf("after two passes: %v", got)
	}
}

func TestAPollTurnWithNothingUnreadIsSkipped(t *testing.T) {
	e := newEnv(t)
	p := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(p)
	e.say(room, "@"+p+" hello")
	e.readAs(p, room)                                                              // takes the message and the turn
	e.postOK(p, room, "ok")                                                        // replied
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsPass, target(room, p)), 200) // a pass with no turn is harmless
	// No route queues a turn for a seat with nothing unread; the database does.
	e.sql(`INSERT INTO rooms_turns (room_id, handle, machine_id, trigger, requested_at) VALUES (?, ?, 'machine-a', 'mention', '2026-12-14T12:00:00Z')`, room, p)
	e.readAs(p, room)
	got := turnsOf(e.detail(room), p)
	last := got[len(got)-1]
	if last.Status != cockpitapi.TurnSkipped || last.Reason == "" || last.EndedAt == "" {
		t.Fatalf("a turn with nothing unread: %+v", last)
	}
}

func TestATurnOfAT3SeatIsLeftToItsRelay(t *testing.T) {
	e := newEnv(t)
	x := e.seat(cockpitapi.WakeKindT3)
	room := e.room(x)
	e.say(room, "@"+x+" go")
	e.readAs(x, room) // a read does not start a relay turn
	if got := e.turnStatus(room, x); !slices.Equal(got, []string{cockpitapi.TurnQueued}) {
		t.Fatalf("after the read: %v", got)
	}
	e.postOK(x, room, "spontaneous reply") // an own post answers a turn that waits
	if got := e.turnStatus(room, x); !slices.Equal(got, []string{cockpitapi.TurnReplied}) {
		t.Fatalf("after the post: %v", got)
	}
	// A running relay turn is not ended by a post: its relay reports.
	e.say(room, "@"+x+" again")
	e.sql(`UPDATE rooms_turns SET status = 'running', started_at = '2026-12-14T12:00:00Z' WHERE status = 'queued'`)
	e.postOK(x, room, "still running")
	if got := e.turnStatus(room, x); got[len(got)-1] != cockpitapi.TurnRunning {
		t.Fatalf("a t3 post ended its running turn: %v", got)
	}
}

func TestARunningTurnElsewhereKeepsTheTurnQueued(t *testing.T) {
	e := newEnv(t)
	p := e.seat(cockpitapi.WakeKindPoll)
	r1, r2 := e.room(p), e.room(p)
	e.say(r1, "@"+p+" first")
	e.say(r2, "@"+p+" second")
	e.readAs(p, r1)
	e.readAs(p, r2) // cannot start a second running turn
	if a, b := e.turnStatus(r1, p), e.turnStatus(r2, p); !slices.Equal(a, []string{"running"}) || !slices.Equal(b, []string{"queued"}) {
		t.Fatalf("turns: %v and %v; one running turn per seat", a, b)
	}
	e.postOK(p, r1, "done")
	if st := e.turnStatus(r1, p); st[0] != "replied" {
		t.Fatalf("%v", st)
	}
	e.say(r2, "more @"+p)
	e.readAs(p, r2)
	if b := e.turnStatus(r2, p); b[0] != "running" {
		t.Fatalf("after the first turn ended: %v", b)
	}
}

func TestLeavingCancelsTheQueuedTurn(t *testing.T) {
	e := newEnv(t)
	p := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(p)
	e.say(room, "@"+p)
	w := e.post(e.tokA, cockpitapi.RouteRoomsLeave, target(room, p))
	mustStatus(t, w, 200)
	got := turnsOf(e.detail(room), p)
	if len(got) != 1 || got[0].Status != cockpitapi.TurnCancelled || got[0].Reason != "the seat left the room" {
		t.Fatalf("turns %+v", got)
	}
	if _, ok := memberOf(e.detail(room), p); ok {
		t.Fatal("a seat that left is listed as a member")
	}
	// A seat that left cannot post or read, and gets no turn.
	refused(t, e.postAs(p, room, "x"), http.StatusForbidden)
	e.say(room, "@"+p+" gone")
	if got := e.lines(room); got[len(got)-1] != "@"+p+" was not woken: is not in the room" {
		t.Fatalf("lines %q", got)
	}
	// It rejoins by itself; the owner added it, so the seat may.
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsJoin, target(room, p)), 200)
	if _, ok := memberOf(e.detail(room), p); !ok {
		t.Fatal("the seat did not rejoin")
	}
}

// TestTheDatabaseKeepsTheTurnInvariants: the unique indexes refuse what the
// code never does.
func TestTheDatabaseKeepsTheTurnInvariants(t *testing.T) {
	e := newEnv(t)
	a := e.seat(cockpitapi.WakeKindPoll)
	r1, r2 := e.room(a), e.room(a)
	ins := func(room, status string) error {
		started := "NULL"
		ended := "NULL"
		if status == "running" {
			started = "'2026-12-14T12:00:00Z'"
		}
		if status == "replied" {
			ended = "'2026-12-14T12:00:00Z'"
		}
		_, err := e.db.Unguarded().Exec(`INSERT INTO rooms_turns (room_id, handle, machine_id, trigger, status, requested_at, started_at, ended_at)
			VALUES (?, ?, 'machine-a', 'mention', ?, '2026-12-14T12:00:00Z', `+started+`, `+ended+`)`, room, a, status)
		return err
	}
	if err := ins(r1, "queued"); err != nil {
		t.Fatal(err)
	}
	if err := ins(r1, "queued"); err == nil {
		t.Error("two queued turns for one seat in one room")
	}
	if err := ins(r2, "queued"); err != nil {
		t.Errorf("a queued turn in another room: %v", err)
	}
	if err := ins(r1, "replied"); err != nil {
		t.Errorf("an ended turn: %v", err)
	}
	if err := ins(r1, "running"); err != nil {
		t.Fatal(err)
	}
	if err := ins(r2, "running"); err == nil {
		t.Error("two running turns for one seat")
	}
	if err := ins(r1, "running"); err == nil {
		t.Error("two running turns for one seat in one room")
	}
}

// TestLazyExpiry: a turn that ran for more than 20 minutes reads as failed on a
// GET (which writes nothing) and is stored by the next write that touches the room.
func TestLazyExpiry(t *testing.T) {
	e := newEnv(t)
	p, q := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(p, q)
	e.say(room, "@"+p+" start")
	e.readAs(p, room)
	e.clock.Advance(20 * time.Minute)
	if got := e.turnStatus(room, p); !slices.Equal(got, []string{"running"}) {
		t.Fatalf("at 20 minutes: %v", got)
	}
	e.clock.Advance(time.Second)
	before := e.dump()
	d := e.detail(room)
	tu := turnsOf(d, p)[0]
	if tu.Status != cockpitapi.TurnFailed || tu.Reason != "no result in time" || tu.EndedAt == "" {
		t.Fatalf("an expired turn reads %+v", tu)
	}
	if m, _ := memberOf(d, p); m.State != cockpitapi.SeatStateUnreachable {
		t.Fatalf("the seat of an expired turn is %q", m.State)
	}
	if len(d.Prompts) != 1 || d.Prompts[0].Kind != cockpitapi.PromptFailed || d.Prompts[0].Seat != p || d.Prompts[0].TurnID != tu.ID || d.Room.State != cockpitapi.RoomStateWaiting {
		t.Fatalf("prompts %+v state %q", d.Prompts, d.Room.State)
	}
	if lst := e.get(e.creds.read, cockpitapi.RouteRooms); lst.Code != 200 || !strings.Contains(lst.Body.String(), `"state":"waiting"`) {
		t.Fatalf("the list reads the room as waiting: %s", lst.Body.String())
	}
	e.transcript(room, "")
	if e.dump() != before {
		t.Fatal("a GET stored the expiry")
	}
	if got := e.count(`SELECT COUNT(*) FROM rooms_turns WHERE status = 'running'`); got != 1 {
		t.Fatalf("%d running turns stored", got)
	}
	// A write that touches the room stores it.
	e.postOK(q, room, "someone else posts")
	if got := e.count(`SELECT COUNT(*) FROM rooms_turns WHERE status = 'failed' AND reason = 'no result in time'`); got != 1 {
		t.Fatalf("the next write did not store the expiry (%d)", got)
	}
	if got := e.count(`SELECT COUNT(*) FROM rooms_turns WHERE status = 'running'`); got != 0 {
		t.Fatalf("%d running turns after the expiry was stored", got)
	}
	// The seat is free to run another turn, and the failure stops waiting on the
	// owner once the seat has a later turn.
	e.say(room, "@"+p+" again")
	if det := e.detail(room); len(det.Prompts) != 0 {
		t.Fatalf("prompts %+v: a later turn of the seat supersedes its failed one", det.Prompts)
	}
	e.readAs(p, room)
	if got := e.turnStatus(room, p); got[len(got)-1] != "running" {
		t.Fatalf("%v", got)
	}
}

// TestConcurrentPosts: posts from two machines at once to one room are all stored
// with distinct, consecutive seqs, and mentions of one seat leave at most one
// queued turn. Run with -race.
func TestConcurrentPosts(t *testing.T) {
	e := newEnv(t)
	target1 := e.seat(cockpitapi.WakeKindPoll)
	a := e.seatOn(e.tokA, "machine-a", cockpitapi.WakeKindPoll)
	b := e.seatOn(e.tokB, "machine-b", cockpitapi.WakeKindPoll)
	room := e.room(a, b, target1)
	const per = 25
	type res struct {
		seq int
		err string
	}
	out := make(chan res, 2*per)
	done := make(chan struct{})
	run := func(tok, seat string) {
		for i := 0; i < per; i++ {
			req := cockpitapi.PostRoomRequest{RoomTarget: target(room, seat), ID: seat + "-" + strconv.Itoa(i), Text: "@" + target1 + " hello " + strconv.Itoa(i), Doing: "racing"}
			w := e.post(tok, cockpitapi.RouteRoomsPost, req)
			if w.Code != 200 {
				out <- res{err: w.Body.String()}
				continue
			}
			var r cockpitapi.PostRoomResponse
			if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
				out <- res{err: err.Error()}
				continue
			}
			out <- res{seq: r.Seq}
		}
		done <- struct{}{}
	}
	go run(e.tokA, a)
	go run(e.tokB, b)
	<-done
	<-done
	close(out)
	posts := map[int]bool{}
	for r := range out {
		if r.err != "" {
			t.Fatalf("a post failed: %s", r.err)
		}
		if posts[r.seq] {
			t.Fatalf("seq %d answered twice", r.seq)
		}
		posts[r.seq] = true
	}
	if len(posts) != 2*per {
		t.Fatalf("%d posts stored", len(posts))
	}
	tr := e.transcript(room, "?limit=200")
	// Every seq 1..last exists exactly once: the posts, plus the system lines of the folds.
	for i, m := range tr.Messages {
		if m.Seq != i+1 {
			t.Fatalf("message %d has seq %d: the seqs are not consecutive", i, m.Seq)
		}
	}
	for s := range posts {
		if s < 1 || s > tr.LastSeq {
			t.Fatalf("seq %d outside 1..%d", s, tr.LastSeq)
		}
	}
	if got := e.count(`SELECT COUNT(*) FROM rooms_turns WHERE room_id = ? AND handle = ? AND status = 'queued'`, room, target1); got != 1 {
		t.Fatalf("%d queued turns for one seat, want 1", got)
	}
	folds := 0
	for _, l := range e.lines(room) {
		if l == "@"+target1+" already has a turn waiting" {
			folds++
		}
	}
	if folds != 2*per-1 {
		t.Fatalf("%d fold lines, want %d", folds, 2*per-1)
	}
}
