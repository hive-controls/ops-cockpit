package rooms

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

func (e *env) postID(bearer, seat, room, id, text, doing string) cockpitapi.PostRoomRequest {
	return cockpitapi.PostRoomRequest{RoomTarget: target(room, seat), ID: id, Text: text, Doing: doing}
}

// TestPostStoresWhatItSays: seq, author, doing, mentions, ask state and turn.
func TestPostStoresWhatItSays(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindT3)
	room := e.room(a, b)
	seq1 := e.say(room, "first")
	got := e.postOK(a, room, "hello @"+b+" and @ghost-seat, also @"+a+" and @owner")
	if got.Seq != seq1+1 {
		t.Fatalf("seq %d after %d", got.Seq, seq1)
	}
	if len(got.Started) != 1 || got.Started[0].Seat != b {
		t.Fatalf("started %+v, want b only (not the author, not the owner, not a stranger)", got.Started)
	}
	if !slices.Contains(got.Notes, "no seat @ghost-seat in this room") {
		t.Fatalf("notes %v: a name that is no seat of the room is said", got.Notes)
	}
	tr := e.transcript(room, "")
	var post cockpitapi.RoomMessageRecord
	for _, m := range tr.Messages {
		if m.Seq == got.Seq {
			post = m
		}
	}
	if post.Kind != cockpitapi.MessageKindSeat || post.Author != a || post.Doing != "testing" || post.Ask != cockpitapi.AskOpen ||
		!slices.Equal(post.Mentions, []string{b, "owner"}) || post.Body == "" {
		t.Fatalf("the stored post: %+v", post)
	}
	if len(tr.Messages) != 3 {
		t.Fatalf("messages: %v, want the owner's, the post and the line of b's turn", texts(tr.Messages))
	}
	line := tr.Messages[2]
	if line.Kind != cockpitapi.MessageKindSystem || line.Body != "Waking @"+b || line.TurnID == 0 || line.Author != "" {
		t.Fatalf("the turn line: %+v", line)
	}
	if len(tr.Turns) != 1 || tr.Turns[0].ID != line.TurnID || tr.Turns[0].Status != cockpitapi.TurnQueued || tr.Turns[0].Seat != b || tr.Turns[0].TriggerSeq != got.Seq {
		t.Fatalf("turns of the page: %+v", tr.Turns)
	}
	// The seat's doing is shown in the room's members.
	if m, _ := memberOf(e.detail(room), a); m.Doing != "testing" || m.DoingAt == "" {
		t.Fatalf("the member's doing: %+v", m)
	}
	// The ask is a prompt.
	if p := e.detail(room).Prompts; len(p) != 1 || p[0].Kind != cockpitapi.PromptAsk || p[0].Seq != got.Seq || p[0].Seat != a {
		t.Fatalf("prompts %+v", p)
	}
}

// TestPostRefusals: every refusal answers in the ErrorBody shape and stores nothing.
func TestPostRefusals(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	closed := e.room(a)
	e.sql(`UPDATE rooms_rooms SET status = 'closed', closed_at = '2026-12-14T00:00:00Z' WHERE id = ?`, closed)
	muted := e.room(a)
	e.sql(`UPDATE rooms_members SET muted = 1 WHERE room_id = ?`, muted)
	left := e.room(a)
	e.sql(`UPDATE rooms_members SET left_at = '2026-12-14T00:00:00Z' WHERE room_id = ?`, left)
	before := e.dump()
	for name, c := range map[string]struct {
		req  cockpitapi.PostRoomRequest
		want int
	}{
		"no id":                {e.postID(e.tokA, a, room, "", "x", "d"), 400},
		"an id with a space":   {e.postID(e.tokA, a, room, "a b", "x", "d"), 400},
		"an id over 128 bytes": {e.postID(e.tokA, a, room, strings.Repeat("i", 129), "x", "d"), 400},
		"empty text":           {e.postID(e.tokA, a, room, "i1", "", "d"), 400},
		"blank text":           {e.postID(e.tokA, a, room, "i2", " \n\t ", "d"), 400},
		"a control in doing":   {e.postID(e.tokA, a, room, "i4", "x", "a\nb"), 400},
		"NUL in text":          {e.postID(e.tokA, a, room, "i5", "a\x00b", "d"), 400},
		"no room":              {e.postID(e.tokA, a, "", "i6", "x", "d"), 400},
		"an unknown room":      {e.postID(e.tokA, a, "no-such-room", "i7", "x", "d"), 404},
		"a closed room":        {e.postID(e.tokA, a, closed, "i8", "x", "d"), 409},
		"a muted seat":         {e.postID(e.tokA, a, muted, "i9", "x", "d"), 403},
		"a seat that left":     {e.postID(e.tokA, a, left, "i10", "x", "d"), 403},
		"a seat not a member":  {e.postID(e.tokA, b, room, "i11", "x", "d"), 403},
	} {
		w := e.post(e.tokA, cockpitapi.RouteRoomsPost, c.req)
		refused(t, w, c.want)
		if e.dump() != before {
			t.Errorf("%s: a refused post stored something", name)
		}
	}
	// Text that is not valid UTF-8 never reaches the store.
	w := e.post(e.tokA, cockpitapi.RouteRoomsPost, []byte(`{"room":"`+room+`","seat":"`+a+`","id":"u1","text":"bad \xff","doing":"d"}`))
	refused(t, w, http.StatusBadRequest)
	if e.dump() != before {
		t.Error("an invalid UTF-8 post stored something")
	}
	// A body that is not JSON.
	refused(t, e.post(e.tokA, cockpitapi.RouteRoomsPost, "not json"), http.StatusBadRequest)
}

// TestWholeRequestCap: a body over cockpitapi.MaxRequestBytes is refused by the
// chain before any handler, in the error shape.
func TestWholeRequestCap(t *testing.T) {
	e := newEnv(t)
	a := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	before := e.dump()
	big := `{"room":"` + room + `","seat":"` + a + `","id":"big","doing":"d","text":"` + strings.Repeat("a", cockpitapi.MaxRequestBytes) + `"}`
	refused(t, e.post(e.tokA, cockpitapi.RouteRoomsPost, big), http.StatusRequestEntityTooLarge)
	if e.dump() != before {
		t.Fatal("an oversize body stored something")
	}
}

// TestReadReturnsTheNewestUnreadAndCountsTheRest.
func TestReadReturnsTheNewestUnreadAndCountsTheRest(t *testing.T) {
	e := newEnv(t)
	a := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	n := cockpitapi.RoomReadMaxUnread + 3
	for i := 1; i <= n; i++ {
		e.say(room, "m"+strconv.Itoa(i))
	}
	got := e.readAs(a, room)
	if len(got.Messages) != cockpitapi.RoomReadMaxUnread || got.Skipped != 3 {
		t.Fatalf("%d messages, skipped %d; want %d and 3", len(got.Messages), got.Skipped, cockpitapi.RoomReadMaxUnread)
	}
	if got.Messages[0].Body != "m4" || got.Messages[len(got.Messages)-1].Body != "m"+strconv.Itoa(n) {
		t.Fatalf("the read holds %q ... %q, want the newest", got.Messages[0].Body, got.Messages[len(got.Messages)-1].Body)
	}
	if again := e.readAs(a, room); len(again.Messages) != 0 || again.Skipped != 0 {
		t.Fatalf("the cursor moved to the newest returned: %+v", again)
	}
}

// TestReadCarriesBriefPinsAndWatcher.
func TestReadCarriesBriefPinsAndWatcher(t *testing.T) {
	e := newEnv(t)
	a, b := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindT3)
	room := e.room(a, b)
	if r := e.readAs(a, room); r.Brief != nil || len(r.Pins) != 0 || r.Watcher != nil {
		t.Fatalf("nothing yet: %+v", r)
	}
	mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsBrief, cockpitapi.BriefRoomRequest{Room: room, Seat: a, Text: "the plan"}), 200)
	txt := "decision: ship it"
	w := e.post(e.tokA, cockpitapi.RouteRoomsPin, cockpitapi.PinRoomRequest{Room: room, Seat: a, Text: &txt})
	mustStatus(t, w, 200)
	e.say(room, "after the brief")
	e.say(room, "@"+a+" ping")
	r := e.readAs(b, room)
	if r.Brief == nil || r.Brief.Summary != "the plan" || r.Brief.Author != a || r.Brief.Seq != 0 || r.Brief.MessagesSince != 3 {
		t.Fatalf("brief %+v", r.Brief)
	}
	if len(r.Pins) != 1 || r.Pins[0].Text != txt || r.Pins[0].Author != a {
		t.Fatalf("pins %+v", r.Pins)
	}
	if r.Watcher != nil {
		t.Fatalf("a t3 seat has no watcher: %+v", r.Watcher)
	}
	// The poll seat has a turn waiting: its replies say so.
	pw := decode[cockpitapi.RoomActionResponse](t, e.post(e.tokA, cockpitapi.RouteRoomsBusy, cockpitapi.BusyRoomRequest{Seat: a, Minutes: 5}))
	if pw.Watcher == nil || pw.Watcher.PollState != "woken" || !slices.Equal(pw.Watcher.Waiting, []string{room}) {
		t.Fatalf("watcher %+v", pw.Watcher)
	}
}
