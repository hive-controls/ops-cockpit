package rooms

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Timed discussions (contract 1.8, rooms.discussion). The clock is the test's:
// the ends by time and by absence are moved to, not waited for.

// ---- helpers ------------------------------------------------------------

// discussAs is the action discuss by a person signed in to the Cockpit (person)
// or with the admin token.
func (e *env) discussAs(room string, minutes *int, person bool) *httptest.ResponseRecorder {
	e.t.Helper()
	req := ownerReq{Room: room, Minutes: minutes}
	if person {
		return e.asPerson(cockpitapi.RoomOwnerDiscuss, req)
	}
	return e.owner(cockpitapi.RoomOwnerDiscuss, req)
}

// discuss is a person's discuss; it must answer 200.
func (e *env) discuss(room string, minutes int) {
	e.t.Helper()
	mustStatus(e.t, e.discussAs(room, &minutes, true), http.StatusOK)
}

// personSay is an owner message from a person signed in to the Cockpit.
func (e *env) personSay(room, text string) int {
	e.t.Helper()
	w := e.asPerson(cockpitapi.RoomOwnerSend, ownerReq{Room: room, Text: text, ID: e.uniq("say")})
	mustStatus(e.t, w, http.StatusOK)
	return decode[cockpitapi.RoomOwnerResponse](e.t, w).Seq
}

// disc is the room's latest discussion as its detail shows it.
func (e *env) disc(room string) *cockpitapi.RoomDiscussion {
	e.t.Helper()
	return e.detail(room).Room.Discussion
}

// discOf is disc, required to be there.
func (e *env) discOf(room string) cockpitapi.RoomDiscussion {
	e.t.Helper()
	d := e.disc(room)
	if d == nil {
		e.t.Fatalf("room %s has no discussion", room)
	}
	return *d
}

// peek is the seat's peek at the room (since 0): it moves no cursor and starts no turn.
func (e *env) peek(seat, room string) cockpitapi.ReadRoomResponse {
	e.t.Helper()
	w := e.post(e.tokA, cockpitapi.RouteRoomsRead, cockpitapi.ReadRoomRequest{RoomTarget: target(room, seat), SinceSeq: ptr(0)})
	mustStatus(e.t, w, http.StatusOK)
	return decode[cockpitapi.ReadRoomResponse](e.t, w)
}

// queuedTurn is the seat's queued turn in the room's detail.
func queuedTurn(d cockpitapi.RoomDetailResponse, seat string) (cockpitapi.RoomTurn, bool) {
	for _, t := range d.Turns {
		if t.Seat == seat && t.Status == cockpitapi.TurnQueued {
			return t, true
		}
	}
	return cockpitapi.RoomTurn{}, false
}

// plainDiscussionTurns counts the room's stored plain discussion turns that are queued.
func (e *env) plainDiscussionTurns(room string) int {
	e.t.Helper()
	return e.count(`SELECT COUNT(*) FROM rooms_turns WHERE room_id = ? AND discussion = 1 AND status = 'queued'`, room)
}

// lastSystem is the room's newest system line.
func (e *env) lastSystem(room string) string {
	e.t.Helper()
	sys := e.systemBodies(room)
	if len(sys) == 0 {
		e.t.Fatalf("room %s has no system line", room)
	}
	return sys[len(sys)-1]
}

// ---- the rule of when a discussion is active ---------------------------------

func TestWhenADiscussionIsActive(t *testing.T) {
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	on := discRow{Until: stamp(at.Add(30 * time.Minute)), AwayAt: stamp(at.Add(15 * time.Minute)), Turns: 3}
	with := func(f func(*discRow)) discRow { d := on; f(&d); return d }
	for _, c := range []struct {
		name   string
		d      discRow
		now    time.Time
		active bool
		reason string
		ended  time.Time
	}{
		{"never had one", discRow{}, at, false, "", time.Time{}},
		{"active", on, at.Add(14 * time.Minute), true, "", time.Time{}},
		{"the away limit came first", on, at.Add(20 * time.Minute), false, cockpitapi.DiscussionEndedAway, at.Add(15 * time.Minute)},
		{"ends at AwayAt itself", on, at.Add(15 * time.Minute), false, cockpitapi.DiscussionEndedAway, at.Add(15 * time.Minute)},
		{"both passed: the time came first", with(func(d *discRow) { d.AwayAt = stamp(at.Add(40 * time.Minute)) }), at.Add(50 * time.Minute),
			false, cockpitapi.DiscussionEndedTime, at.Add(30 * time.Minute)},
		{"both passed: absence came first", on, at.Add(50 * time.Minute), false, cockpitapi.DiscussionEndedAway, at.Add(15 * time.Minute)},
		{"a tie is the time", with(func(d *discRow) { d.AwayAt = d.Until }), at.Add(30 * time.Minute), false, cockpitapi.DiscussionEndedTime, at.Add(30 * time.Minute)},
		{"the ceiling", with(func(d *discRow) { d.Turns = cockpitapi.RoomMaxDiscussionTurns }), at, false, cockpitapi.DiscussionEndedTurns, at},
		{"one below the ceiling", with(func(d *discRow) { d.Turns = cockpitapi.RoomMaxDiscussionTurns - 1 }), at, true, "", time.Time{}},
		{"a stored end", with(func(d *discRow) { d.Ended, d.EndedAt = cockpitapi.DiscussionEndedOff, stamp(at.Add(time.Minute)) }), at.Add(2 * time.Minute),
			false, cockpitapi.DiscussionEndedOff, at.Add(time.Minute)},
	} {
		active, reason, ended := discussionState(c.d, c.now)
		if active != c.active || reason != c.reason || !ended.Equal(c.ended) {
			t.Errorf("%s: discussionState = %v %q %v, want %v %q %v", c.name, active, reason, ended, c.active, c.reason, c.ended)
		}
	}
	// A plain discussion turn lapses at the end; an earlier idle lapse wins.
	q := turnRow{Status: cockpitapi.TurnQueued, Requested: stamp(at), Disc: true, RoomDisc: on}
	if ev, reason, when, ok := lapse(q, at.Add(20*time.Minute)); !ok || ev != evCancel || reason != reasonDiscussionEnded || !when.Equal(at.Add(15*time.Minute)) {
		t.Errorf("a plain discussion turn after the end lapses as %v %q %v %v", ev, reason, when, ok)
	}
	if _, _, _, ok := lapse(q, at.Add(10*time.Minute)); ok {
		t.Error("a plain discussion turn lapsed while its discussion is active")
	}
	q.Disc = false
	if _, _, _, ok := lapse(q, at.Add(20*time.Minute)); ok {
		t.Error("a mention turn lapsed at the end of the discussion: only plain discussion turns do")
	}
}

// ---- discuss --------------------------------------------------------------------

// TestDiscussAnswersInTheContractsOrder: the tier (machine, machine-bound and read
// 403), a room that does not exist (404, before minutes is judged), minutes
// missing or out of range (400), a closed room (409, whatever minutes and the tier
// are), minutes above 0 from the admin tier (403, saying a discussion starts in the
// browser), and a paused room (409 for minutes above 0, in effect for 0). Nothing
// is stored for a refusal.
func TestDiscussAnswersInTheContractsOrder(t *testing.T) {
	e := newEnv(t)
	a := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	thirty, zero, below, over := 30, 0, -1, cockpitapi.RoomMaxDiscussionMinutes+1
	body := ownerReq{Room: room, Minutes: &thirty}
	before := e.dump()
	for name, tok := range map[string]string{"machine": e.creds.mach, "machine-bound": e.tokA, "read": e.creds.read} {
		if w := e.post(tok, cockpitapi.RouteRoomsOwner+"/"+cockpitapi.RoomOwnerDiscuss, body); w.Code != http.StatusForbidden {
			t.Errorf("the %s tier's discuss answered %d, want 403", name, w.Code)
		}
	}
	refused(t, e.discussAs("no-such-room", nil, true), http.StatusNotFound)
	refused(t, e.discussAs(room, nil, true), http.StatusBadRequest)
	refused(t, e.discussAs(room, &below, true), http.StatusBadRequest)
	refused(t, e.discussAs(room, &over, true), http.StatusBadRequest)
	if b := refused(t, e.discussAs(room, &thirty, false), http.StatusForbidden); !strings.Contains(b.Error, "browser") {
		t.Errorf("the admin tier's start was refused with %q, want an error that says a discussion starts in the browser", b.Error)
	}
	refused(t, e.discussAs(room, &over, false), http.StatusBadRequest) // 400 comes before the admin tier's 403
	if e.dump() != before {
		t.Error("a refused discuss stored something")
	}
	paused := e.room(a)
	e.ownerOK(cockpitapi.RoomOwnerPause, ownerReq{Room: paused, On: ptr(true)})
	refused(t, e.discussAs(paused, &thirty, false), http.StatusForbidden) // the admin tier's 403 comes before the paused room's 409
	if b := refused(t, e.discussAs(paused, &thirty, true), http.StatusConflict); !strings.Contains(b.Error, "paused") {
		t.Errorf("a start in a paused room was refused with %q", b.Error)
	}
	before = e.dump()
	mustStatus(t, e.discussAs(paused, &zero, true), http.StatusOK)
	mustStatus(t, e.discussAs(paused, &zero, false), http.StatusOK)
	if e.dump() != before || e.disc(paused) != nil {
		t.Error("discuss with minutes 0 in a paused room with no discussion changed something")
	}
	closed := e.room(a)
	e.ownerOK(cockpitapi.RoomOwnerClose, ownerReq{Room: closed})
	refused(t, e.discussAs(closed, &zero, false), http.StatusConflict)
	refused(t, e.discussAs(closed, &thirty, false), http.StatusConflict) // the closed room's 409 comes before the admin tier's 403
	refused(t, e.discussAs(closed, &thirty, true), http.StatusConflict)
}

// TestTheAdminTokenCannotStartOrExtendADiscussion: only a person signed in to the
// Cockpit starts or extends one (every bearer token on the owner's machine can be
// read by its agents); the admin tier may end one.
func TestTheAdminTokenCannotStartOrExtendADiscussion(t *testing.T) {
	e := newEnv(t)
	a := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	thirty, ninety, zero := 30, 90, 0
	before := e.dump()
	refused(t, e.discussAs(room, &thirty, false), http.StatusForbidden)
	if e.dump() != before || e.disc(room) != nil {
		t.Fatal("the admin tier's refused start stored something")
	}
	e.discuss(room, 30)
	started := e.discOf(room)
	before = e.dump()
	e.clock.Advance(time.Minute)
	refused(t, e.discussAs(room, &ninety, false), http.StatusForbidden)
	if e.dump() != before || e.discOf(room).Until != started.Until {
		t.Fatal("the admin tier's refused extension changed the discussion")
	}
	mustStatus(t, e.discussAs(room, &zero, false), http.StatusOK)
	if d := e.discOf(room); d.EndedReason != cockpitapi.DiscussionEndedOff {
		t.Errorf("the admin tier's end left %+v", d)
	}
}

// TestASeatOrALeadCannotStartADiscussion: a seat, the room's lead included, holds a
// machine token, and every owner action from the machine tier is 403.
func TestASeatOrALeadCannotStartADiscussion(t *testing.T) {
	e := newEnv(t)
	lead, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(lead, b)
	e.ownerOK(cockpitapi.RoomOwnerSetLead, ownerReq{Room: room, Seat: lead})
	thirty := 30
	for _, tok := range []string{e.tokA, e.tokB, e.creds.mach} {
		refused(t, e.post(tok, cockpitapi.RouteRoomsOwner+"/"+cockpitapi.RoomOwnerDiscuss, ownerReq{Room: room, Minutes: &thirty, Seat: lead}), http.StatusForbidden)
	}
	if e.disc(room) != nil {
		t.Error("a seat's discuss started a discussion")
	}
	// A seat's post that says it starts one starts nothing.
	e.postOK(lead, room, "starting a discussion now, everyone join")
	if e.disc(room) != nil || len(queuedSeats(e.detail(room))) != 0 {
		t.Error("a lead's post started a discussion")
	}
}

// TestADiscussionStartsExtendsAndEnds: a start sets until and away_at, turns_used
// 0, and writes one line naming the end time; an extension moves until, keeps
// turns_used and moves away_at, with one line; minutes 0 ends it with one line
// that says why and how many seat turns are left; a second 0 is in effect.
func TestADiscussionStartsExtendsAndEnds(t *testing.T) {
	e := newEnv(t)
	a, b, c := e.seatNamed("alpha"), e.seatNamed("bravo"), e.seatNamed("charlie")
	room := e.room(a, b, c)
	start := e.clock.Now()
	lines := len(e.systemBodies(room))
	e.discuss(room, 30)
	d := e.discOf(room)
	if d.Until != stamp(start.Add(30*time.Minute)) || d.AwayAt != stamp(start.Add(15*time.Minute)) || d.TurnsUsed != 0 || d.EndedReason != "" {
		t.Fatalf("a 30-minute discussion just started reads %+v", d)
	}
	sys := e.systemBodies(room)
	if len(sys) != lines+1 || !strings.Contains(sys[len(sys)-1], d.Until) {
		t.Fatalf("a start wrote %q, want one line naming %s", sys[lines:], d.Until)
	}
	e.postOK(a, room, "a thought for everyone")
	if got := e.discOf(room).TurnsUsed; got != 2 {
		t.Fatalf("one post gave turns_used %d, want 2", got)
	}

	e.clock.Advance(10 * time.Minute)
	lines = len(e.systemBodies(room))
	e.discuss(room, 90)
	ext := e.discOf(room)
	now := e.clock.Now()
	if ext.Until != stamp(now.Add(90*time.Minute)) || ext.TurnsUsed != 2 || ext.AwayAt != stamp(now.Add(15*time.Minute)) || ext.EndedReason != "" {
		t.Errorf("an extension reads %+v, want until %s, turns_used kept at 2, away_at %s", ext, stamp(now.Add(90*time.Minute)), stamp(now.Add(15*time.Minute)))
	}
	if sys := e.systemBodies(room); len(sys) != lines+1 || !strings.Contains(sys[len(sys)-1], ext.Until) {
		t.Errorf("an extension wrote %q, want one line naming %s", sys[lines:], ext.Until)
	}
	e.discuss(room, 5)
	if short := e.discOf(room); short.Until != stamp(now.Add(5*time.Minute)) || short.TurnsUsed != 2 {
		t.Errorf("shortening reads %+v", short)
	}

	lines = len(e.systemBodies(room))
	e.discuss(room, 0)
	end := e.discOf(room)
	if end.EndedReason != cockpitapi.DiscussionEndedOff || end.TurnsUsed != 2 {
		t.Errorf("an end reads %+v", end)
	}
	if sys := e.systemBodies(room); len(sys) != lines+1 || !strings.Contains(sys[len(sys)-1], "turned it off") || !strings.Contains(sys[len(sys)-1], "6 of 6") {
		t.Errorf("an end wrote %q, want one line saying why and that 6 of 6 seat turns are left", sys[lines:])
	}
	if n := e.plainDiscussionTurns(room); n != 0 {
		t.Errorf("%d plain discussion turns are still queued after the end", n)
	}
	before := e.dump()
	e.discuss(room, 0)
	if e.dump() != before {
		t.Error("ending a discussion that is not on changed something")
	}
	// A new start is a new discussion: its turns start at 0.
	e.discuss(room, 30)
	if d := e.discOf(room); d.TurnsUsed != 0 || d.EndedReason != "" {
		t.Errorf("a new start reads %+v", d)
	}
}

// TestAnExtensionDoesNotResetTurnsUsed: extending gives back no turn, so a run of
// extensions cannot pass the ceiling.
func TestAnExtensionDoesNotResetTurnsUsed(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a, b)
	e.discuss(room, 30)
	e.sql(`UPDATE rooms_rooms SET discussion_turns = 41 WHERE id = ?`, room)
	for i := 0; i < 3; i++ {
		e.clock.Advance(time.Minute)
		e.discuss(room, cockpitapi.RoomMaxDiscussionMinutes)
		if d := e.discOf(room); d.TurnsUsed != 41 || d.EndedReason != "" {
			t.Fatalf("extension %d reads %+v, want turns_used kept at 41", i+1, d)
		}
	}
}

// ---- the lazy ends -------------------------------------------------------------

// TestADiscussionEndsByItsTime: at until a read reports it ended (time) and carries
// no discussion, and writes nothing; the next write stores the end and its line
// before its own rules apply, so its post reaches nobody by the discussion and its
// mention spends budget again.
func TestADiscussionEndsByItsTime(t *testing.T) {
	e := newEnv(t)
	a, b, c := e.seatNamed("alpha"), e.seatNamed("bravo"), e.seatNamed("charlie")
	room := e.room(a, b, c)
	e.discuss(room, 10)
	e.clock.Advance(9 * time.Minute)
	e.personSay(room, "still here") // keeps the away limit ahead of the time
	e.readAs(b, room)
	e.readAs(c, room)
	e.clock.Advance(time.Minute)

	before := e.dump()
	d := e.detail(room)
	if got := d.Room.Discussion; got == nil || got.EndedReason != cockpitapi.DiscussionEndedTime {
		t.Fatalf("a GET at until reads %+v, want ended by time", got)
	}
	list := decode[cockpitapi.RoomListResponse](t, e.get(e.creds.read, cockpitapi.RouteRooms))
	for _, r := range list.Rooms {
		if r.ID == room && (r.Discussion == nil || r.Discussion.EndedReason != cockpitapi.DiscussionEndedTime) {
			t.Errorf("the room list reads %+v, want ended by time", r.Discussion)
		}
	}
	if _, ok := queuedTurn(d, b); ok {
		t.Errorf("a GET after the end still shows a plain discussion turn as queued")
	}
	if e.dump() != before {
		t.Fatal("a GET stored the end")
	}
	lines := len(e.systemBodies(room))
	res := e.postOK(a, room, "@bravo one more thing")
	sys := e.systemBodies(room)[lines:]
	if len(sys) < 1 || !strings.Contains(sys[0], "time is up") {
		t.Fatalf("the next write wrote %q, want the end's line first", sys)
	}
	if !slices.ContainsFunc(res.Started, func(r cockpitapi.SeatRef) bool { return r.Seat == b }) {
		t.Errorf("the mention after the end started %v, want @bravo", res.Started)
	}
	after := e.detail(room)
	if _, ok := queuedTurn(after, c); ok {
		t.Error("a post after the end gave a discussion turn")
	}
	if *after.TurnsUsed != 1 {
		t.Errorf("a seat's mention after the end left turns_used at %d, want 1 (it spends budget again)", *after.TurnsUsed)
	}
	// The person's message gave alpha, bravo and charlie a discussion turn each.
	if got := e.discOf(room); got.EndedReason != cockpitapi.DiscussionEndedTime || got.TurnsUsed != 3 {
		t.Errorf("the stored end reads %+v, want ended by time with turns_used 3", got)
	}
}

// TestADiscussionEndsByTheOwnersAbsence: with no word from a person for
// RoomDiscussionAwayMinutes the discussion ends (away) before its time; a read
// reports it, the next write stores it, and its plain discussion turns are
// cancelled with a reason.
func TestADiscussionEndsByTheOwnersAbsence(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a, b)
	e.discuss(room, cockpitapi.RoomMaxDiscussionMinutes)
	e.postOK(a, room, "hello all")
	e.clock.Advance(cockpitapi.RoomDiscussionAwayMinutes*time.Minute - time.Second)
	if d := e.discOf(room); d.EndedReason != "" {
		t.Fatalf("a second before away_at the discussion reads %+v", d)
	}
	if e.peek(b, room).Discussion == nil {
		t.Error("a read while the discussion is on carries no discussion")
	}
	e.clock.Advance(time.Second)
	if d := e.discOf(room); d.EndedReason != cockpitapi.DiscussionEndedAway {
		t.Fatalf("at away_at the discussion reads %+v, want away", d)
	}
	if e.peek(b, room).Discussion != nil {
		t.Error("a read after the end carries the discussion")
	}
	// The peek above was the next write into the room: it stored the end.
	if n := e.count(`SELECT COUNT(*) FROM rooms_rooms WHERE id = ? AND discussion_ended = 'away'`, room); n != 1 {
		t.Error("the write after the end did not store it")
	}
	if !strings.Contains(e.lastSystem(room), "no word from the owner") {
		t.Errorf("the end's line is %q", e.lastSystem(room))
	}
	var reason, status string
	if err := e.db.QueryRow(`SELECT status, reason FROM rooms_turns WHERE room_id = ? AND handle = ? ORDER BY id DESC LIMIT 1`, room, b).Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	if status != cockpitapi.TurnCancelled || !strings.Contains(reason, "discussion ended") {
		t.Errorf("the plain discussion turn is %s (%q), want cancelled with a reason that the discussion ended", status, reason)
	}
}

// TestTheLazyEndIsStoredByEveryKindOfWrite: an owner action, a seat route, an
// alias change and a relay claim each store the end, with its one line, before
// they do anything else.
func TestTheLazyEndIsStoredByEveryKindOfWrite(t *testing.T) {
	for name, write := range map[string]func(e *env, room, seat string){
		"an owner send": func(e *env, room, _ string) { e.say(room, "hello") },
		"a set_budget": func(e *env, room, _ string) {
			e.ownerOK(cockpitapi.RoomOwnerSetBudget, ownerReq{Room: room, Budget: ptr(6)})
		},
		"a seat's pass": func(e *env, room, seat string) {
			mustStatus(e.t, e.post(e.tokA, cockpitapi.RouteRoomsPass, target(room, seat)), http.StatusOK)
		},
		"a seat's pin": func(e *env, room, seat string) {
			mustStatus(e.t, e.post(e.tokA, cockpitapi.RouteRoomsPin, cockpitapi.PinRoomRequest{Room: room, Seat: seat, Text: ptr("x")}), http.StatusOK)
		},
		"an alias change": func(e *env, _, seat string) {
			e.ownerOK(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: seat, Alias: "shown-x"})
		},
		"a relay claim": func(e *env, _, _ string) { e.claim("epoch-1") },
		"a discuss":     func(e *env, room, _ string) { e.discuss(room, 0) },
		"a pause": func(e *env, room, _ string) {
			e.ownerOK(cockpitapi.RoomOwnerPause, ownerReq{Room: room, On: ptr(true)})
		},
		"a mute": func(e *env, room, seat string) {
			e.ownerOK(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: seat, On: ptr(true)})
		},
		"a seat's own read": func(e *env, room, seat string) { e.readAs(seat, room) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			a, t3 := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindT3)
			room := e.room(a, t3)
			e.claim("epoch-1")
			e.discuss(room, 10)
			e.say(room, "start")
			e.clock.Advance(10 * time.Minute)
			lines := len(e.systemBodies(room))
			write(e, room, a)
			ended := 0
			for _, l := range e.systemBodies(room)[lines:] {
				if strings.HasPrefix(l, "Discussion ended") {
					ended++
				}
			}
			if ended != 1 {
				t.Errorf("%s after the end wrote %d end lines, want 1: %q", name, ended, e.systemBodies(room)[lines:])
			}
			if n := e.count(`SELECT COUNT(*) FROM rooms_rooms WHERE id = ? AND discussion_ended = 'time'`, room); n != 1 {
				t.Errorf("%s did not store the end by time", name)
			}
			if n := e.plainDiscussionTurns(room); n != 0 {
				t.Errorf("%s left %d plain discussion turns queued", name, n)
			}
		})
	}
}

// ---- the away limit ----------------------------------------------------------------

// TestOnlyAPersonsWordMovesTheAwayLimit: an owner message sent with the admin token
// does not move away_at (it still gives discussion turns and starts the budget count
// again); a person's message does, as does an extension; no other owner action does.
func TestOnlyAPersonsWordMovesTheAwayLimit(t *testing.T) {
	e := newEnv(t)
	a, b := e.seatNamed("alpha"), e.seatNamed("bravo")
	room := e.room(a, b)
	e.postOK(a, room, "@bravo before the discussion") // spends one turn of the budget
	e.discuss(room, 60)
	first := e.discOf(room).AwayAt
	e.clock.Advance(5 * time.Minute)
	e.readAs(b, room)
	e.say(room, "a word with the admin token")
	d := e.detail(room)
	if got := d.Room.Discussion.AwayAt; got != first {
		t.Errorf("an admin-token send moved away_at from %s to %s", first, got)
	}
	if _, ok := queuedTurn(d, b); !ok {
		t.Error("an admin-token send in a discussion gave no discussion turn")
	}
	if *d.TurnsUsed != 0 {
		t.Errorf("an admin-token send left the budget count at %d, want 0 (an owner message starts it again)", *d.TurnsUsed)
	}
	for _, act := range []func(){
		func() { e.ownerOK(cockpitapi.RoomOwnerSetBudget, ownerReq{Room: room, Budget: ptr(6)}) },
		func() { e.ownerOK(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: a, On: ptr(false)}) },
		func() { e.ownerOK(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: a, Alias: "first-shown"}) },
	} {
		act()
		if got := e.discOf(room).AwayAt; got != first {
			t.Errorf("an owner action other than a send or a discuss moved away_at to %s", got)
		}
	}
	e.clock.Advance(5 * time.Minute)
	e.personSay(room, "a word from the browser")
	if got := e.discOf(room).AwayAt; got != stamp(e.clock.Now().Add(15*time.Minute)) {
		t.Errorf("a person's send left away_at at %s, want %s", got, stamp(e.clock.Now().Add(15*time.Minute)))
	}
	e.clock.Advance(5 * time.Minute)
	e.discuss(room, 60)
	if got := e.discOf(room).AwayAt; got != stamp(e.clock.Now().Add(15*time.Minute)) {
		t.Errorf("an extension left away_at at %s", got)
	}
	// A person's word after the end does not bring it back.
	e.clock.Advance(16 * time.Minute)
	e.personSay(room, "back again")
	if d := e.discOf(room); d.EndedReason != cockpitapi.DiscussionEndedAway {
		t.Errorf("a person's send after the away limit reads %+v, want it ended by absence", d)
	}
}

// ---- turns ------------------------------------------------------------------------

// TestEveryMessageGivesEveryOtherMemberADiscussionTurn: an owner's or a seat's
// message queues a discussion turn for every member that is not its author, not
// muted, has not left and has a session, in ascending handle order; one with a
// queued turn keeps it (nothing counted); one whose turn is running gets one. The
// turns are mention turns of the message, write no line and spend no budget; each
// counts once in turns_used, those of the owner's message too.
func TestEveryMessageGivesEveryOtherMemberADiscussionTurn(t *testing.T) {
	e := newEnv(t)
	alpha, bravo, charlie := e.seatNamed("alpha"), e.seatNamed("bravo"), e.seatNamed("charlie")
	delta, echo, fox, golf := e.seatNamed("delta"), e.seatNamed("echo"), e.seatNamed("foxtrot"), e.seatNamed("golf")
	room := e.room(golf, fox, echo, delta, charlie, bravo, alpha)
	e.ownerOK(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: delta, On: ptr(true)})
	e.ownerOK(cockpitapi.RoomOwnerRemoveMember, ownerReq{Room: room, Seat: echo})
	e.sql(`UPDATE rooms_seats SET wake_address = '', session_id = '' WHERE handle = ?`, fox)
	e.say(room, "@golf start working")                                                                                                  // golf: a turn the owner caused
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsRead, cockpitapi.ReadRoomRequest{RoomTarget: target(room, golf)}), http.StatusOK) // golf's turn runs
	e.say(room, "@charlie you too")                                                                                                     // charlie: queued
	e.discuss(room, 30)
	used := *e.detail(room).TurnsUsed
	lines := len(e.systemBodies(room))

	seq := e.postOK(alpha, room, "a thought for the room").Seq
	d := e.detail(room)
	var got []string
	for _, tu := range d.Turns {
		if tu.TriggerSeq == seq {
			got = append(got, tu.Seat)
			if tu.Trigger != cockpitapi.TurnTriggerMention || tu.Status != cockpitapi.TurnQueued {
				t.Errorf("discussion turn %+v, want a queued mention turn", tu)
			}
		}
	}
	if want := []string{bravo, golf}; !slices.Equal(got, want) {
		t.Errorf("a seat's post in a discussion queued turns for %v (in id order), want %v", got, want)
	}
	if n := len(e.systemBodies(room)); n != lines {
		t.Errorf("discussion turns wrote %d lines", n-lines)
	}
	if *d.TurnsUsed != used {
		t.Errorf("discussion turns moved the budget count from %d to %d", used, *d.TurnsUsed)
	}
	if got := d.Room.Discussion.TurnsUsed; got != 2 {
		t.Errorf("two discussion turns read turns_used %d", got)
	}
	// The owner's message: every member that can answer (alpha now too); bravo and
	// golf keep their queued turns, charlie its own.
	e.say(room, "and the owner adds this")
	if got := e.discOf(room).TurnsUsed; got != 3 {
		t.Errorf("the owner's message gave turns_used %d, want 3 (alpha's discussion turn counts)", got)
	}
	if _, ok := queuedTurn(e.detail(room), alpha); !ok {
		t.Error("the owner's message gave the seat that wrote last no discussion turn")
	}
}

// TestASeatsMentionAndTheLeadsTurnAreFreeAndCounted: in a discussion a seat's
// "@handle" and the lead's turn for a seat's "@owner" spend no budget, are never
// refused for it, and count once; the owner's mentions, its "@all" and force_turn
// count nowhere; a mention that folds counts nothing.
func TestASeatsMentionAndTheLeadsTurnAreFreeAndCounted(t *testing.T) {
	e := newEnv(t)
	alpha, bravo, charlie, lead := e.seatNamed("alpha"), e.seatNamed("bravo"), e.seatNamed("charlie"), e.seatNamed("lead")
	room := e.room(alpha, bravo, charlie, lead)
	e.ownerOK(cockpitapi.RoomOwnerSetLead, ownerReq{Room: room, Seat: lead})
	e.ownerOK(cockpitapi.RoomOwnerSetBudget, ownerReq{Room: room, Budget: ptr(0)}) // every seat turn would be refused
	e.discuss(room, 30)
	res := e.postOK(alpha, room, "@bravo what do you think")
	if len(res.Started) != 1 || res.Started[0].Seat != bravo {
		t.Fatalf("a seat's mention with a spent budget in a discussion started %v, want @bravo", res.Started)
	}
	d := e.detail(room)
	if *d.TurnsUsed != 0 || d.Room.Discussion.TurnsUsed != 3 {
		t.Errorf("a mention and two discussion turns: budget count %d, turns_used %d; want 0 and 3", *d.TurnsUsed, d.Room.Discussion.TurnsUsed)
	}
	e.ownerOK(cockpitapi.RoomOwnerRemoveMember, ownerReq{Room: room, Seat: lead}) // cancels lead's discussion turn, clears the lead
	e.ownerOK(cockpitapi.RoomOwnerAddMember, ownerReq{Room: room, Seat: lead})
	e.ownerOK(cockpitapi.RoomOwnerSetLead, ownerReq{Room: room, Seat: lead})
	e.readAs(charlie, room)
	e.passAs(charlie, room)
	used := e.discOf(room).TurnsUsed
	e.postOK(charlie, room, "@owner may I go ahead")
	d = e.detail(room)
	if _, ok := queuedTurn(d, lead); !ok {
		t.Fatal("a seat's ask in a discussion gave the lead no turn")
	}
	// The lead's turn, and alpha's discussion turn (bravo is queued, so it folds).
	if got := d.Room.Discussion.TurnsUsed; got != used+2 {
		t.Errorf("an ask to the lead in a discussion moved turns_used from %d to %d, want +2", used, got)
	}
	used = d.Room.Discussion.TurnsUsed
	e.say(room, "@charlie a word") // the owner's mention: counts nowhere; discussion turns: none left to queue
	e.passAs(charlie, room)
	e.ownerOK(cockpitapi.RoomOwnerForceTurn, ownerReq{Room: room, Seat: charlie})
	if got := e.discOf(room).TurnsUsed; got != used {
		t.Errorf("the owner's mention and force_turn moved turns_used from %d to %d", used, got)
	}
}

// passAs is the seat's pass in the room.
func (e *env) passAs(seat, room string) {
	e.t.Helper()
	mustStatus(e.t, e.post(e.tokA, cockpitapi.RouteRoomsPass, target(room, seat)), http.StatusOK)
}

// TestTwoSeatsTradingMentionsAreStoppedAtSixtyTurns: two seats that answer each
// other with "@a" and "@b" in a discussion get at most RoomMaxDiscussionTurns free
// turns; the turn that reaches it ends the discussion (turns), and after it their
// mentions spend the budget and stop when it is spent.
func TestTwoSeatsTradingMentionsAreStoppedAtSixtyTurns(t *testing.T) {
	e := newEnv(t)
	a, b := e.seatNamed("alpha"), e.seatNamed("bravo")
	room := e.room(a, b)
	e.discuss(room, cockpitapi.RoomMaxDiscussionMinutes)
	free := 0
	for i := 0; i < 2*cockpitapi.RoomMaxDiscussionTurns; i++ {
		from, to := a, b
		if i%2 == 1 {
			from, to = b, a
		}
		res := e.postOK(from, room, "@"+to+" your turn")
		d := e.discOf(room)
		if d.EndedReason != "" {
			break
		}
		if len(res.Started) == 1 {
			free++
		}
	}
	d := e.detail(room)
	if disc := d.Room.Discussion; disc.EndedReason != cockpitapi.DiscussionEndedTurns || disc.TurnsUsed != cockpitapi.RoomMaxDiscussionTurns {
		t.Fatalf("two seats trading mentions: %+v, want ended by turns at %d", *disc, cockpitapi.RoomMaxDiscussionTurns)
	}
	if free > cockpitapi.RoomMaxDiscussionTurns {
		t.Errorf("%d free turns before the end, want at most %d", free, cockpitapi.RoomMaxDiscussionTurns)
	}
	if !slices.ContainsFunc(e.systemBodies(room), func(l string) bool {
		return strings.HasPrefix(l, "Discussion ended") && strings.Contains(l, "60 turns")
	}) {
		t.Errorf("no end line names the ceiling: %q", e.systemBodies(room))
	}
	if *d.TurnsUsed != 0 {
		t.Errorf("the free turns moved the budget count to %d", *d.TurnsUsed)
	}
	// After the end the budget applies again: six more turns, then refused.
	started := 0
	for i := 0; i < 20; i++ {
		from, to := a, b
		if i%2 == 1 {
			from, to = b, a
		}
		started += len(e.postOK(from, room, "@"+to+" again").Started)
	}
	if started != cockpitapi.RoomDefaultTurnBudget {
		t.Errorf("after the end %d mention turns started, want the budget's %d", started, cockpitapi.RoomDefaultTurnBudget)
	}
}

// TestTheTurnThatReachesTheCeilingEndsTheDiscussion: within one write, the turn
// that brings turns_used to the ceiling ends it; the write's later mention turns
// spend budget as without a discussion, it queues no more discussion turns, and the
// plain discussion turns are cancelled while the mention turns stay.
func TestTheTurnThatReachesTheCeilingEndsTheDiscussion(t *testing.T) {
	e := newEnv(t)
	alpha, bravo, charlie, delta := e.seatNamed("alpha"), e.seatNamed("bravo"), e.seatNamed("charlie"), e.seatNamed("delta")
	room := e.room(alpha, bravo, charlie, delta)
	e.discuss(room, 30)
	e.sql(`UPDATE rooms_rooms SET discussion_turns = ? WHERE id = ?`, cockpitapi.RoomMaxDiscussionTurns-1, room)
	lines := len(e.systemBodies(room))
	e.postOK(alpha, room, "@bravo and @charlie please")
	d := e.detail(room)
	if disc := d.Room.Discussion; disc.EndedReason != cockpitapi.DiscussionEndedTurns || disc.TurnsUsed != cockpitapi.RoomMaxDiscussionTurns {
		t.Fatalf("the 60th turn left %+v", *disc)
	}
	if _, ok := queuedTurn(d, bravo); !ok {
		t.Error("the mention turn that reached the ceiling was cancelled")
	}
	if _, ok := queuedTurn(d, charlie); !ok {
		t.Error("the mention after the ceiling was not queued with budget left")
	}
	if *d.TurnsUsed != 1 {
		t.Errorf("the mention after the ceiling left the budget count at %d, want 1", *d.TurnsUsed)
	}
	if _, ok := queuedTurn(d, delta); ok {
		t.Error("a discussion turn was queued after the ceiling")
	}
	if n := len(e.systemBodies(room)) - lines; n != 3 { // the end, then the two mention lines
		t.Errorf("the write wrote %d lines: %q", n, e.systemBodies(room)[lines:])
	}

	// A discussion turn that reaches the ceiling ends it, and is itself a plain
	// discussion turn: the end cancels it, and the later members get none.
	e.discuss(room, 30)
	e.sql(`UPDATE rooms_rooms SET discussion_turns = ? WHERE id = ?`, cockpitapi.RoomMaxDiscussionTurns-1, room)
	e.passAs(bravo, room)
	e.passAs(charlie, room)
	e.say(room, "the owner's message")
	d = e.detail(room)
	if disc := d.Room.Discussion; disc.EndedReason != cockpitapi.DiscussionEndedTurns {
		t.Fatalf("a discussion turn at the ceiling left %+v", *disc)
	}
	if got := queuedSeats(d); len(got) != 0 {
		t.Errorf("after the ceiling %v still have queued turns", got)
	}
	var reason string
	if err := e.db.QueryRow(`SELECT reason FROM rooms_turns WHERE room_id = ? AND handle = ? ORDER BY id DESC LIMIT 1`, room, alpha).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reason, "discussion ended") {
		t.Errorf("alpha's discussion turn at the ceiling ended with %q", reason)
	}
	if n := e.count(`SELECT COUNT(*) FROM rooms_turns WHERE room_id = ? AND handle IN (?, ?) AND discussion = 1`, room, charlie, delta); n != 0 {
		t.Errorf("%d discussion turns were queued after the ceiling", n)
	}
}

// TestAfterEveryEndTheBudgetIsWhatTheRulesLeft: for each of the six ends the
// budget count is where the turn-budget rules left it (the free turns added
// nothing and the end hands back nothing), the end's line says how many seat turns
// are left (no line for a close), and a seat's mention after the end spends budget.
func TestAfterEveryEndTheBudgetIsWhatTheRulesLeft(t *testing.T) {
	for _, reason := range []string{cockpitapi.DiscussionEndedTime, cockpitapi.DiscussionEndedAway, cockpitapi.DiscussionEndedTurns,
		cockpitapi.DiscussionEndedOff, cockpitapi.DiscussionEndedPaused, cockpitapi.DiscussionEndedClosed} {
		t.Run(reason, func(t *testing.T) {
			e := newEnv(t)
			a, b, c := e.seatNamed("alpha"), e.seatNamed("bravo"), e.seatNamed("charlie")
			room := e.room(a, b, c)
			e.postOK(a, room, "@bravo before")
			e.postOK(b, room, "@charlie before")
			if got := *e.detail(room).TurnsUsed; got != 2 {
				t.Fatalf("two seat mentions spent %d", got)
			}
			minutes := 10
			if reason == cockpitapi.DiscussionEndedAway {
				minutes = 60
			}
			e.discuss(room, minutes)
			for i := 0; i < 3; i++ {
				e.postOK(c, room, "@alpha free")
				e.postOK(a, room, "@charlie free")
			}
			if d := e.detail(room); *d.TurnsUsed != 2 || d.Room.Discussion.TurnsUsed == 0 {
				t.Fatalf("free turns: budget count %d, turns_used %d; want 2 and more than 0", *d.TurnsUsed, d.Room.Discussion.TurnsUsed)
			}
			lines := len(e.systemBodies(room))
			switch reason {
			case cockpitapi.DiscussionEndedTime:
				e.clock.Advance(10 * time.Minute)
				e.peek(c, room)
			case cockpitapi.DiscussionEndedAway:
				e.clock.Advance(cockpitapi.RoomDiscussionAwayMinutes * time.Minute)
				e.peek(c, room)
			case cockpitapi.DiscussionEndedTurns:
				e.sql(`UPDATE rooms_rooms SET discussion_turns = ? WHERE id = ?`, cockpitapi.RoomMaxDiscussionTurns-1, room)
				e.postOK(c, room, "@alpha the last free one")
			case cockpitapi.DiscussionEndedOff:
				e.discuss(room, 0)
			case cockpitapi.DiscussionEndedPaused:
				e.ownerOK(cockpitapi.RoomOwnerPause, ownerReq{Room: room, On: ptr(true)})
			case cockpitapi.DiscussionEndedClosed:
				e.ownerOK(cockpitapi.RoomOwnerClose, ownerReq{Room: room})
			}
			d := e.detail(room)
			if d.Room.Discussion.EndedReason != reason {
				t.Fatalf("the discussion reads %+v, want ended by %s", *d.Room.Discussion, reason)
			}
			if *d.TurnsUsed != 2 {
				t.Errorf("after the end the budget count is %d, want 2, where the budget rules left it", *d.TurnsUsed)
			}
			var ends []string
			for _, l := range e.systemBodies(room)[lines:] {
				if strings.HasPrefix(l, "Discussion ended") {
					ends = append(ends, l)
				}
			}
			if reason == cockpitapi.DiscussionEndedClosed {
				if len(ends) != 0 {
					t.Errorf("closing wrote %q, want no line of the end's own", ends)
				}
				return
			}
			if len(ends) != 1 || !strings.Contains(ends[0], "4 of 6") {
				t.Errorf("the end wrote %q, want one line saying 4 of 6 seat turns are left", ends)
			}
			if reason == cockpitapi.DiscussionEndedPaused {
				e.ownerOK(cockpitapi.RoomOwnerPause, ownerReq{Room: room, On: ptr(false)})
				if e.discOf(room).EndedReason != reason {
					t.Error("resuming the room started a discussion")
				}
			}
			e.passAs(b, room)
			if res := e.postOK(a, room, "@bravo after the end"); len(res.Started) != 1 {
				t.Fatalf("a mention after the end started %v", res.Started)
			}
			if got := *e.detail(room).TurnsUsed; got != 3 {
				t.Errorf("a seat's mention after the end left the budget count at %d, want 3: it spends budget again", got)
			}
		})
	}
}

// ---- folding, the relay and reads --------------------------------------------------

// TestAFoldedMentionMakesADiscussionTurnAMentionTurn: a mention that folds into a
// queued discussion turn makes it a mention turn: it counts nothing more, gets a
// mention's wake text, and the end does not cancel it, while the plain discussion
// turns still queued are cancelled with a reason.
func TestAFoldedMentionMakesADiscussionTurnAMentionTurn(t *testing.T) {
	e := newEnv(t)
	a, folded, plain := e.seatNamed("alpha"), e.seat(cockpitapi.WakeKindT3), e.seatNamed("zulu")
	room := e.room(a, folded, plain)
	e.claim("epoch-1")
	e.discuss(room, 30)
	e.postOK(a, room, "a thought")
	used := e.discOf(room).TurnsUsed
	e.postOK(a, room, "@"+folded+" and you in particular")
	if got := e.discOf(room).TurnsUsed; got != used {
		t.Errorf("a mention that folded moved turns_used from %d to %d", used, got)
	}
	e.discuss(room, 0)
	d := e.detail(room)
	if _, ok := queuedTurn(d, folded); !ok {
		t.Error("the end cancelled the turn a mention folded into")
	}
	if _, ok := queuedTurn(d, plain); ok {
		t.Error("the end left a plain discussion turn queued")
	}
	turns := e.claim("epoch-1")
	if len(turns) != 1 || strings.Contains(turns[0].Prompt, "discussion") || !strings.Contains(turns[0].Prompt, "otherwise pass") {
		t.Errorf("the folded turn was handed out as %+v, want one with a mention's wake text", turns)
	}
}

// TestARelayClaimNeverHandsOutADiscussionTurnAfterTheEnd: while the discussion is
// on, a claim hands out a discussion turn with the discussion's wake text (the room,
// the end time, reply only with something new, otherwise pass); after an end by
// time that no write has stored, the claim stores the end, cancels the turn and
// hands out nothing.
func TestARelayClaimNeverHandsOutADiscussionTurnAfterTheEnd(t *testing.T) {
	e := newEnv(t)
	a, t3, other := e.seatNamed("alpha"), e.seat(cockpitapi.WakeKindT3), e.seat(cockpitapi.WakeKindT3)
	room := e.room(a, t3)
	room2 := e.room(a, other)
	e.claim("epoch-1")
	e.discuss(room, 10)
	e.discuss(room2, 10)
	e.postOK(a, room, "for everyone")
	e.postOK(a, room2, "for everyone too")
	until := e.discOf(room).Until
	turns := e.claim("epoch-1")
	var got *cockpitapi.RelayTurn
	for i := range turns {
		if turns[i].Room == room {
			got = &turns[i]
		}
	}
	if got == nil {
		t.Fatalf("the claim handed out %+v, want the discussion turn in %s", turns, room)
	}
	for _, want := range []string{room, until, "only if you add something new", "otherwise pass", "discussion"} {
		if !strings.Contains(got.Prompt, want) {
			t.Errorf("the discussion wake text %q does not say %q", got.Prompt, want)
		}
	}
	e.done(idOf(t, *got), true, "")
	e.clock.Advance(10 * time.Minute)
	if got := e.claim("epoch-1"); len(got) != 0 {
		t.Fatalf("a claim after the end handed out %+v", got)
	}
	if n := e.plainDiscussionTurns(room2); n != 0 {
		t.Errorf("the claim left %d plain discussion turns queued after the end", n)
	}
	if !strings.HasPrefix(e.lastSystem(room2), "Discussion ended") {
		t.Errorf("the claim did not store the end's line first: %q", e.lastSystem(room2))
	}
}

// TestAPollSeatsReadNeverStartsADiscussionTurnAfterTheEnd: the poll seat's own
// read after an end that no write has stored starts nothing, and its wait is not
// woken by the cancelled turn.
func TestAPollSeatsReadNeverStartsADiscussionTurnAfterTheEnd(t *testing.T) {
	e := newEnv(t)
	a, b := e.seatNamed("alpha"), e.seatNamed("bravo")
	room := e.room(a, b)
	e.discuss(room, 10)
	e.postOK(a, room, "for everyone")
	e.clock.Advance(10 * time.Minute)
	if rooms, err := waitingRooms(t.Context(), e.db, e.clock.Now(), b); err != nil || len(rooms) != 0 {
		t.Errorf("a wait after the end sees %v waiting (%v)", rooms, err)
	}
	r := e.readAs(b, room)
	if r.TurnTrigger != "" || r.Discussion != nil {
		t.Errorf("a read after the end started a turn (%q) or carries the discussion (%+v)", r.TurnTrigger, r.Discussion)
	}
	if n := e.count(`SELECT COUNT(*) FROM rooms_turns WHERE handle = ? AND status = 'running'`, b); n != 0 {
		t.Error("a read after the end started the discussion turn")
	}
}

// TestASeatWhoseTurnIsRunningGetsADiscussionTurn: a member that runs a turn and has
// none queued gets one, as a mention gives it one.
func TestASeatWhoseTurnIsRunningGetsADiscussionTurn(t *testing.T) {
	e := newEnv(t)
	a, b := e.seatNamed("alpha"), e.seatNamed("bravo")
	room := e.room(a, b)
	e.say(room, "@bravo go")
	e.readAs(b, room) // bravo's turn runs
	e.discuss(room, 30)
	e.postOK(a, room, "while you work")
	var running, queued int
	for _, tu := range turnsOf(e.detail(room), b) {
		switch tu.Status {
		case cockpitapi.TurnRunning:
			running++
		case cockpitapi.TurnQueued:
			queued++
		}
	}
	if running != 1 || queued != 1 {
		t.Errorf("bravo has %d running and %d queued turns, want 1 and 1", running, queued)
	}
}

// ---- what clients see ------------------------------------------------------------

// TestClientsSeeTheLatestDiscussion: RoomSummary.Discussion is absent for a room
// that never had one, then the latest one in the list and the detail alike, an
// ended one included, with until, away_at and turns_used always sent;
// ReadRoomResponse.Discussion is there only while it is active, in an own read
// with nothing new and in a peek.
func TestClientsSeeTheLatestDiscussion(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a, b)
	if e.disc(room) != nil || e.peek(b, room).Discussion != nil {
		t.Fatal("a room that never had a discussion carries one")
	}
	e.discuss(room, 30)
	raw := e.get(e.creds.read, cockpitapi.RouteRooms+"/"+room).Body.String()
	for _, key := range []string{`"until"`, `"away_at"`, `"turns_used":0`} {
		if !strings.Contains(raw, `"discussion":{`) || !strings.Contains(raw, key) {
			t.Errorf("the detail %s does not send %s", raw, key)
		}
	}
	list := decode[cockpitapi.RoomListResponse](t, e.get(e.creds.read, cockpitapi.RouteRooms))
	var listed *cockpitapi.RoomDiscussion
	for _, r := range list.Rooms {
		if r.ID == room {
			listed = r.Discussion
		}
	}
	if listed == nil || *listed != e.discOf(room) {
		t.Errorf("the list carries %+v, the detail %+v", listed, e.discOf(room))
	}
	e.readAs(b, room)
	if r := e.readAs(b, room); r.Discussion == nil || len(r.Messages) != 0 {
		t.Errorf("an own read with nothing new carries %+v", r.Discussion)
	}
	if e.peek(b, room).Discussion == nil {
		t.Error("a peek carries no discussion")
	}
	var w cockpitapi.ReadRoomResponse
	if err := json.Unmarshal(e.post(e.tokA, cockpitapi.RouteRoomsRead, cockpitapi.ReadRoomRequest{RoomTarget: target(room, a), Headers: true}).Body.Bytes(), &w); err != nil || w.Discussion == nil {
		t.Errorf("a headers-only read carries %+v (%v)", w.Discussion, err)
	}
	e.discuss(room, 0)
	if d := e.disc(room); d == nil || d.EndedReason != cockpitapi.DiscussionEndedOff || d.Until == "" || d.AwayAt == "" {
		t.Errorf("an ended discussion reads %+v, want it with its last until and away_at", d)
	}
	if e.peek(b, room).Discussion != nil {
		t.Error("a read after the end carries the discussion")
	}
}

// TestTheServerAdvertisesDiscussions: the lane offers rooms.discussion, and discuss
// is an owner action it defines.
func TestTheServerAdvertisesDiscussions(t *testing.T) {
	if !slices.Contains(newFeature(time.Now).Capabilities(), cockpitapi.CapabilityRoomsDiscussion) {
		t.Error("the lane does not advertise rooms.discussion")
	}
	if _, ok := ownerActions[cockpitapi.RoomOwnerDiscuss]; !ok {
		t.Error("discuss is not an owner action")
	}
}

// TestOneWriteQueuesMentionsThenTheLeadThenDiscussionTurns: in a discussion a seat's
// post queues its mention turns first, then the lead's turn for its ask, then the
// discussion turns (the order decides which turn reaches the ceiling). Outside a
// discussion the lead's turn comes first, as in contract 1.7.
func TestOneWriteQueuesMentionsThenTheLeadThenDiscussionTurns(t *testing.T) {
	order := func(discussion bool) []string {
		e := newEnv(t)
		a, b, lead, z := e.seatNamed("alpha"), e.seatNamed("bravo"), e.seatNamed("lead"), e.seatNamed("zed")
		room := e.room(a, b, lead, z)
		e.ownerOK(cockpitapi.RoomOwnerSetLead, ownerReq{Room: room, Seat: lead})
		if discussion {
			e.discuss(room, 30)
		}
		seq := e.postOK(a, room, "@owner may I, and @bravo what do you think").Seq
		var got []string
		for _, tu := range e.detail(room).Turns { // in id order
			if tu.TriggerSeq == seq {
				got = append(got, tu.Seat)
			}
		}
		return got
	}
	if got, want := order(true), []string{"bravo", "lead", "zed"}; !slices.Equal(got, want) {
		t.Errorf("in a discussion the post queued %v, want %v", got, want)
	}
	if got, want := order(false), []string{"lead", "bravo"}; !slices.Equal(got, want) {
		t.Errorf("outside a discussion the post queued %v, want %v (contract 1.7)", got, want)
	}
}

// ---- asks to the lead in a discussion ----------------------------------------------

// TestAnAskInADiscussionStaysWithTheLead: an ask in a quiet room goes to the lead
// (rule 1) and gets the lead a turn, in a discussion as outside one. In a
// discussion the lead's turn is queued after the mention turns, and the ask must
// not be taken from the lead before that turn exists.
func TestAnAskInADiscussionStaysWithTheLead(t *testing.T) {
	for _, discussion := range []bool{false, true} {
		e := newEnv(t)
		alpha, bravo, lead := e.seatNamed("alpha"), e.seatNamed("bravo"), e.seatNamed("lead")
		room := e.room(alpha, bravo, lead)
		e.ownerOK(cockpitapi.RoomOwnerSetLead, ownerReq{Room: room, Seat: lead})
		if discussion {
			e.discuss(room, 30)
		}
		res := e.postOK(alpha, room, "@owner may I go ahead")
		if _, ok := queuedTurn(e.detail(room), lead); !ok {
			t.Errorf("discussion=%v: the lead has no turn for the ask", discussion)
		}
		if n := e.count(`SELECT COUNT(*) FROM rooms_asks WHERE room_id = ? AND seq = ? AND ask_to = ?`, room, res.Seq, lead); n != 1 {
			t.Errorf("discussion=%v: the ask is not with the lead (ask_to) right after the post", discussion)
		}
		if d := e.detail(room); len(d.Prompts) != 0 {
			t.Errorf("discussion=%v: the ask is already a prompt of the owner: %+v", discussion, d.Prompts)
		}
		if !slices.Contains(res.Notes, askedLead(lead)) {
			t.Errorf("discussion=%v: notes %q, want the note that the ask went to the lead", discussion, res.Notes)
		}
	}
}

// TestAnAskIsTheOwnersWhenTheLimitLeavesTheLeadNoTurn: when the post's mention
// turns reach the 60-turn limit, the discussion ends inside the write and the lead's
// deferred turn is judged by the budget. Refused, the ask is the owner's at once,
// and the note says so.
func TestAnAskIsTheOwnersWhenTheLimitLeavesTheLeadNoTurn(t *testing.T) {
	e := newEnv(t)
	alpha, bravo, charlie, lead := e.seatNamed("alpha"), e.seatNamed("bravo"), e.seatNamed("charlie"), e.seatNamed("lead")
	room := e.room(alpha, bravo, charlie, lead)
	e.ownerOK(cockpitapi.RoomOwnerSetLead, ownerReq{Room: room, Seat: lead})
	e.ownerOK(cockpitapi.RoomOwnerSetBudget, ownerReq{Room: room, Budget: ptr(1)})
	e.discuss(room, 30)
	e.sql(`UPDATE rooms_rooms SET discussion_turns = ? WHERE id = ?`, cockpitapi.RoomMaxDiscussionTurns-1, room)

	// @bravo is free and the 60th turn (the end); @charlie then spends the one turn of
	// the budget, and the lead's turn finds it spent.
	res := e.postOK(alpha, room, "@bravo @charlie @owner may I go ahead")
	if got := e.discOf(room).EndedReason; got != cockpitapi.DiscussionEndedTurns {
		t.Fatalf("the discussion ended by %q, want %q", got, cockpitapi.DiscussionEndedTurns)
	}
	d := e.detail(room)
	if _, ok := queuedTurn(d, lead); ok {
		t.Fatal("the lead got a turn although the budget was spent")
	}
	if n := e.count(`SELECT COUNT(*) FROM rooms_asks WHERE room_id = ? AND seq = ? AND ask_to = ''`, room, res.Seq); n != 1 {
		t.Error("the ask is not the owner's (ask_to) right after the post")
	}
	if got := e.askPrompts(room); !slices.Contains(got, res.Seq) {
		t.Errorf("the owner's ask prompts are %v, want #%d", got, res.Seq)
	}
	if !slices.Contains(res.Notes, leadCannot(lead)) || slices.Contains(res.Notes, askedLead(lead)) {
		t.Errorf("notes %q, want only the note that the ask went to the owner", res.Notes)
	}
}

// ---- who is a person -----------------------------------------------------------------

// TestOnlyACookieWithTheOriginStartsADiscussion: a session cookie without the
// server's Origin, with another Origin, or sent together with the admin token
// never starts a discussion, and nothing is stored.
func TestOnlyACookieWithTheOriginStartsADiscussion(t *testing.T) {
	e := newEnv(t)
	alpha, bravo := e.seatNamed("alpha"), e.seatNamed("bravo")
	room := e.room(alpha, bravo)
	cookie := e.humanCookie()
	body := ownerReq{Room: room, Minutes: ptr(30)}
	path := cockpitapi.RouteRoomsOwner + "/" + cockpitapi.RoomOwnerDiscuss
	for _, c := range []call{
		{method: http.MethodPost, path: path, body: body, cookie: cookie},
		{method: http.MethodPost, path: path, body: body, cookie: cookie, origin: "https://elsewhere.example"},
		{method: http.MethodPost, path: path, body: body, cookie: cookie, origin: testOrigin, bearer: e.creds.admin},
	} {
		if w := e.do(c); w.Code != http.StatusForbidden {
			t.Errorf("origin %q bearer %v: discuss answered %d, want 403", c.origin, c.bearer != "", w.Code)
		}
	}
	if d := e.disc(room); d != nil {
		t.Errorf("a refused start stored a discussion: %+v", d)
	}
}

// TestTheOwnersAllInADiscussionCountsNothing: the owner's "@all" in a discussion
// queues a turn for every member and counts none; the message's discussion turns
// fold into them.
func TestTheOwnersAllInADiscussionCountsNothing(t *testing.T) {
	e := newEnv(t)
	alpha, bravo, charlie := e.seatNamed("alpha"), e.seatNamed("bravo"), e.seatNamed("charlie")
	room := e.room(alpha, bravo, charlie)
	e.discuss(room, 30)
	e.personSay(room, "@all status please")
	d := e.detail(room)
	if got := d.Room.Discussion.TurnsUsed; got != 0 {
		t.Errorf("the owner's @all in a discussion counted %d turns, want 0", got)
	}
	if n := e.plainDiscussionTurns(room); n != 0 {
		t.Errorf("@all left %d plain discussion turns, want 0", n)
	}
	for _, s := range []string{alpha, bravo, charlie} {
		if _, ok := queuedTurn(d, s); !ok {
			t.Errorf("@%s has no turn from @all", s)
		}
	}
}
