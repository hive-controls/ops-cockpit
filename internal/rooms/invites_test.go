package rooms

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// ---- helpers ------------------------------------------------------------

// asPerson is an owner action by a person signed in to the Cockpit.
func (e *env) asPerson(action string, req ownerReq) *httptest.ResponseRecorder {
	e.t.Helper()
	if e.person == "" {
		e.person = e.humanCookie()
	}
	return e.do(call{method: "POST", path: cockpitapi.RouteRoomsOwner + "/" + action, body: req, cookie: e.person, origin: testOrigin})
}

// inviteOK makes one invite (the admin tier, no daemon start) and returns it.
func (e *env) inviteOK(room string, sp cockpitapi.InviteSpec) cockpitapi.RoomInvite {
	e.t.Helper()
	r := e.ownerOK(cockpitapi.RoomOwnerInvite, ownerReq{Room: room, Invites: []cockpitapi.InviteSpec{sp}})
	if len(r.Invites) != 1 {
		e.t.Fatalf("invite answered %+v", r)
	}
	return r.Invites[0]
}

func (e *env) showInvite(id string) cockpitapi.RoomInvite {
	e.t.Helper()
	r := e.ownerOK(cockpitapi.RoomOwnerShowInvite, ownerReq{Invite: id})
	if len(r.Invites) != 1 {
		e.t.Fatalf("show_invite answered %+v", r)
	}
	return r.Invites[0]
}

func (e *env) acceptAs(tok, machine, code, session string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.post(tok, cockpitapi.RouteRoomsAccept, cockpitapi.AcceptInviteRequest{Code: code, MachineID: machine,
		Repo: "repo-" + session, Runtime: "test", SessionID: session, WakeKind: cockpitapi.WakeKindPoll})
}

// claimStarts is machine-a's claim, saying whether it allows daemon starts and in which repos.
func (e *env) claimStarts(epoch string, starts bool, repos ...string) cockpitapi.RelayClaimResponse {
	e.t.Helper()
	w := e.post(e.tokA, cockpitapi.RouteRoomsRelayClaim, cockpitapi.RelayClaimRequest{Label: "test", MachineID: "machine-a",
		RelayStartedAt: epoch, Repos: append([]string{}, repos...), Runtimes: []string{}, StartSessions: starts})
	mustStatus(e.t, w, http.StatusOK)
	return decode[cockpitapi.RelayClaimResponse](e.t, w)
}

func (e *env) started(invite string, ok bool, reason string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.post(e.tokA, cockpitapi.RouteRoomsRelayStarted, cockpitapi.RelayStartResult{Invite: invite, MachineID: "machine-a", OK: ok, Reason: reason})
}

func (e *env) seatInvites(seat string) map[string]cockpitapi.RoomInvite {
	e.t.Helper()
	w := e.act(cockpitapi.RouteRoomsSeatInvites, cockpitapi.RoomTarget{Seat: seat})
	mustStatus(e.t, w, http.StatusOK)
	out := map[string]cockpitapi.RoomInvite{}
	for _, x := range decode[cockpitapi.InviteListResponse](e.t, w).Invites {
		out[x.Seat] = x
	}
	return out
}

// led is a room of the members with the first as its lead.
func (e *env) led(members ...string) string {
	e.t.Helper()
	room := e.room(members...)
	e.ownerOK(cockpitapi.RoomOwnerSetLead, ownerReq{Room: room, Seat: members[0]})
	return room
}

// askTo is where the open ask seq goes ("" the owner); "closed" when it is not open.
func (e *env) askTo(room string, seq int) string {
	e.t.Helper()
	var to string
	if err := e.db.QueryRow(`SELECT CASE state WHEN 'open' THEN ask_to ELSE 'closed' END FROM rooms_asks WHERE room_id = ? AND seq = ?`,
		room, seq).Scan(&to); err != nil {
		e.t.Fatalf("ask #%d: %v", seq, err)
	}
	return to
}

func (e *env) postFwd(seat, room, text string, forward int) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.post(e.tokA, cockpitapi.RouteRoomsPost, cockpitapi.PostRoomRequest{RoomTarget: target(room, seat), ID: e.uniq("p"),
		Text: text, Forward: forward})
}

// ---- codes ----------------------------------------------------------------

// TestAnInviteCodeIsDerivedNotStored: the code is the same each time it is shown
// and after a restart, is in no table, no log, no error body and no list a reader
// sees, and stops working when the session key is lost (a restore without it).
func TestAnInviteCodeIsDerivedNotStored(t *testing.T) {
	e := newEnv(t)
	room := e.room()
	iv := e.inviteOK(room, cockpitapi.InviteSpec{Seat: "helper", MachineID: "machine-a", Brief: "help"})
	if iv.Status != cockpitapi.InviteOpen || iv.MachineID != "machine-a" || !strings.HasPrefix(iv.Code, iv.ID+".") || iv.ExpiresAt == "" {
		t.Fatalf("invite %+v", iv)
	}
	secret := strings.TrimPrefix(iv.Code, iv.ID+".")
	if got := e.showInvite(iv.ID).Code; got != iv.Code {
		t.Fatalf("show_invite gave %q, the invite %q", got, iv.Code)
	}
	for _, x := range e.detail(room).Invites {
		if x.Code != "" {
			t.Fatal("the room's detail shows a code")
		}
	}
	for _, bad := range []string{iv.Code + "x", iv.ID + "." + strings.Repeat("a", len(secret)), "iv-aaaaaaaaaaaaaaaa." + secret, secret, ""} {
		w := e.acceptAs(e.tokA, "machine-a", bad, "s-guess")
		refused(t, w, http.StatusNotFound)
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("an error body repeats the code: %s", w.Body.String())
		}
	}
	if strings.Contains(e.dump(), secret) {
		t.Fatal("the code is stored")
	}

	e.restart() // the same session key: the same code
	if got := e.showInvite(iv.ID).Code; got != iv.Code {
		t.Fatalf("after a restart the code is %q, was %q", got, iv.Code)
	}
	e.stop() // a restore without the session key: the open invite's code stops working
	if err := os.Remove(filepath.Join(e.dir, session.SessionKeyFile)); err != nil {
		t.Fatal(err)
	}
	e.start()
	if got := e.showInvite(iv.ID).Code; got == iv.Code || got == "" {
		t.Fatalf("with a new session key the code is %q", got)
	}
	refused(t, e.acceptAs(e.tokA, "machine-a", iv.Code, "s-old"), http.StatusNotFound)
	if strings.Contains(e.logs.String(), secret) {
		t.Fatal("the code is in the log")
	}
}

// TestAcceptRules: the machine, a session that holds a seat, the repeat by the same
// session (404 once its seat is deleted), another session, revoked and expired.
func TestAcceptRules(t *testing.T) {
	e := newEnv(t)
	room := e.room()
	iv := e.inviteOK(room, cockpitapi.InviteSpec{Seat: "guest", MachineID: "machine-a"})
	refused(t, e.acceptAs(e.tokB, "machine-b", iv.Code, "s-b"), http.StatusForbidden)
	holder := e.takeReq(cockpitapi.WakeKindPoll)
	w := e.take(e.tokA, holder)
	mustStatus(t, w, http.StatusOK)
	held := decode[cockpitapi.TakeSeatResponse](t, w).Seat.Handle
	if b := refused(t, e.acceptAs(e.tokA, "machine-a", iv.Code, holder.SessionID), http.StatusConflict); !strings.Contains(b.Error, "@"+held) {
		t.Fatalf("the 409 does not name the seat: %+v", b)
	}

	r := decode[cockpitapi.AcceptInviteResponse](t, e.acceptAs(e.tokA, "machine-a", iv.Code, "s-new"))
	if r.Seat.Handle != "guest" || r.Room.ID != room || r.Invite.Status != cockpitapi.InviteAccepted || r.Invite.Code != "" {
		t.Fatalf("accept answered %+v", r)
	}
	if _, ok := memberOf(e.detail(room), "guest"); !ok {
		t.Fatal("the accepted seat is not a member")
	}
	mustStatus(t, e.acceptAs(e.tokA, "machine-a", iv.Code, "s-new"), http.StatusOK)
	refused(t, e.acceptAs(e.tokA, "machine-a", iv.Code, "s-other"), http.StatusNotFound)
	e.ownerOK(cockpitapi.RoomOwnerDeleteSeat, ownerReq{Seat: "guest"})
	refused(t, e.acceptAs(e.tokA, "machine-a", iv.Code, "s-new"), http.StatusNotFound)

	two := e.inviteOK(room, cockpitapi.InviteSpec{Seat: "second", MachineID: "machine-a"})
	e.ownerOK(cockpitapi.RoomOwnerRevokeInvite, ownerReq{Invite: two.ID})
	refused(t, e.acceptAs(e.tokA, "machine-a", two.Code, "s-two"), http.StatusNotFound)
	three := e.inviteOK(room, cockpitapi.InviteSpec{Seat: "second", MachineID: "machine-a"}) // a revoked invite frees its handle
	e.clock.Advance(24*time.Hour + time.Minute)
	if got := e.showInvite(three.ID); got.Status != cockpitapi.InviteExpired || got.Code != "" {
		t.Fatalf("an invite opened a day ago reads %+v", got)
	}
	refused(t, e.acceptAs(e.tokA, "machine-a", three.Code, "s-three"), http.StatusNotFound)
}

// TestAnInviteHoldsItsHandle: a take naming it, or an alias with it, is 409, and a
// handle the server makes up skips it.
func TestAnInviteHoldsItsHandle(t *testing.T) {
	e := newEnv(t)
	e.inviteOK(e.room(), cockpitapi.InviteSpec{Seat: "alpha", MachineID: "machine-a"})
	req := e.takeReq(cockpitapi.WakeKindPoll)
	req.Handle = "alpha"
	refused(t, e.take(e.tokA, req), http.StatusConflict)
	req = e.takeReq(cockpitapi.WakeKindPoll)
	req.Alias = "alpha"
	refused(t, e.take(e.tokA, req), http.StatusConflict)
	req = e.takeReq(cockpitapi.WakeKindPoll)
	req.Repo = "work/alpha"
	w := e.take(e.tokA, req)
	mustStatus(t, w, http.StatusOK)
	if h := decode[cockpitapi.TakeSeatResponse](t, w).Seat.Handle; h == "alpha" {
		t.Fatal("the default handle is the one an invite holds")
	}
}

// TestInviteActionsWorkOnAClosedRoom: show_invite and revoke_invite.
func TestInviteActionsWorkOnAClosedRoom(t *testing.T) {
	e := newEnv(t)
	room := e.room()
	iv := e.inviteOK(room, cockpitapi.InviteSpec{Seat: "late", MachineID: "machine-a"})
	e.ownerOK(cockpitapi.RoomOwnerClose, ownerReq{Room: room})
	if got := e.showInvite(iv.ID); got.Status != cockpitapi.InviteRevoked {
		t.Fatalf("an invite of a closed room reads %+v", got)
	}
	e.ownerOK(cockpitapi.RoomOwnerRevokeInvite, ownerReq{Invite: iv.ID})
}

// ---- requests -------------------------------------------------------------

// TestARepeatedInviteRequest: the same invites are the same request; other invites
// are 409 naming the pending one.
func TestARepeatedInviteRequest(t *testing.T) {
	e := newEnv(t)
	lead := e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead)
	p := cockpitapi.RequestRoomPayload{Kind: cockpitapi.RequestKindInvite, RoomTarget: cockpitapi.RoomTarget{Room: room},
		Invites: []cockpitapi.InviteSpec{{Seat: "one", Brief: "b"}}}
	first := e.askFor(lead, p)
	if again := e.askFor(lead, p); again != first {
		t.Fatalf("a repeat made %s beside %s", again, first)
	}
	p.Invites = []cockpitapi.InviteSpec{{Seat: "two"}}
	p.RoomTarget = target(room, lead)
	if b := refused(t, e.act(cockpitapi.RouteRoomsRequest, p), http.StatusConflict); !strings.Contains(b.Error, first) {
		t.Fatalf("the 409 does not name %s: %+v", first, b)
	}
}

// TestARequestShowsTheSameRoomNameEverywhere: the answer to asking, the list and the
// answer to approving or denying all carry the name of the request's room ("" for a
// create request, which names no room).
func TestARequestShowsTheSameRoomNameEverywhere(t *testing.T) {
	for _, decision := range []string{cockpitapi.RoomOwnerConfirmRequest, cockpitapi.RoomOwnerDenyRequest} {
		for _, kind := range []string{cockpitapi.RequestKindInvite, cockpitapi.RequestKindJoin, cockpitapi.RequestKindCreate} {
			t.Run(decision+"/"+kind, func(t *testing.T) {
				e := newEnv(t)
				seat := e.seat(cockpitapi.WakeKindPoll)
				p := cockpitapi.RequestRoomPayload{Kind: kind, Invites: []cockpitapi.InviteSpec{{Seat: "one"}}}
				want := ""
				switch kind {
				case cockpitapi.RequestKindInvite:
					p.Room = e.led(seat)
					if err := e.db.QueryRow(`SELECT name FROM rooms_rooms WHERE id = ?`, p.Room).Scan(&want); err != nil || want == "" {
						t.Fatalf("the room's name %q: %v", want, err)
					}
				case cockpitapi.RequestKindJoin:
					p.Room, want = decode[cockpitapi.RoomOwnerResponse](t, e.owner(cockpitapi.RoomOwnerCreate,
						cockpitapi.RoomOwnerRequest{Name: "named room", Listed: true})).Room, "named room"
					p.Invites = nil
				default:
					p.Name = "new room"
				}
				p.RoomTarget = target(p.Room, seat)
				w := e.act(cockpitapi.RouteRoomsRequest, p)
				mustStatus(t, w, http.StatusOK)
				asked := decode[cockpitapi.RequestRoomResponse](t, w).Request
				listed := decode[cockpitapi.RoomRequestListResponse](t, e.get(e.creds.read, cockpitapi.RouteRoomsRequests)).Requests
				decided := e.ownerOK(decision, ownerReq{Request: asked.ID}).Request
				if len(listed) != 1 || asked.RoomName != want || listed[0].RoomName != want || decided == nil || decided.RoomName != want {
					t.Fatalf("room_name: asked %q, listed %+v, decided %+v, want %q", asked.RoomName, listed, decided, want)
				}
			})
		}
	}
}

// TestDeletingASeatRevokesTheInvitesItAskedFor: pending and open ones; a takeover
// of its handle keeps them.
func TestDeletingASeatRevokesTheInvitesItAskedFor(t *testing.T) {
	e := newEnv(t)
	lead := e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead)
	ask := func(handle string) string {
		return e.askFor(lead, cockpitapi.RequestRoomPayload{Kind: cockpitapi.RequestKindInvite, RoomTarget: cockpitapi.RoomTarget{Room: room},
			Invites: []cockpitapi.InviteSpec{{Seat: handle}}})
	}
	e.ownerOK(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: ask("open-one")})
	ask("pending-one")
	if got := e.seatInvites(lead); got["open-one"].Status != cockpitapi.InviteOpen || got["open-one"].Code == "" ||
		got["pending-one"].Status != cockpitapi.InvitePending || got["pending-one"].Code != "" {
		t.Fatalf("the seat's invites: %+v", got)
	}

	e.readAs(lead, room) // the approval's turn ends: a takeover waits for no turn
	e.postOK(lead, room, "thanks")
	e.sql(`UPDATE rooms_seats SET last_seen = ? WHERE handle = ?`, stamp(e.clock.Now().Add(-25*time.Hour)), lead)
	req := e.takeReq(cockpitapi.WakeKindPoll)
	req.Handle = lead
	mustStatus(t, e.take(e.tokA, req), http.StatusOK)
	if n := e.count(`SELECT COUNT(*) FROM rooms_invites WHERE asked_by = ? AND status IN ('open', 'pending')`, lead); n != 2 {
		t.Fatalf("after a takeover %d invites are live, want 2", n)
	}

	e.ownerOK(cockpitapi.RoomOwnerDeleteSeat, ownerReq{Seat: lead})
	if n := e.count(`SELECT COUNT(*) FROM rooms_invites WHERE status = 'revoked'`); n != 2 {
		t.Fatalf("after the delete %d invites are revoked, want 2", n)
	}
}

// TestASeatSeesADaemonStartsCodeOnlyOnceItFailed, and the owner always.
func TestASeatSeesADaemonStartsCodeOnlyOnceItFailed(t *testing.T) {
	e := newEnv(t)
	lead := e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead)
	e.claimStarts("ep", true, "repo-w")
	rq := e.askFor(lead, cockpitapi.RequestRoomPayload{Kind: cockpitapi.RequestKindInvite, RoomTarget: cockpitapi.RoomTarget{Room: room},
		Invites: []cockpitapi.InviteSpec{{Seat: "by-hand"}, {Seat: "by-daemon", Repo: "repo-w", AutoStart: true}}})
	refused(t, e.owner(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: rq}), http.StatusForbidden)
	mustStatus(t, e.asPerson(cockpitapi.RoomOwnerConfirmRequest, ownerReq{Request: rq}), http.StatusOK)

	got := e.seatInvites(lead)
	daemon := got["by-daemon"]
	if got["by-hand"].Code == "" || daemon.Code != "" || daemon.Start != cockpitapi.StartWaiting {
		t.Fatalf("the seat's invites: %+v", got)
	}
	code := e.showInvite(daemon.ID).Code
	if code == "" {
		t.Fatal("show_invite gives no code for a daemon start")
	}
	if starts := e.claimStarts("ep", true, "repo-w").Starts; len(starts) != 1 || starts[0].Code != code {
		t.Fatalf("starts %+v", starts)
	}
	if e.seatInvites(lead)["by-daemon"].Code != "" {
		t.Fatal("the seat sees the code of a start under way")
	}
	mustStatus(t, e.started(daemon.ID, false, "no terminal"), http.StatusOK)
	if got := e.seatInvites(lead)["by-daemon"]; got.Code != code || got.Start != cockpitapi.StartFailed {
		t.Fatalf("after the start failed the seat sees %+v", got)
	}
}

// ---- daemon starts --------------------------------------------------------

// TestDaemonStarts: what the machine allows, the person-only rule, a start handed
// once and only to a claim that allows starts, a restart and the time limit
// failing it, and a late result still recorded while the invite is open.
func TestDaemonStarts(t *testing.T) {
	e := newEnv(t)
	room := e.room()
	spec := cockpitapi.InviteSpec{Seat: "worker", MachineID: "machine-a", Repo: "repo-w", AutoStart: true, Provider: "prov", Model: "mod"}
	invite := func(sp cockpitapi.InviteSpec) *httptest.ResponseRecorder {
		return e.asPerson(cockpitapi.RoomOwnerInvite, ownerReq{Room: room, Invites: []cockpitapi.InviteSpec{sp}})
	}
	if b := refused(t, invite(spec), http.StatusConflict); !strings.Contains(b.Error, "machine-a") {
		t.Fatalf("%+v", b)
	}
	e.claimStarts("ep1", true, "repo-other")
	if b := refused(t, invite(spec), http.StatusConflict); !strings.Contains(b.Error, "repo-w") {
		t.Fatalf("%+v", b)
	}
	e.claimStarts("ep1", true, "repo-w")
	refused(t, e.owner(cockpitapi.RoomOwnerInvite, ownerReq{Room: room, Invites: []cockpitapi.InviteSpec{spec}}), http.StatusForbidden)
	for _, half := range []cockpitapi.InviteSpec{{Provider: "prov"}, {Model: "mod"}} { // provider and model go together
		sp := spec
		sp.Provider, sp.Model = half.Provider, half.Model
		refused(t, invite(sp), http.StatusBadRequest)
	}
	iv := decode[cockpitapi.RoomOwnerResponse](t, invite(spec)).Invites[0]
	if iv.Start != cockpitapi.StartWaiting {
		t.Fatalf("%+v", iv)
	}

	if got := e.claimStarts("ep1", false).Starts; len(got) != 0 {
		t.Fatalf("a claim without starts got %+v", got)
	}
	got := e.claimStarts("ep1", true, "repo-w").Starts
	want := cockpitapi.RelayStart{Invite: iv.ID, Room: room, Seat: "worker", Code: e.showInvite(iv.ID).Code, Repo: "repo-w", Provider: "prov", Model: "mod"}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("starts %+v, want %+v", got, want)
	}
	if again := e.claimStarts("ep1", true, "repo-w").Starts; len(again) != 0 {
		t.Fatalf("a start was handed out twice: %+v", again)
	}
	if x := e.showInvite(iv.ID); x.Start != cockpitapi.StartStarting {
		t.Fatalf("%+v", x)
	}

	e.claimStarts("ep2", true, "repo-w") // the daemon restarted: the start fails at once
	if x := e.showInvite(iv.ID); x.Start != cockpitapi.StartFailed || x.Reason != reasonRestarted || x.Status != cockpitapi.InviteOpen {
		t.Fatalf("after a restart %+v", x)
	}
	mustStatus(t, e.started(iv.ID, true, ""), http.StatusOK) // a late result is still recorded
	if x := e.showInvite(iv.ID); x.Start != cockpitapi.StartStarted {
		t.Fatalf("a late result was not recorded: %+v", x)
	}
	before := e.dump()
	mustStatus(t, e.started(iv.ID, false, "again"), http.StatusOK)
	if e.dump() != before {
		t.Fatal("a result for an ended start changed something")
	}
	refused(t, e.post(e.tokB, cockpitapi.RouteRoomsRelayStarted, cockpitapi.RelayStartResult{Invite: iv.ID, MachineID: "machine-b", OK: true}), http.StatusForbidden)
	refused(t, e.started("iv-aaaaaaaaaaaaaaaa", true, ""), http.StatusNotFound)

	spec.Seat = "worker-two"
	two := decode[cockpitapi.RoomOwnerResponse](t, invite(spec)).Invites[0]
	if got := e.claimStarts("ep2", true, "repo-w").Starts; len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	e.clock.Advance(21 * time.Minute)
	if x := e.showInvite(two.ID); x.Start != cockpitapi.StartFailed || x.Reason != reasonNoStart {
		t.Fatalf("a start with no result in 20 minutes reads %+v", x)
	}
	mustStatus(t, e.started(two.ID, true, ""), http.StatusOK)
	if x := e.showInvite(two.ID); x.Start != cockpitapi.StartStarted {
		t.Fatalf("a result after the time limit was not recorded: %+v", x)
	}
}

// TestAClaimThatChangesItsStartsIsStored, even inside the heartbeat, and an idle
// claim that allows starts still gets a start that waits for it.
func TestAClaimThatChangesItsStartsIsStored(t *testing.T) {
	e := newEnv(t)
	starts := func() (allowed int, repos string) {
		t.Helper()
		if err := e.db.QueryRow(`SELECT start_sessions, start_repos FROM rooms_relays WHERE machine_id = 'machine-a'`).Scan(&allowed, &repos); err != nil {
			t.Fatal(err)
		}
		return allowed, repos
	}
	e.claimStarts("ep", false)
	e.claimStarts("ep", true, "repo-w")
	if a, r := starts(); a != 1 || r != `["repo-w"]` {
		t.Fatalf("stored %d %s", a, r)
	}
	e.claimStarts("ep", true, "repo-w", "repo-x")
	if _, r := starts(); r != `["repo-w","repo-x"]` {
		t.Fatalf("stored %s", r)
	}
	before := e.dump()
	e.claimStarts("ep", true, "repo-w", "repo-x")
	if e.dump() != before {
		t.Fatal("a claim that changes nothing wrote")
	}
	iv := e.inviteOKAsPerson(e.room(), cockpitapi.InviteSpec{Seat: "spawned", MachineID: "machine-a", Repo: "repo-x", AutoStart: true})
	if got := e.claimStarts("ep", true, "repo-w", "repo-x").Starts; len(got) != 1 || got[0].Invite != iv.ID {
		t.Fatalf("an idle claim was not handed the waiting start: %+v", got)
	}
	e.claimStarts("ep", false)
	if a, r := starts(); a != 0 || r != `[]` {
		t.Fatalf("stored %d %s", a, r)
	}
}

func (e *env) inviteOKAsPerson(room string, sp cockpitapi.InviteSpec) cockpitapi.RoomInvite {
	e.t.Helper()
	return decode[cockpitapi.RoomOwnerResponse](e.t, e.asPerson(cockpitapi.RoomOwnerInvite, ownerReq{Room: room, Invites: []cockpitapi.InviteSpec{sp}})).Invites[0]
}

// ---- the lead ----------------------------------------------------------------

// TestAnAskGoesToTheLeadAndBack: a member's ask goes to the lead and starts its
// turn; when that turn ends without a post of the lead, and when the lead is
// muted, the open asks become the owner's.
func TestAnAskGoesToTheLeadAndBack(t *testing.T) {
	e := newEnv(t)
	lead, m := e.seat(cockpitapi.WakeKindT3), e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead, m)
	e.readAs(m, room)
	r := e.postOK(m, room, "@owner may I go on?")
	if !slices.ContainsFunc(r.Started, func(s cockpitapi.SeatRef) bool { return s.Seat == lead }) || len(r.Notes) == 0 {
		t.Fatalf("the ask answered %+v", r)
	}
	if to := e.askTo(room, r.Seq); to != lead {
		t.Fatalf("the ask went to %q", to)
	}
	tu, ok := handed(e.claim("ep"), room, lead)
	if !ok {
		t.Fatal("the lead's turn was not handed out")
	}
	e.done(idOf(t, tu), true, "") // silent: the lead did not post
	if to := e.askTo(room, r.Seq); to != "" {
		t.Fatalf("after the lead's silent turn the ask goes to %q", to)
	}

	e.readAs(m, room)
	two := e.postOK(m, room, "@owner and this?").Seq
	if to := e.askTo(room, two); to != lead {
		t.Fatalf("the second ask went to %q", to)
	}
	e.ownerOK(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: lead, On: flag(true)})
	if to := e.askTo(room, two); to != "" {
		t.Fatalf("after the lead was muted the ask goes to %q", to)
	}
	e.readAs(m, room)
	if to := e.askTo(room, e.postOK(m, room, "@owner a third?").Seq); to != "" {
		t.Fatalf("an ask while the lead is muted went to %q", to)
	}
}

// TestAnAskGoesToTheOwnerWhenTheLeadCannotAnswer: during a turn the owner caused,
// and when the lead has no session or is silent.
func TestAnAskGoesToTheOwnerWhenTheLeadCannotAnswer(t *testing.T) {
	e := newEnv(t)
	lead, m := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead, m)
	e.say(room, "@"+m+" please look")
	e.readAs(m, room)
	if to := e.askTo(room, e.postOK(m, room, "@owner which one?").Seq); to != "" {
		t.Fatalf("an ask in a turn the owner caused went to %q", to)
	}

	lead2, m2 := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room2 := e.led(lead2, m2)
	e.sql(`UPDATE rooms_seats SET last_seen = ? WHERE handle = ?`, stamp(e.clock.Now().Add(-25*time.Hour)), lead2)
	e.readAs(m2, room2)
	if to := e.askTo(room2, e.postOK(m2, room2, "@owner anyone?").Seq); to != "" {
		t.Fatalf("an ask to a silent lead went to %q", to)
	}
	e.sql(`UPDATE rooms_seats SET last_seen = ?, session_id = '' WHERE handle = ?`, stamp(e.clock.Now()), lead2)
	e.readAs(m2, room2)
	if to := e.askTo(room2, e.postOK(m2, room2, "@owner still?").Seq); to != "" {
		t.Fatalf("an ask to a lead with no session went to %q", to)
	}
}

// TestAnAskAndItsForwardEndTogether: the lead forwards an ask; the owner's answer
// to the forward answers the ask and gives the asker a turn; a dismiss of a
// forward dismisses its ask.
func TestAnAskAndItsForwardEndTogether(t *testing.T) {
	e := newEnv(t)
	lead, m := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead, m)
	ask := func(text string) int {
		e.readAs(m, room)
		return e.postOK(m, room, text).Seq
	}
	forward := func(q int) int {
		e.readAs(lead, room)
		w := e.postFwd(lead, room, "@owner passing on #"+strconv.Itoa(q), q)
		mustStatus(t, w, http.StatusOK)
		return decode[cockpitapi.PostRoomResponse](t, w).Seq
	}
	q := ask("@owner may I merge?")
	refused(t, e.postFwd(m, room, "@owner mine", q), http.StatusForbidden)
	f := forward(q)
	if e.askTo(room, q) != lead || e.askTo(room, f) != "" {
		t.Fatalf("ask %q forward %q", e.askTo(room, q), e.askTo(room, f))
	}
	e.say(room, "@"+lead+" yes")
	if e.askTo(room, q) != "closed" || e.askTo(room, f) != "closed" {
		t.Fatal("the owner's answer to the forward did not end both")
	}
	if ts := turnsOf(e.detail(room), m); len(ts) == 0 || ts[len(ts)-1].Status != cockpitapi.TurnQueued {
		t.Fatalf("the asker has no turn for the answer: %+v", ts)
	}
	refused(t, e.postFwd(lead, room, "@owner again", q), http.StatusConflict)

	e.readAs(m, room) // the answer's turn ends: an ask during it goes to the owner
	e.postOK(m, room, "thanks")
	q = ask("@owner and deploy?")
	f = forward(q)
	e.ownerOK(cockpitapi.RoomOwnerDismiss, ownerReq{Room: room, Seq: f})
	if e.askTo(room, q) != "closed" {
		t.Fatal("dismissing the forward left the ask open")
	}
}

// TestEveryReadOfTheLeadCarriesItsOpenAsks: oldest first, at most 20, each with the
// first 200 bytes cut on a rune boundary, in every read (a peek too) while they are
// open; none for another seat, and none once they are answered.
func TestEveryReadOfTheLeadCarriesItsOpenAsks(t *testing.T) {
	e := newEnv(t)
	lead, m := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead, m)
	long := "@owner " + strings.Repeat("é", 150) // 7 + 300 bytes: the cut falls inside a rune
	var seqs []int
	for i := 0; i < 21; i++ {
		e.readAs(m, room)
		text := "@owner question " + strconv.Itoa(i)
		if i == 0 {
			text = long
		}
		seqs = append(seqs, e.postOK(m, room, text).Seq)
	}
	check := func(r cockpitapi.ReadRoomResponse, what string) {
		t.Helper()
		if len(r.Asks) != 20 {
			t.Fatalf("%s: %d asks, want 20", what, len(r.Asks))
		}
		first := r.Asks[0]
		if first.ID != int64(seqs[0]) || first.Seq != seqs[0] || first.Author != m || first.At == "" ||
			first.Text != clip(long, 200) || len(first.Text) > 200 || !utf8.ValidString(first.Text) {
			t.Fatalf("%s: first ask %+v", what, first)
		}
		if r.Asks[19].Seq != seqs[19] {
			t.Fatalf("%s: not the oldest 20: last is #%d", what, r.Asks[19].Seq)
		}
	}
	check(e.readAs(lead, room), "the lead's read")
	check(e.readAs(lead, room), "a read with nothing unread")
	w := e.post(e.tokA, cockpitapi.RouteRoomsRead, cockpitapi.ReadRoomRequest{RoomTarget: target(room, lead), Headers: true})
	check(decode[cockpitapi.ReadRoomResponse](t, w), "a peek")
	if r := e.readAs(m, room); r.Asks != nil {
		t.Fatalf("another seat's read carries asks: %+v", r.Asks)
	}
	e.postOK(lead, room, "@"+m+" answered all")
	if r := e.readAs(lead, room); r.Asks != nil {
		t.Fatalf("answered asks are still listed: %+v", r.Asks)
	}
}

// TestAListOfManyRequests: the request list binds one variable per request it
// reads invites for, so a list longer than SQLite's limit of bound variables
// still answers.
func TestAListOfManyRequests(t *testing.T) {
	e := newEnv(t)
	s := e.seat(cockpitapi.WakeKindPoll)
	e.sql(`WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM c WHERE i < 40000)
		INSERT INTO rooms_requests (n, handle, kind, name, purpose, members, status, created_at)
		SELECT i, ?, 'join', '', '', '', 'denied', '2026-12-14T00:00:00Z' FROM c`, s)
	w := e.get(e.creds.read, cockpitapi.RouteRoomsRequests+"?status=all")
	mustStatus(t, w, http.StatusOK)
	if n := len(decode[cockpitapi.RoomRequestListResponse](t, w).Requests); n != 40000 {
		t.Fatalf("%d requests listed", n)
	}
}
