package rooms

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

func (e *env) act(route string, body any) *httptest.ResponseRecorder {
	return e.post(e.tokA, route, body)
}

func TestBusy(t *testing.T) {
	e := newEnv(t)
	a := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	e.wakes.take()
	r := decode[cockpitapi.RoomActionResponse](t, e.act(cockpitapi.RouteRoomsBusy, cockpitapi.BusyRoomRequest{Seat: a, Minutes: 30}))
	if r.BusyUntil != "2026-12-14T12:30:00Z" {
		t.Fatalf("busy until %q", r.BusyUntil)
	}
	if got := e.wakes.take(); !slices.Equal(got, []string{"rooms:" + room}) {
		t.Fatalf("events %v", got)
	}
	r = decode[cockpitapi.RoomActionResponse](t, e.act(cockpitapi.RouteRoomsBusy, cockpitapi.BusyRoomRequest{Seat: a, Clear: true}))
	if r.BusyUntil != "" {
		t.Fatalf("cleared: %+v", r)
	}
	if n := e.count(`SELECT COUNT(*) FROM rooms_seats WHERE busy_until IS NOT NULL`); n != 0 {
		t.Fatal("not cleared")
	}
	for name, req := range map[string]cockpitapi.BusyRoomRequest{
		"neither":  {Seat: a},
		"both":     {Seat: a, Clear: true, Minutes: 5},
		"too long": {Seat: a, Minutes: maxBusyMinutes + 1},
		"negative": {Seat: a, Minutes: -1},
		"no seat":  {Minutes: 5},
	} {
		if w := e.act(cockpitapi.RouteRoomsBusy, req); w.Code != 400 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	mustStatus(t, e.act(cockpitapi.RouteRoomsBusy, cockpitapi.BusyRoomRequest{Seat: a, Minutes: maxBusyMinutes}), 200)
	// A seat in no room: an event with no id.
	lone := e.seat(cockpitapi.WakeKindPoll)
	e.wakes.take()
	mustStatus(t, e.act(cockpitapi.RouteRoomsBusy, cockpitapi.BusyRoomRequest{Seat: lone, Minutes: 1}), 200)
	if got := e.wakes.take(); !slices.Equal(got, []string{"rooms:"}) {
		t.Fatalf("a seat with no room: %v", got)
	}
}

func TestPins(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	e.say(room, "something to point at")
	pin := func(seat string, text *string, seq, strike int) *httptest.ResponseRecorder {
		return e.act(cockpitapi.RouteRoomsPin, cockpitapi.PinRoomRequest{Room: room, Seat: seat, Text: text, Seq: seq, Strike: strike})
	}
	txt := "decision one"
	got := decode[cockpitapi.RoomActionResponse](t, pin(a, &txt, 1, 0))
	line, _ := got.Pin.(map[string]any)
	if got.Status != "pinned" || line == nil || line["text"] != txt || line["author"] != a || line["seq"] != float64(1) || line["id"] == nil {
		t.Fatalf("%+v", got)
	}
	id := int(line["id"].(float64))
	empty := ""
	for name, w := range map[string]*httptest.ResponseRecorder{
		"empty text":                  pin(a, &empty, 0, 0),
		"neither":                     pin(a, nil, 0, 0),
		"both":                        pin(a, &txt, 0, id),
		"a message that is not there": pin(a, &txt, 99, 0),
		"a non-member":                pin(b, &txt, 0, 0),
	} {
		if w.Code != 400 && w.Code != 404 && w.Code != 403 {
			t.Errorf("%s: %d", name, w.Code)
		}
		errorBody(t, w)
	}
	if r := e.readAs(a, room); len(r.Pins) != 1 {
		t.Fatalf("pins %+v", r.Pins)
	}
	refused(t, pin(a, nil, 0, id+100), http.StatusNotFound)
	if st := decode[cockpitapi.RoomActionResponse](t, pin(a, nil, 0, id)); st.Status != "struck" {
		t.Fatalf("%+v", st)
	}
	mustStatus(t, pin(a, nil, 0, id), 200) // striking twice is harmless
	if r := e.readAs(a, room); len(r.Pins) != 0 {
		t.Fatalf("pins %+v after the strike", r.Pins)
	}
	// The cap is on the pins not struck.
	for i := 0; i < maxActivePins; i++ {
		x := "pin " + strconv.Itoa(i)
		mustStatus(t, pin(a, &x, 0, 0), 200)
	}
	refused(t, pin(a, &txt, 0, 0), http.StatusConflict)
}

func TestReactions(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a, b)
	e.say(room, "react to me")
	react := func(seat string, seq int, v string) *httptest.ResponseRecorder {
		return e.act(cockpitapi.RouteRoomsReact, cockpitapi.ReactRoomRequest{Room: room, Seat: seat, Seq: seq, Reaction: v})
	}
	cnt := func(w *httptest.ResponseRecorder) [2]int {
		r := decode[cockpitapi.RoomActionResponse](t, w)
		return [2]int{r.Up, r.Down}
	}
	if got := cnt(react(a, 1, "+1")); got != [2]int{1, 0} {
		t.Fatalf("%v", got)
	}
	if got := cnt(react(a, 1, "+1")); got != [2]int{1, 0} {
		t.Fatalf("a repeat: %v", got)
	}
	e.wakes.take()
	react(a, 1, "+1")
	if got := e.wakes.take(); len(got) != 0 {
		t.Fatalf("a repeated reaction published %v", got)
	}
	if got := cnt(react(b, 1, "-1")); got != [2]int{1, 1} {
		t.Fatalf("%v", got)
	}
	if got := cnt(react(a, 1, "-1")); got != [2]int{0, 2} {
		t.Fatalf("a changed its mind: %v", got)
	}
	if got := cnt(react(a, 1, "none")); got != [2]int{0, 1} {
		t.Fatalf("%v", got)
	}
	refused(t, react(a, 1, "thumbs"), http.StatusBadRequest)
	refused(t, react(a, 0, "+1"), http.StatusNotFound)
	refused(t, react(a, 99, "+1"), http.StatusNotFound)
	// A reaction wakes nobody and ends no turn.
	e.say(room, "@"+a)
	react(a, 1, "+1")
	if got := e.turnStatus(room, a); !slices.Equal(got, []string{"queued"}) {
		t.Fatalf("a reaction ended the turn: %v", got)
	}
	if n := e.count(`SELECT COUNT(*) FROM rooms_turns`); n != 1 {
		t.Fatalf("%d turns", n)
	}
}

func TestBrief(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	brief := func(seat, text string) *httptest.ResponseRecorder {
		return e.act(cockpitapi.RouteRoomsBrief, cockpitapi.BriefRoomRequest{Room: room, Seat: seat, Text: text})
	}
	e.say(room, "x")
	mustStatus(t, brief(a, "first"), 200)
	e.say(room, "y")
	e.say(room, "z")
	mustStatus(t, brief(a, "second"), 200)
	e.say(room, "after")
	d := e.detail(room)
	if d.Brief == nil || d.Brief.Summary != "second" || d.Brief.Author != a || d.Brief.Seq != 3 || d.Brief.MessagesSince != 1 || d.Brief.UpdatedAt == "" {
		t.Fatalf("%+v", d.Brief)
	}
	refused(t, brief(b, "x"), http.StatusForbidden)
	refused(t, brief(a, " "), http.StatusBadRequest)
	e.sql(`UPDATE rooms_rooms SET status = 'closed', closed_at = '2026-12-14T00:00:00Z'`)
	refused(t, brief(a, "late"), http.StatusConflict)
	if d := e.detail(room); d.Brief == nil || d.Brief.Summary != "second" {
		t.Fatalf("a closed room keeps its latest brief: %+v", d.Brief)
	}
}

func TestJoinAndLeave(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	join := func(seat string) *httptest.ResponseRecorder {
		return e.act(cockpitapi.RouteRoomsJoin, target(room, seat))
	}
	leave := func(seat string) *httptest.ResponseRecorder {
		return e.act(cockpitapi.RouteRoomsLeave, target(room, seat))
	}
	// A seat joins only a room it was put in or approved for.
	refused(t, join(b), http.StatusForbidden)
	refused(t, leave(b), http.StatusForbidden)
	if st := decode[cockpitapi.RoomActionResponse](t, join(a)); st.Status != "member" || st.Room != room {
		t.Fatalf("a member joining: %+v", st)
	}
	mustStatus(t, leave(a), 200)
	mustStatus(t, leave(a), 200) // twice is harmless
	if n := e.count(`SELECT COUNT(*) FROM rooms_members WHERE room_id = ? AND left_at IS NOT NULL`, room); n != 1 {
		t.Fatalf("%d left", n)
	}
	if st := decode[cockpitapi.RoomActionResponse](t, join(a)); st.Status != "joined" {
		t.Fatalf("%+v", st)
	}
	// Removed by the owner: it cannot come back by itself, the owner adds it back.
	e.sql(`UPDATE rooms_members SET left_at = '2026-12-14T00:00:00Z', removed_by_owner = 1 WHERE handle = ?`, a)
	refused(t, join(a), http.StatusForbidden)
	mustStatus(t, e.owner(cockpitapi.RoomOwnerAddMember, cockpitapi.RoomOwnerRequest{Room: room, Seat: a}), 200)
	if _, ok := memberOf(e.detail(room), a); !ok {
		t.Fatal("the owner did not add it back")
	}
	// A closed room takes no member; a full room none either.
	mustStatus(t, leave(a), 200)
	e.sql(`UPDATE rooms_rooms SET status = 'closed', closed_at = '2026-12-14T00:00:00Z'`)
	refused(t, join(a), http.StatusConflict)
	refused(t, e.act(cockpitapi.RouteRoomsJoin, target("no-such", a)), http.StatusNotFound)
	refused(t, e.act(cockpitapi.RouteRoomsJoin, target("", a)), http.StatusBadRequest)
}

func TestARoomHoldsAtMostItsMembers(t *testing.T) {
	e := newEnv(t)
	room := e.room()
	for i := 0; i < cockpitapi.RoomMaxMembers; i++ {
		h := "bulk-" + strconv.Itoa(i)
		e.sql(`INSERT INTO rooms_seats (handle, machine_id, session_key, wake_kind, session_id, last_seen, created_at) VALUES (?, 'machine-a', ?, 'poll', ?, '2026-12-14T12:00:00Z', '2026-12-14T12:00:00Z')`, h, "poll:"+h, h)
		mustStatus(t, e.owner(cockpitapi.RoomOwnerAddMember, cockpitapi.RoomOwnerRequest{Room: room, Seat: h}), 200)
	}
	extra := e.seat(cockpitapi.WakeKindPoll)
	refused(t, e.owner(cockpitapi.RoomOwnerAddMember, cockpitapi.RoomOwnerRequest{Room: room, Seat: extra}), http.StatusConflict)
}

// TestJoiningWithoutAnInviteSaysWhatToDo: a listed room points to a join request;
// an unlisted one takes none, so it points to an invite, and names no lead.
func TestJoiningWithoutAnInviteSaysWhatToDo(t *testing.T) {
	e := newEnv(t)
	lead, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	unlisted := e.led(lead)
	listed := decode[cockpitapi.RoomOwnerResponse](t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "listed room", Listed: true})).Room
	if h := refused(t, e.act(cockpitapi.RouteRoomsJoin, target(listed, b)), http.StatusForbidden).Hint; !strings.Contains(h, "request to join a listed room") {
		t.Fatalf("a listed room's hint: %q", h)
	}
	h := refused(t, e.act(cockpitapi.RouteRoomsJoin, target(unlisted, b)), http.StatusForbidden).Hint
	if !strings.Contains(h, "takes no join requests") || !strings.Contains(h, "invite") || strings.Contains(h, "request to join") || strings.Contains(h, lead) {
		t.Fatalf("an unlisted room's hint: %q", h)
	}
}

func TestRequests(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	member := e.room(a)
	listed := decode[cockpitapi.RoomOwnerResponse](t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "listed room", Listed: true})).Room
	unlisted := e.room()
	ask := func(seat string, p cockpitapi.RequestRoomPayload) *httptest.ResponseRecorder {
		p.RoomTarget = target(p.Room, seat)
		return e.act(cockpitapi.RouteRoomsRequest, p)
	}
	join := cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: cockpitapi.RoomTarget{Room: listed}, Note: "please"}
	got := decode[cockpitapi.RequestRoomResponse](t, ask(b, join))
	if r := got.Request; r.ID != "rq-1" || r.Status != "pending" || r.Kind != "join" || r.Room != listed || r.RoomName != "listed room" || r.Seat != b || r.Note != "please" || r.CreatedAt == "" || got.Duplicate {
		t.Fatalf("%+v", got)
	}
	if dup := decode[cockpitapi.RequestRoomResponse](t, ask(b, join)); !dup.Duplicate || dup.Request.ID != "rq-1" {
		t.Fatalf("an identical pending request: %+v", dup)
	}
	create := cockpitapi.RequestRoomPayload{Kind: "create", Name: "Idea Room", Purpose: "p", Members: []string{a, a}}
	c := decode[cockpitapi.RequestRoomResponse](t, ask(b, create))
	if c.Request.ID != "rq-2" || c.Request.Name != "Idea Room" || c.Request.Kind != "create" || c.Request.Room != "" {
		t.Fatalf("%+v", c)
	}
	create.Name = "idea room" // the same name, another case
	if dup := decode[cockpitapi.RequestRoomResponse](t, ask(b, create)); !dup.Duplicate {
		t.Fatalf("%+v", dup)
	}
	// Refusals.
	for name, c := range map[string]struct {
		seat string
		p    cockpitapi.RequestRoomPayload
		want int
	}{
		"a bad kind":               {b, cockpitapi.RequestRoomPayload{Kind: "invite"}, 400},
		"join with no room":        {b, cockpitapi.RequestRoomPayload{Kind: "join"}, 400},
		"create with no name":      {b, cockpitapi.RequestRoomPayload{Kind: "create"}, 400},
		"an unlisted room":         {b, cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: cockpitapi.RoomTarget{Room: unlisted}}, 404},
		"no such room":             {b, cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: cockpitapi.RoomTarget{Room: "nope"}}, 404},
		"a room it is in":          {a, cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: cockpitapi.RoomTarget{Room: member}}, 404},
		"a member that is no seat": {b, cockpitapi.RequestRoomPayload{Kind: "create", Name: "other room", Members: []string{"nobody"}}, 404},
		"a bad member":             {b, cockpitapi.RequestRoomPayload{Kind: "create", Name: "other room", Members: []string{"A B"}}, 400},
	} {
		w := ask(c.seat, c.p)
		if w.Code != c.want {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
			continue
		}
		errorBody(t, w)
	}
	// A listed room it is already in is a conflict.
	e.sql(`UPDATE rooms_rooms SET listed = 1 WHERE id = ?`, member)
	refused(t, ask(a, cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: cockpitapi.RoomTarget{Room: member}}), http.StatusConflict)
	// At most three pending per seat.
	mustStatus(t, ask(b, cockpitapi.RequestRoomPayload{Kind: "create", Name: "third room"}), 200)
	refused(t, ask(b, cockpitapi.RequestRoomPayload{Kind: "create", Name: "fourth room"}), http.StatusConflict)
	// The list.
	list := func(q string) []cockpitapi.RoomRequestSummary {
		w := e.get(e.creds.read, cockpitapi.RouteRoomsRequests+q)
		mustStatus(t, w, 200)
		return decode[cockpitapi.RoomRequestListResponse](t, w).Requests
	}
	if got := list("?status=all"); len(got) != 3 || got[0].ID != "rq-3" {
		t.Fatalf("%+v", got)
	}
	if got := list("?seat=" + a); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	if got := list(""); len(got) != 3 {
		t.Fatalf("the default is the pending ones: %+v", got)
	}
	if w := e.get(e.creds.read, cockpitapi.RouteRoomsRequests+"?status=maybe"); w.Code != 400 {
		t.Fatalf("%d", w.Code)
	}
	// 24 hours later they read as expired, and the next write stores it.
	e.clock.Advance(24*time.Hour + time.Minute)
	if got := list("?status=expired"); len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	if got := list(""); len(got) != 0 {
		t.Fatalf("pending after a day: %+v", got)
	}
	if n := e.count(`SELECT COUNT(*) FROM rooms_requests WHERE status = 'pending'`); n != 3 {
		t.Fatal("a GET stored the expiry")
	}
	mustStatus(t, ask(b, cockpitapi.RequestRoomPayload{Kind: "create", Name: "fifth room"}), 200)
	if n := e.count(`SELECT COUNT(*) FROM rooms_requests WHERE status = 'expired'`); n != 3 {
		t.Fatalf("%d expired stored", n)
	}
	// A removed seat does not ask again.
	e.sql(`UPDATE rooms_members SET left_at = '2026-12-14T00:00:00Z', removed_by_owner = 1 WHERE handle = ?`, a)
	refused(t, ask(a, cockpitapi.RequestRoomPayload{Kind: "join", RoomTarget: cockpitapi.RoomTarget{Room: member}}), http.StatusForbidden)
}

func TestReservedRoomIDsAreRefusedAtCreate(t *testing.T) {
	e := newEnv(t)
	for id := range reservedIDs {
		w := e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: strings.ToUpper(id)})
		b := refused(t, w, http.StatusBadRequest)
		if !strings.Contains(b.Error, id) {
			t.Errorf("%s: %q", id, b.Error)
		}
	}
	// The contract lists sixteen first segments; this is that list.
	want := []string{"listed", "requests", "seats", "relay", "owner", "read", "post", "brief", "join", "leave", "pass", "busy", "pin", "request", "react", "wait"}
	got := make([]string, 0, len(reservedIDs))
	for id := range reservedIDs {
		got = append(got, id)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("reserved ids %v, want the contract's %v", got, want)
	}
	if n := e.count(`SELECT COUNT(*) FROM rooms_rooms`); n != 0 {
		t.Fatalf("%d rooms stored", n)
	}
	// A name that only starts with one is fine.
	mustStatus(t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "listed items"}), 200)
}
