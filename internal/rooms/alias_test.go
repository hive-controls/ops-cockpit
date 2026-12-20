package rooms

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Aliases (contract 1.8, rooms.alias): set_alias, the alias rule on every take,
// the re-take rule, the lines and the note of a mention of an alias.

// systemBodies is the body of every system line of a room's transcript.
func (e *env) systemBodies(room string) []string {
	e.t.Helper()
	var out []string
	for _, m := range e.transcript(room, "").Messages {
		if m.Kind == cockpitapi.MessageKindSystem {
			out = append(out, m.Body)
		}
	}
	return out
}

// seatNamed takes a fresh poll seat of machine-a with the handle it names.
func (e *env) seatNamed(handle string) string {
	e.t.Helper()
	req := e.takeReq(cockpitapi.WakeKindPoll)
	req.Handle = handle
	w := e.post(e.tokA, cockpitapi.RouteRoomsSeatsTake, req)
	mustStatus(e.t, w, http.StatusOK)
	if got := decode[cockpitapi.TakeSeatResponse](e.t, w).Seat.Handle; got != handle {
		e.t.Fatalf("take %s answered the handle %s", handle, got)
	}
	return handle
}

func (e *env) aliasOf(seat string) string {
	e.t.Helper()
	var alias string
	if err := e.db.QueryRow(`SELECT COALESCE(alias, '') FROM rooms_seats WHERE handle = ?`, seat).Scan(&alias); err != nil {
		e.t.Fatal(err)
	}
	return alias
}

// TestSetAliasChecksInTheContractsOrder: the tier (read and machine 403), seat
// required (400) and existing (404), "in effect" before any judgment, then the
// handle rule and AliasPassesFor (400 for a reserved name, 409 for another seat's
// or an open invite's handle) and 409 for another seat's alias. A refusal stores
// nothing.
func TestSetAliasChecksInTheContractsOrder(t *testing.T) {
	e := newEnv(t)
	a, b := e.seatNamed("alpha"), e.seatNamed("beta")
	e.seatNamed("beta-ops")
	e.room(a, b)
	set := func(seat, alias string) *http.Response {
		return e.owner(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: seat, Alias: alias}).Result()
	}

	for _, tok := range []string{e.creds.read, e.creds.mach, e.tokA} {
		before := e.dump()
		refused(t, e.post(tok, cockpitapi.RouteRoomsOwner+"/"+cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: a, Alias: "shown"}), http.StatusForbidden)
		if e.dump() != before {
			t.Fatal("a refused set_alias stored something")
		}
	}
	e.ownerRefused(cockpitapi.RoomOwnerSetAlias, ownerReq{Alias: "shown"}, 400)
	// 404 comes before the alias is judged: an unknown seat with a bad alias is 404.
	e.ownerRefused(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: "nobody", Alias: "Not An Alias"}, 404)

	for alias, status := range map[string]int{
		"x": 400, "Shown": 400, "-shown": 400, "shown-": 400, strings.Repeat("a", 41): 400,
		cockpitapi.OwnerMention: 400, "owner-helper": 400, "all-hands": 400, "here-2": 400, "you-there": 400,
		b: 409, "beta-2": 409, "beta-ops-2": 409,
	} {
		before := e.dump()
		w := e.owner(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: a, Alias: alias})
		body := refused(t, w, status)
		if e.dump() != before {
			t.Errorf("set_alias %q refused with %d but stored something", alias, status)
		}
		if status == 409 && alias != b {
			// The longest handle it passes for is named.
			want := "beta"
			if strings.HasPrefix(alias, "beta-ops-") {
				want = "beta-ops"
			}
			if !strings.Contains(body.Error, "@"+want+" ") && !strings.HasSuffix(body.Error, "@"+want) {
				t.Errorf("set_alias %q: error %q does not name @%s", alias, body.Error, want)
			}
		}
	}
	// An alias may pass for the seat's own handle.
	e.ownerOK(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: a, Alias: "alpha-main"})
	// Another seat's alias is 409.
	e.ownerRefused(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: b, Alias: "alpha-main"}, 409)
	// An open invite's handle counts like a seat's, exactly and as a prefix.
	e.inviteOK(e.room(a), cockpitapi.InviteSpec{Seat: "gamma", MachineID: "machine-a"})
	e.ownerRefused(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: b, Alias: "gamma"}, 409)
	e.ownerRefused(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: b, Alias: "gamma-x"}, 409)

	// "In effect" first: an alias the seat has is 2xx and not judged again, even
	// when a handle made later would refuse it.
	e.ownerOK(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: b, Alias: "later-x"})
	e.seatNamed("later")
	before := e.dump()
	if r := set(b, "later-x"); r.StatusCode != 200 {
		t.Fatalf("setting the alias the seat has answered %d", r.StatusCode)
	}
	if e.dump() != before {
		t.Error("setting the alias a seat has stored something")
	}
	// Both empty is in effect too.
	c := e.seatNamed("gamma-two")
	before = e.dump()
	e.ownerOK(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: c})
	if e.dump() != before {
		t.Error("clearing the alias of a seat that has none stored something")
	}
}

// TestSetAliasWritesALineInEachOpenRoomOfTheSeat: a change (a new alias or a
// cleared one) writes one line naming the handle (and the alias) in each room the
// seat is a member of that is not closed, publishes those rooms, answers no room,
// and is not refused for a closed room.
func TestSetAliasWritesALineInEachOpenRoomOfTheSeat(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	r1, r2, closed, left := e.room(a, b), e.room(a), e.room(a), e.room(a, b)
	e.ownerOK(cockpitapi.RoomOwnerClose, ownerReq{Room: closed})
	e.ownerOK(cockpitapi.RoomOwnerRemoveMember, ownerReq{Room: left, Seat: a})
	count := func() map[string]int {
		return map[string]int{r1: len(e.systemBodies(r1)), r2: len(e.systemBodies(r2)), closed: len(e.systemBodies(closed)), left: len(e.systemBodies(left))}
	}
	before := count()
	e.wakes.take()
	resp := e.ownerOK(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: a, Alias: "shown"})
	if resp.Room != "" {
		t.Errorf("set_alias answered the room %q, want none", resp.Room)
	}
	after := count()
	for room, want := range map[string]int{r1: 1, r2: 1, closed: 0, left: 0} {
		if got := after[room] - before[room]; got != want {
			t.Errorf("room %s got %d line(s), want %d", room, got, want)
		}
	}
	line := e.systemBodies(r1)[after[r1]-1]
	if !strings.Contains(line, "@"+a) || !strings.Contains(line, "shown") {
		t.Errorf("the line %q does not name @%s and the alias", line, a)
	}
	got := e.wakes.take()
	for _, room := range []string{r1, r2} {
		if !slices.Contains(got, cockpitapi.StreamEventRooms+":"+room) {
			t.Errorf("wakes %v lack room %s", got, room)
		}
	}
	for _, room := range []string{closed, left} {
		if slices.Contains(got, cockpitapi.StreamEventRooms+":"+room) {
			t.Errorf("wakes %v publish room %s, which got no line", got, room)
		}
	}
	if m, _ := memberOf(e.detail(r1), a); m.Alias != "shown" || m.Handle != a {
		t.Errorf("the member reads %+v, want handle %s with alias shown", m, a)
	}

	e.ownerOK(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: a})
	if e.aliasOf(a) != "" {
		t.Error("clearing left an alias")
	}
	sys := e.systemBodies(r2)
	if len(sys) != after[r2]+1 || !strings.Contains(sys[len(sys)-1], "@"+a) {
		t.Errorf("clearing wrote %q, want one more line naming @%s", sys, a)
	}
}

// TestATakeFollowsTheAliasRule is the compatibility change of contract 1.8: with
// rooms.alias a take, a new one too, whose alias passes for a reserved name or for
// another seat's handle is refused (400, 409), where 1.7 accepted it; nothing is
// stored. Each way a take makes a seat is covered: a named free handle, the
// default handle, and the takeover of a silent seat's handle.
func TestATakeFollowsTheAliasRule(t *testing.T) {
	e := newEnv(t)
	e.seatNamed("claude")
	silent := e.seatNamed("quiet")
	e.room(silent)

	takes := map[string]func(alias string) cockpitapi.TakeSeatRequest{
		"a named handle": func(alias string) cockpitapi.TakeSeatRequest {
			r := e.takeReq(cockpitapi.WakeKindPoll)
			r.Handle, r.Alias = e.uniq("fresh"), alias
			return r
		},
		"the default handle": func(alias string) cockpitapi.TakeSeatRequest {
			r := e.takeReq(cockpitapi.WakeKindPoll)
			r.Alias = alias
			return r
		},
	}
	for name, mk := range takes {
		for alias, status := range map[string]int{"claude-2": 409, "claude": 409, "owner-helper": 400, "here": 400} {
			before := e.dump()
			refused(t, e.post(e.tokA, cockpitapi.RouteRoomsSeatsTake, mk(alias)), status)
			if e.dump() != before {
				t.Errorf("%s with alias %s was refused but stored something", name, alias)
			}
		}
		mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsSeatsTake, mk(e.uniq("nick"))), http.StatusOK)
	}

	// The takeover of a silent seat's handle: the alias is judged against every
	// other seat (the holder's own handle excluded), and a change writes its line.
	e.clock.Advance(silentSeat + 1)
	over := e.takeReq(cockpitapi.WakeKindPoll)
	over.Handle, over.Alias = silent, "claude-x"
	refused(t, e.post(e.tokA, cockpitapi.RouteRoomsSeatsTake, over), http.StatusConflict)
	room := e.room(silent)
	lines := len(e.systemBodies(room))
	over.Alias = "quiet-again"
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsSeatsTake, over), http.StatusOK)
	if e.aliasOf(silent) != "quiet-again" {
		t.Errorf("the takeover left the alias %q", e.aliasOf(silent))
	}
	if sys := e.systemBodies(room); len(sys) != lines+1 || !strings.Contains(sys[len(sys)-1], "quiet-again") {
		t.Errorf("the takeover's alias wrote %q after %d lines, want one naming it", sys, lines)
	}
}

// TestAReTakeKeepsTheHandleAndUpdatesTheAlias: a take by the session that holds a
// seat ignores Handle (and the seat is never renamed), an empty alias keeps the
// current one, a new alias follows the alias rule and writes its line, and the
// alias the seat has is not judged again.
func TestAReTakeKeepsTheHandleAndUpdatesTheAlias(t *testing.T) {
	e := newEnv(t)
	e.seatNamed("claude")
	req := e.takeReq(cockpitapi.WakeKindPoll)
	w := e.post(e.tokA, cockpitapi.RouteRoomsSeatsTake, req)
	mustStatus(t, w, http.StatusOK)
	seat := decode[cockpitapi.TakeSeatResponse](t, w).Seat.Handle
	room := e.room(seat)

	retake := func(handle, alias string) *http.Response {
		r := req
		r.Handle, r.Alias = handle, alias
		return e.post(e.tokA, cockpitapi.RouteRoomsSeatsTake, r).Result()
	}
	lines := len(e.systemBodies(room))
	w = e.post(e.tokA, cockpitapi.RouteRoomsSeatsTake, func() cockpitapi.TakeSeatRequest { r := req; r.Handle, r.Alias = "renamed", "nick"; return r }())
	got := decode[cockpitapi.TakeSeatResponse](t, w)
	if got.Seat.Handle != seat || got.Seat.Alias != "nick" || got.Created == nil || *got.Created {
		t.Fatalf("a re-take answered %+v, want handle %s kept, alias nick, created false", got, seat)
	}
	if sys := e.systemBodies(room); len(sys) != lines+1 || !strings.Contains(sys[len(sys)-1], "@"+seat) || !strings.Contains(sys[len(sys)-1], "nick") {
		t.Errorf("a re-take's alias wrote %q after %d lines, want one naming @%s and nick", sys, lines, seat)
	}
	if n := e.count(`SELECT COUNT(*) FROM rooms_seats WHERE handle = 'renamed'`); n != 0 {
		t.Error("a re-take made or renamed a seat")
	}

	lines = len(e.systemBodies(room))
	if r := retake("", ""); r.StatusCode != 200 || e.aliasOf(seat) != "nick" {
		t.Errorf("a re-take with no alias answered %d and left %q, want 200 and nick kept", r.StatusCode, e.aliasOf(seat))
	}
	for alias, status := range map[string]int{"claude-2": 409, "owner-helper": 400} {
		before := e.dump()
		if r := retake("", alias); r.StatusCode != status {
			t.Errorf("a re-take with alias %s answered %d, want %d", alias, r.StatusCode, status)
		}
		if e.dump() != before {
			t.Errorf("a refused re-take with alias %s stored something", alias)
		}
	}
	// The alias the seat has is not judged again: one that a later seat's handle
	// would now refuse.
	e.ownerOK(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: seat, Alias: "zeta-x"})
	e.seatNamed("zeta")
	lines = len(e.systemBodies(room))
	if r := retake("", "zeta-x"); r.StatusCode != 200 {
		t.Errorf("a re-take with the alias the seat has answered %d", r.StatusCode)
	}
	if n := len(e.systemBodies(room)); n != lines {
		t.Errorf("a re-take with the alias the seat has wrote %d line(s)", n-lines)
	}
}

// TestAMentionOfAnAliasNamesTheSeat: only the handle is a mention name; a seat's
// mention of an alias gets a note naming the seat, and the owner's writes a line
// that does; neither wakes the seat.
func TestAMentionOfAnAliasNamesTheSeat(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a, b)
	e.ownerOK(cockpitapi.RoomOwnerSetAlias, ownerReq{Seat: b, Alias: "shown"})

	resp := e.postOK(a, room, "@shown please look, and @nobody too")
	if !slices.ContainsFunc(resp.Notes, func(n string) bool { return strings.Contains(n, "shown") && strings.Contains(n, "@"+b) }) {
		t.Errorf("notes %q, want one naming @%s for its alias", resp.Notes, b)
	}
	if !slices.Contains(resp.Notes, "no seat @nobody in this room") {
		t.Errorf("notes %q, want the plain note for a name that is no alias", resp.Notes)
	}
	if len(resp.Started) != 0 || len(turnsOf(e.detail(room), b)) != 0 {
		t.Errorf("a mention of an alias started %v", resp.Started)
	}

	lines := len(e.systemBodies(room))
	e.say(room, "@shown a word from the owner, and @nobody")
	sys := e.systemBodies(room)[lines:]
	if len(sys) != 1 || !strings.Contains(sys[0], "shown") || !strings.Contains(sys[0], "@"+b) {
		t.Errorf("the owner's mention of an alias wrote %q, want one line naming @%s", sys, b)
	}
	if len(turnsOf(e.detail(room), b)) != 0 {
		t.Error("the owner's mention of an alias woke the seat")
	}
}
