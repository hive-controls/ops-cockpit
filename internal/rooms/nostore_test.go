package rooms

import (
	"net/http"
	"testing"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestAnswersAreNeverCached: the rooms answers that carry a transcript, a
// room or an invite code set Cache-Control: no-store, as every other lane
// does. (env.do checks the same of every rooms answer of every test.)
func TestAnswersAreNeverCached(t *testing.T) {
	e := newEnv(t)
	seat := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(seat)
	e.say(room, "@"+seat+" hello")
	for _, w := range []struct {
		name string
		h    http.Header
	}{
		{"list", e.get(e.creds.read, cockpitapi.RouteRooms).Header()},
		{"detail", e.get(e.creds.read, cockpitapi.RouteRooms+"/"+room).Header()},
		{"messages", e.get(e.creds.read, cockpitapi.RouteRooms+"/"+room+cockpitapi.RoomsMessagesSuffix).Header()},
		{"read", e.post(e.tokA, cockpitapi.RouteRoomsRead, cockpitapi.ReadRoomRequest{RoomTarget: target(room, seat)}).Header()},
		{"owner", e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: e.uniq("room") + " room"}).Header()},
	} {
		if got := w.h.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control %q, want no-store", w.name, got)
		}
	}
}
