package rooms

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// routeCase is one seat route with a body built for a seat (and room), as sent by
// machine `machine` (the identity the shared token must name).
type routeCase struct {
	name, route string
	body        func(seat, room, machine string) any
}

func identity(machine string) *cockpitapi.SeatIdentity {
	if machine == "" {
		return nil
	}
	return &cockpitapi.SeatIdentity{MachineID: machine, Repo: "r", Runtime: "x"}
}

func routeCases(e *env) []routeCase {
	txt := "a pinned note"
	tgt := func(seat, room, machine string) cockpitapi.RoomTarget {
		return cockpitapi.RoomTarget{Room: room, Seat: seat, Identity: identity(machine)}
	}
	return []routeCase{
		{"read", cockpitapi.RouteRoomsRead, func(s, r, m string) any { return cockpitapi.ReadRoomRequest{RoomTarget: tgt(s, r, m)} }},
		{"peek", cockpitapi.RouteRoomsRead, func(s, r, m string) any {
			zero := 0
			return cockpitapi.ReadRoomRequest{RoomTarget: tgt(s, r, m), SinceSeq: &zero}
		}},
		{"post", cockpitapi.RouteRoomsPost, func(s, r, m string) any {
			return cockpitapi.PostRoomRequest{RoomTarget: tgt(s, r, m), ID: e.uniq("t"), Text: "hi", Doing: "d"}
		}},
		{"pass", cockpitapi.RouteRoomsPass, func(s, r, m string) any { return tgt(s, r, m) }},
		{"brief", cockpitapi.RouteRoomsBrief, func(s, r, m string) any {
			return cockpitapi.BriefRoomRequest{Room: r, Seat: s, Identity: identity(m), Text: "plan"}
		}},
		{"busy", cockpitapi.RouteRoomsBusy, func(s, _, m string) any {
			return cockpitapi.BusyRoomRequest{Seat: s, Identity: identity(m), Minutes: 5}
		}},
		{"pin", cockpitapi.RouteRoomsPin, func(s, r, m string) any {
			return cockpitapi.PinRoomRequest{Room: r, Seat: s, Identity: identity(m), Text: &txt}
		}},
		{"react", cockpitapi.RouteRoomsReact, func(s, r, m string) any {
			return cockpitapi.ReactRoomRequest{Room: r, Seat: s, Identity: identity(m), Seq: 1, Reaction: "+1"}
		}},
		{"join", cockpitapi.RouteRoomsJoin, func(s, r, m string) any { return tgt(s, r, m) }},
		{"leave", cockpitapi.RouteRoomsLeave, func(s, r, m string) any { return tgt(s, r, m) }},
		{"request", cockpitapi.RouteRoomsRequest, func(s, r, m string) any {
			return cockpitapi.RequestRoomPayload{RoomTarget: tgt(s, "", m), Kind: "create", Name: "wanted room"}
		}},
	}
}

// TestSeatRoutesRefuseTheWrongCallerAndStoreNothing is the negative control of every
// seat route: no credential, a wrong one, the read tier, a human session, another
// machine's token, an unknown seat. The positive controls (the right machine, the
// admin tier) show that the same request is otherwise accepted.
func TestSeatRoutesRefuseTheWrongCallerAndStoreNothing(t *testing.T) {
	e := newEnv(t)
	seatA := e.seat(cockpitapi.WakeKindPoll) // machine-a's
	room := e.room(seatA)
	e.say(room, "a message to react to")
	cookie := e.humanCookie()
	bad := randSecret(t)

	routes := append(routeCases(e), routeCase{"take", cockpitapi.RouteRoomsSeatsTake, func(_, _, m string) any {
		r := e.takeReq(cockpitapi.WakeKindPoll)
		r.MachineID = m
		return r
	}})
	for _, rt := range routes {
		t.Run(rt.name, func(t *testing.T) {
			send := func(c call) *httptest.ResponseRecorder {
				c.method, c.path = "POST", rt.route
				return e.do(c)
			}
			body := func(seat, machine string) any { return rt.body(seat, room, machine) }
			before := e.dump()
			for _, c := range []struct {
				name     string
				call     call
				want     int
				notATake bool // for a take the request is a legitimate one
			}{
				{"no credential", call{body: body(seatA, "machine-a")}, 401, false},
				{"a wrong credential", call{body: body(seatA, "machine-a"), bearer: bad}, 401, false},
				{"the read tier", call{body: body(seatA, "machine-a"), bearer: e.creds.read}, 403, false},
				{"a human session", call{body: body(seatA, "machine-a"), cookie: cookie, origin: testOrigin}, 403, false},
				{"another machine's token", call{body: body(seatA, "machine-a"), bearer: e.tokB}, 403, false},
				{"another machine's token naming its own machine", call{body: body(seatA, "machine-b"), bearer: e.tokB}, 403, true},
				{"the shared token naming another machine", call{body: body(seatA, "machine-b"), bearer: e.creds.mach}, 403, true},
				{"a token naming a machine that is not its own", call{body: body(seatA, "machine-b"), bearer: e.tokA}, 403, false},
			} {
				if c.notATake && rt.name == "take" {
					continue
				}
				w := send(c.call)
				if w.Code != c.want {
					t.Errorf("%s: status %d, want %d: %s", c.name, w.Code, c.want, w.Body.String())
					continue
				}
				errorBody(t, w)
			}
			if rt.name != "take" {
				// An unknown seat is not found; a seat of no machine is not acted on by the shared token.
				refused(t, send(call{body: body("no-such-seat", "machine-a"), bearer: e.tokA}), http.StatusNotFound)
				refused(t, send(call{body: body(seatA, ""), bearer: e.creds.mach}), http.StatusBadRequest)
			}
			if e.dump() != before {
				t.Error("a refused request stored something")
			}
			// Positive controls: the seat's own machine, the shared token naming it, the admin tier.
			for name, c := range map[string]call{
				"its own machine":                     {body: body(seatA, "machine-a"), bearer: e.tokA},
				"its own machine, no identity":        {body: body(seatA, ""), bearer: e.tokA},
				"the shared token naming the machine": {body: body(seatA, "machine-a"), bearer: e.creds.mach},
				"the admin tier":                      {body: body(seatA, "machine-a"), bearer: e.creds.admin},
			} {
				if rt.name == "take" {
					c.body = body("", "machine-a")
					if name == "its own machine, no identity" {
						c.body = body("", "")
					}
				}
				if w := send(c); w.Code != 200 {
					t.Errorf("%s: status %d, want 200: %s", name, w.Code, w.Body.String())
				}
			}
		})
	}
}

// TestTheAdminTierActsOnAnySeat: a seat of machine-b is acted on by the admin tier
// without naming the machine, and never by machine-a's token.
func TestTheAdminTierActsOnAnySeat(t *testing.T) {
	e := newEnv(t)
	seatB := e.seatOn(e.tokB, "machine-b", cockpitapi.WakeKindPoll)
	busy := cockpitapi.BusyRoomRequest{Seat: seatB, Minutes: 5}
	refused(t, e.post(e.tokA, cockpitapi.RouteRoomsBusy, busy), http.StatusForbidden)
	mustStatus(t, e.post(e.creds.admin, cockpitapi.RouteRoomsBusy, busy), 200)
	mustStatus(t, e.post(e.tokB, cockpitapi.RouteRoomsBusy, cockpitapi.BusyRoomRequest{Seat: seatB, Clear: true}), 200)
	// A seat is found by its session too, on its own machine only.
	sessionOnly := cockpitapi.BusyRoomRequest{Identity: &cockpitapi.SeatIdentity{MachineID: "machine-b"}, SessionID: "no-such", Minutes: 5}
	refused(t, e.post(e.tokB, cockpitapi.RouteRoomsBusy, sessionOnly), http.StatusNotFound)
	req := e.takeReq(cockpitapi.WakeKindPoll)
	req.MachineID = "machine-b"
	got := decode[cockpitapi.TakeSeatResponse](t, e.post(e.tokB, cockpitapi.RouteRoomsSeatsTake, req))
	byID := cockpitapi.BusyRoomRequest{Identity: &cockpitapi.SeatIdentity{MachineID: "machine-b"}, SessionID: req.SessionID, Minutes: 5}
	if w := e.post(e.tokB, cockpitapi.RouteRoomsBusy, byID); w.Code != 200 {
		t.Fatalf("a seat found by its session: %d %s", w.Code, w.Body.String())
	}
	byID.Identity.MachineID = "machine-a"
	refused(t, e.post(e.tokA, cockpitapi.RouteRoomsBusy, byID), http.StatusNotFound)
	_ = got
}

// TestGETsAreTheReadTier: every GET route takes the read tier, the machine tier,
// the admin tier and a human session, and nothing else.
func TestGETsAreTheReadTier(t *testing.T) {
	e := newEnv(t)
	a := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(a)
	cookie := e.humanCookie()
	for _, path := range []string{
		cockpitapi.RouteRooms, cockpitapi.RouteRooms + "?status=closed", cockpitapi.RouteRoomsListed, cockpitapi.RouteRoomsRequests,
		cockpitapi.RouteRooms + "/" + room, cockpitapi.RouteRooms + "/" + room + cockpitapi.RoomsMessagesSuffix,
	} {
		refused(t, e.do(call{method: "GET", path: path}), http.StatusUnauthorized)
		refused(t, e.do(call{method: "GET", path: path, bearer: randSecret(t)}), http.StatusUnauthorized)
		for name, c := range map[string]call{
			"read": {bearer: e.creds.read}, "machine": {bearer: e.tokA}, "shared machine": {bearer: e.creds.mach},
			"admin": {bearer: e.creds.admin}, "human": {cookie: cookie},
		} {
			c.method, c.path = "GET", path
			if w := e.do(c); w.Code != 200 {
				t.Errorf("GET %s as %s: %d %s", path, name, w.Code, w.Body.String())
			}
		}
		// A write method on a read route is refused: GET routes have no other method.
		for _, m := range []string{"POST", "PUT", "DELETE"} {
			if w := e.do(call{method: m, path: path, bearer: e.creds.admin, body: "{}"}); w.Code != http.StatusMethodNotAllowed && w.Code != http.StatusNotFound {
				t.Errorf("%s %s: %d, want 405 or 404", m, path, w.Code)
			}
		}
	}
	// An id the server holds no room for is 404 on both room GETs.
	refused(t, e.get(e.creds.read, cockpitapi.RouteRooms+"/no-such"), http.StatusNotFound)
	refused(t, e.get(e.creds.read, cockpitapi.RouteRooms+"/no-such"+cockpitapi.RoomsMessagesSuffix), http.StatusNotFound)
}

// TestARequestIsNotConfirmedByASeat: request/confirm is served and refuses a seat, with a
// hint to the Cockpit; it is a machine route, so the other tiers do not reach it.
func TestARequestIsNotConfirmedByASeat(t *testing.T) {
	e := newEnv(t)
	for _, tok := range []string{e.tokA, e.creds.admin} {
		body := refused(t, e.post(tok, cockpitapi.RouteRoomsRequestConfirm, cockpitapi.ConfirmRoomRequest{Request: "rq-1"}), http.StatusForbidden)
		if !strings.Contains(body.Hint, "Cockpit") {
			t.Errorf("the refusal's hint is %q", body.Hint)
		}
	}
	refused(t, e.post(e.creds.read, cockpitapi.RouteRoomsRequestConfirm, "{}"), http.StatusForbidden)
	refused(t, e.post("", cockpitapi.RouteRoomsRequestConfirm, "{}"), http.StatusUnauthorized)
}
