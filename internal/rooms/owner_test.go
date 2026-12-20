package rooms

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestOwnerCreateTakesAnIDFromAHashWhenTheNameHasNoSlug: a name with fewer than two Latin
// letters or digits (Cyrillic, Japanese, emoji only, one letter, punctuation) still makes
// a room, with an ASCII id from a hash of the name; the same name (any case) gives the
// same id, so it is in use; the id is a path segment the read routes serve.
func TestOwnerCreateTakesAnIDFromAHashWhenTheNameHasNoSlug(t *testing.T) {
	e := newEnv(t)
	ids := map[string]string{}
	for _, name := range []string{"Проект", "リリース計画", "🚀🔥", "Проект 7", "x", "!!!", "日本語 A"} {
		w := e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: name})
		id := decode[cockpitapi.RoomOwnerResponse](t, w).Room
		if w.Code != 200 || !regexp.MustCompile(`^room-[0-9a-f]{8}$`).MatchString(id) {
			t.Fatalf("%q: %d %s", name, w.Code, w.Body.String())
		}
		for other, oid := range ids {
			if oid == id {
				t.Fatalf("%q and %q share the id %q", name, other, id)
			}
		}
		ids[name] = id
		if d := e.detail(url.PathEscape(id)); d.Room.Name != name || d.Room.ID != id {
			t.Fatalf("%q: %+v", name, d.Room)
		}
		if got := e.get(e.creds.read, cockpitapi.RouteRooms+"/"+url.PathEscape(id)+cockpitapi.RoomsMessagesSuffix); got.Code != 200 {
			t.Fatalf("%q messages: %d", name, got.Code)
		}
	}
	// The same name is in use, whatever its case.
	refused(t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "Проект"}), http.StatusConflict)
	refused(t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "ПРОЕКТ"}), http.StatusConflict)
	refused(t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "X"}), http.StatusConflict)
}

func TestOwnerCreate(t *testing.T) {
	e := newEnv(t)
	a := e.seat(cockpitapi.WakeKindPoll)
	e.wakes.take()
	listed := true
	w := e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "Release  Planning!", Purpose: "ship it", Members: []string{a, a}, Listed: listed})
	got := decode[cockpitapi.RoomOwnerResponse](t, w)
	if got.Room != "release-planning" {
		t.Fatalf("the id is made from the name: %q", got.Room)
	}
	if ev := e.wakes.take(); !slices.Equal(ev, []string{"rooms:release-planning"}) {
		t.Fatalf("events %v", ev)
	}
	d := e.detail(got.Room)
	if d.Room.Name != "Release  Planning!" || d.Room.Purpose != "ship it" || *d.TurnBudget != cockpitapi.RoomDefaultTurnBudget || len(d.Members) != 1 || d.Room.State != "quiet" {
		t.Fatalf("%+v", d)
	}
	if n := len(e.get(e.creds.read, cockpitapi.RouteRoomsListed).Body.String()); n < 20 {
		t.Fatal("a listed room is in the listed list")
	}
	// Collisions: the name (any case) and the id.
	refused(t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "release planning!"}), http.StatusConflict)
	refused(t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "Release Planning"}), http.StatusConflict)
	for name, req := range map[string]cockpitapi.RoomOwnerRequest{
		"no name":              {},
		"a blank name":         {Name: "  "},
		"a reserved id":        {Name: "listed"},
		"a control character":  {Name: "a\nb"},
		"a bad member":         {Name: "m room", Members: []string{"Bad Handle"}},
		"budget below zero":    {Name: "b room", Budget: ptr(-1)},
		"budget above the max": {Name: "b room", Budget: ptr(cockpitapi.RoomMaxTurnBudget + 1)},
	} {
		w := e.owner(cockpitapi.RoomOwnerCreate, req)
		if w.Code != 400 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	refused(t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "m room", Members: []string{"nobody"}}), http.StatusNotFound)
	mustStatus(t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "ten room", Budget: ptr(cockpitapi.RoomMaxTurnBudget)}), 200)
	mustStatus(t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "none room", Budget: ptr(0)}), 200)
	// A name that makes a long id is cut at 40.
	long := decode[cockpitapi.RoomOwnerResponse](t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: strings.Repeat("abc ", 20)})).Room
	if len(long) > 40 || strings.HasSuffix(long, "-") {
		t.Fatalf("id %q", long)
	}
}

func ptr[T any](v T) *T { return &v }

func TestARoomCapIsOnOpenRooms(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < maxOpenRooms; i++ {
		e.sql(`INSERT INTO rooms_rooms (id, name, created_at) VALUES (?, ?, '2026-12-14T12:00:00Z')`, "bulk-xx-"+strconv.Itoa(i), "bulk "+strconv.Itoa(i))
	}
	refused(t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "one too many"}), http.StatusConflict)
	e.sql(`UPDATE rooms_rooms SET status = 'closed', closed_at = '2026-12-14T00:00:00Z' WHERE id LIKE 'bulk-xx-1%'`)
	mustStatus(t, e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: "now there is space"}), 200)
}

func TestOwnerAddMember(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	add := func(room, seat string) *httptest.ResponseRecorder {
		return e.owner(cockpitapi.RoomOwnerAddMember, cockpitapi.RoomOwnerRequest{Room: room, Seat: seat})
	}
	e.wakes.take()
	if got := decode[cockpitapi.RoomOwnerResponse](t, add(room, b)); got.Room != room {
		t.Fatalf("%+v", got)
	}
	if ev := e.wakes.take(); !slices.Equal(ev, []string{"rooms:" + room}) {
		t.Fatalf("%v", ev)
	}
	refused(t, add(room, b), http.StatusConflict)
	refused(t, add("no-such", b), http.StatusNotFound)
	refused(t, add(room, "no-such"), http.StatusNotFound)
	refused(t, add("", b), http.StatusBadRequest)
	refused(t, add(room, ""), http.StatusBadRequest)
	// A seat that left or was removed is back, with its cursor and its mute as they were.
	e.say(room, "before")
	e.readAs(b, room)
	e.sql(`UPDATE rooms_members SET left_at = '2026-12-14T00:00:00Z', removed_by_owner = 1, muted = 1 WHERE handle = ?`, b)
	mustStatus(t, add(room, b), 200)
	if m, ok := memberOf(e.detail(room), b); !ok || m.State != cockpitapi.SeatStateMuted {
		t.Fatalf("%+v %v", m, ok)
	}
	if n := e.count(`SELECT last_read_seq FROM rooms_members WHERE handle = ?`, b); n != 1 {
		t.Fatalf("cursor %d", n)
	}
	e.sql(`UPDATE rooms_rooms SET status = 'closed', closed_at = '2026-12-14T00:00:00Z'`)
	other := e.seat(cockpitapi.WakeKindPoll)
	refused(t, add(room, other), http.StatusConflict)
}

func TestOwnerSend(t *testing.T) {
	e := newEnv(t)
	a := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	send := func(id, text string) *httptest.ResponseRecorder {
		return e.owner(cockpitapi.RoomOwnerSend, cockpitapi.RoomOwnerRequest{Room: room, ID: id, Text: text})
	}
	first := decode[cockpitapi.RoomOwnerResponse](t, send("s1", "hello"))
	if first.Seq != 1 || first.Duplicate || first.Room != room {
		t.Fatalf("%+v", first)
	}
	before := e.dump()
	again := decode[cockpitapi.RoomOwnerResponse](t, send("s1", "hello"))
	if !again.Duplicate || again.Seq != 1 {
		t.Fatalf("%+v", again)
	}
	refused(t, send("s1", "changed"), http.StatusConflict)
	if e.dump() != before {
		t.Fatal("a repeat or a 409 stored something")
	}
	// A repeat does not reset the budget, and does not start a turn again.
	e.postOK(a, room, "@"+a) // a self-mention: nothing
	for name, w := range map[string]*httptest.ResponseRecorder{
		"no id":      send("", "x"),
		"a bad id":   send("a b", "x"),
		"no text":    send("s2", ""),
		"blank text": send("s3", "  \n"),
		"no room":    e.owner(cockpitapi.RoomOwnerSend, cockpitapi.RoomOwnerRequest{ID: "s4", Text: "x"}),
	} {
		if w.Code != 400 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	refused(t, e.owner(cockpitapi.RoomOwnerSend, cockpitapi.RoomOwnerRequest{Room: "no-such", ID: "s5", Text: "x"}), http.StatusNotFound)
	// The message is the owner's.
	m := e.transcript(room, "").Messages[0]
	if m.Kind != cockpitapi.MessageKindOwner || m.Author != cockpitapi.OwnerMention || m.Body != "hello" {
		t.Fatalf("%+v", m)
	}
	// Closed rooms take nothing, even a repeat's content; the repeat itself is still answered.
	e.sql(`UPDATE rooms_rooms SET status = 'closed', closed_at = '2026-12-14T00:00:00Z'`)
	refused(t, send("s6", "late"), http.StatusConflict)
	if got := decode[cockpitapi.RoomOwnerResponse](t, send("s1", "hello")); !got.Duplicate {
		t.Fatalf("%+v", got)
	}
}

// TestAnOwnerMessageResetsTheBudgetOnlyWhenItIsStored.
func TestAnOwnerMessageResetsTheBudgetOnlyWhenItIsStored(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a, b)
	e.postOK(a, room, "@"+b)
	if *e.detail(room).TurnsUsed != 1 {
		t.Fatal("setup")
	}
	refused(t, e.owner(cockpitapi.RoomOwnerSend, cockpitapi.RoomOwnerRequest{Room: room, ID: "z", Text: strings.Repeat("a", cockpitapi.RoomMaxTextBytes+1)}), http.StatusRequestEntityTooLarge)
	if *e.detail(room).TurnsUsed != 1 {
		t.Fatal("a refused owner message reset the budget")
	}
	e.say(room, "ok")
	if *e.detail(room).TurnsUsed != 0 {
		t.Fatal("the owner's message did not reset the budget")
	}
}

// TestWakeEvents: every committed write publishes a rooms event with the room
// id; a refusal, a duplicate and a GET publish none.
func TestWakeEvents(t *testing.T) {
	e := newEnv(t)
	t3seat, p := e.seat(cockpitapi.WakeKindT3), e.seat(cockpitapi.WakeKindPoll)
	if ev := e.wakes.take(); !slices.Equal(ev, []string{"rooms:", "rooms:"}) {
		t.Fatalf("two seats taken: %v", ev)
	}
	room := e.room(t3seat, p)
	steps := []struct {
		name string
		do   func()
		want []string
	}{
		{"an owner message", func() { e.say(room, "hello") }, []string{"rooms:" + room}},
		{"an owner message waking a t3 seat", func() { e.say(room, "@"+t3seat) }, []string{"rooms:" + room, "relay:"}},
		{"a post", func() { e.postOK(p, room, "hi") }, []string{"rooms:" + room}},
		{"a read that moves the cursor", func() { e.readAs(p, room) }, []string{"rooms:" + room}},
		{"a read with nothing new", func() { e.readAs(p, room) }, nil},
		{"a brief", func() { e.act(cockpitapi.RouteRoomsBrief, cockpitapi.BriefRoomRequest{Room: room, Seat: p, Text: "b"}) }, []string{"rooms:" + room}},
		{"a refused post", func() { e.postAs(p, "no-such", "x") }, nil},
		{"a request", func() {
			e.act(cockpitapi.RouteRoomsRequest, cockpitapi.RequestRoomPayload{RoomTarget: target("", p), Kind: "create", Name: "x room"})
		}, []string{"rooms:"}},
		{"a take of the same session", func() {
			req := e.takeReq(cockpitapi.WakeKindPoll)
			e.take(e.tokA, req)
			e.wakes.take()
			e.take(e.tokA, req)
		}, nil},
		{"a pass with no turn", func() { e.act(cockpitapi.RouteRoomsPass, target(room, p)) }, nil},
		{"a leave", func() { e.act(cockpitapi.RouteRoomsLeave, target(room, p)) }, []string{"rooms:" + room}},
	}
	for _, s := range steps {
		e.wakes.take()
		s.do()
		if got := e.wakes.take(); !slices.Equal(got, s.want) {
			t.Errorf("%s: events %v, want %v", s.name, got, s.want)
		}
	}
}

func TestTheRoomsEventIsAWakeTypeOfTheContract(t *testing.T) {
	if cockpitapi.StreamEventRooms != "rooms" {
		t.Fatal(cockpitapi.StreamEventRooms)
	}
}
