package rooms

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// The routing of asks in a room with a lead (contract 1.7, rules A to E).

// askOf posts an ask of the seat and returns its seq.
func (e *env) askOf(seat, room, text string) int {
	e.t.Helper()
	e.readAs(seat, room)
	return e.postOK(seat, room, text).Seq
}

// askPrompts are the seqs of the room's ask prompts (what waits on the owner).
func (e *env) askPrompts(room string) []int {
	e.t.Helper()
	var out []int
	for _, p := range e.detail(room).Prompts {
		if p.Kind == cockpitapi.PromptAsk {
			out = append(out, p.Seq)
		}
	}
	return out
}

func (e *env) forwardOK(lead, room, text string, seq int) int {
	e.t.Helper()
	e.readAs(lead, room)
	w := e.postFwd(lead, room, text, seq)
	mustStatus(e.t, w, http.StatusOK)
	return decode[cockpitapi.PostRoomResponse](e.t, w).Seq
}

// TestWhereAnAskGoesWhenPosted (rule B): to the lead when it can be given a turn,
// else at once to the owner, and with no budget block against the lead.
func TestWhereAnAskGoesWhenPosted(t *testing.T) {
	ago := func(e *env, d time.Duration) string { return stamp(e.clock.Now().Add(-d)) }
	for _, c := range []struct {
		name   string
		setup  func(e *env, lead, m, room string)
		toLead bool
	}{
		{"the lead can answer", func(*env, string, string, string) {}, true},
		{"the lead is muted", func(e *env, lead, _, room string) {
			e.ownerOK(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: lead, On: flag(true)})
		}, false},
		{"the lead has no session", func(e *env, lead, _, _ string) {
			e.sql(`UPDATE rooms_seats SET session_id = '' WHERE handle = ?`, lead)
		}, false},
		{"the lead is silent", func(e *env, lead, _, _ string) {
			e.sql(`UPDATE rooms_seats SET last_seen = ? WHERE handle = ?`, ago(e, 25*time.Hour), lead)
		}, false},
		{"the lead is unreachable", func(e *env, lead, _, room string) {
			e.say(room, "@"+lead+" look")
			e.readAs(lead, room)                      // its turn runs
			e.clock.Advance(turnExpiry + time.Minute) // and fails by the time limit
		}, false},
		{"the room is paused", func(e *env, _, _, room string) {
			e.ownerOK(cockpitapi.RoomOwnerPause, ownerReq{Room: room, On: flag(true)})
		}, false},
		{"the budget is spent", func(e *env, _, _, room string) {
			e.sql(`UPDATE rooms_rooms SET turns_used = turn_budget WHERE id = ?`, room)
		}, false},
		{"the budget is spent but the lead has a turn queued", func(e *env, lead, _, room string) {
			e.say(room, "@"+lead+" when you can")
			e.sql(`UPDATE rooms_rooms SET turns_used = turn_budget WHERE id = ?`, room)
		}, true},
		{"the asker's turn is the owner's", func(e *env, _, m, room string) {
			e.say(room, "@"+m+" please look")
		}, false},
		{"the lead's turn was queued within 20 minutes", func(e *env, lead, _, room string) {
			e.say(room, "@"+lead+" when you can")
			e.clock.Advance(turnExpiry - time.Minute)
		}, true},
		{"the lead's turn was queued more than 20 minutes ago", func(e *env, lead, _, room string) {
			e.say(room, "@"+lead+" when you can")
			e.clock.Advance(turnExpiry + time.Minute)
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			lead, m := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
			room := e.led(lead, m)
			c.setup(e, lead, m, room)
			q := e.askOf(m, room, "@owner may I go on?")
			want := ""
			if c.toLead {
				want = lead
			}
			if got := e.askTo(room, q); got != want {
				t.Fatalf("the ask went to %q, want %q", got, want)
			}
			if got := slices.Contains(e.askPrompts(room), q); got == c.toLead {
				t.Fatalf("the ask is a prompt of the owner: %v", got)
			}
			if n := e.count(`SELECT COUNT(*) FROM rooms_rooms WHERE id = ? AND budget_blocked_seat = ?`, room, lead); n != 0 {
				t.Fatal("an ask sent past the lead left a budget block against it")
			}
		})
	}
}

// TestAnAskToTheLeadGoesToTheOwner (rules A and B): once no turn runs in the
// room and none was queued there within 20 minutes, and when the lead is muted or stops being the lead for
// any reason; then it is one prompt of the owner and stays the owner's.
func TestAnAskToTheLeadGoesToTheOwner(t *testing.T) {
	for _, c := range []struct {
		name  string
		event func(e *env, lead, other, room string)
	}{
		{"the lead passes", func(e *env, lead, _, room string) {
			e.readAs(lead, room)
			mustStatus(e.t, e.post(e.tokA, cockpitapi.RouteRoomsPass, target(room, lead)), http.StatusOK)
		}},
		{"the lead posts without answering", func(e *env, lead, _, room string) {
			e.readAs(lead, room)
			e.postOK(lead, room, "thinking about it")
		}},
		{"the lead is muted", func(e *env, lead, _, room string) {
			e.ownerOK(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: lead, On: flag(true)})
		}},
		{"the owner makes another seat the lead", func(e *env, _, other, room string) {
			e.ownerOK(cockpitapi.RoomOwnerSetLead, ownerReq{Room: room, Seat: other})
		}},
		{"the owner clears the lead", func(e *env, _, _, room string) {
			e.ownerOK(cockpitapi.RoomOwnerSetLead, ownerReq{Room: room})
		}},
		{"the lead is removed", func(e *env, lead, _, room string) {
			e.ownerOK(cockpitapi.RoomOwnerRemoveMember, ownerReq{Room: room, Seat: lead})
		}},
		{"the lead leaves", func(e *env, lead, _, room string) {
			mustStatus(e.t, e.act(cockpitapi.RouteRoomsLeave, target(room, lead)), http.StatusOK)
		}},
		{"the lead is deleted", func(e *env, lead, _, _ string) {
			e.ownerOK(cockpitapi.RoomOwnerDeleteSeat, ownerReq{Seat: lead})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			lead, m, other := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
			room := e.led(lead, m, other)
			q := e.askOf(m, room, "@owner may I go on?")
			if e.askTo(room, q) != lead || len(e.askPrompts(room)) != 0 {
				t.Fatalf("before: the ask goes to %q, prompts %v", e.askTo(room, q), e.askPrompts(room))
			}
			c.event(e, lead, other, room)
			if got := e.askTo(room, q); got != "" {
				t.Fatalf("the ask goes to %q", got)
			}
			if got := e.askPrompts(room); !slices.Equal(got, []int{q}) {
				t.Fatalf("prompts %v, want [%d]", got, q)
			}
		})
	}
}

// TestAnAskWaitsWhileATurnIsLive (rule A): the lead answers one of two asks and
// so starts a turn of that asker; the other ask waits on the lead until that
// turn ends, then it is the owner's and stays the owner's: the lead's post no
// longer answers it, the owner's does.
func TestAnAskWaitsWhileATurnIsLive(t *testing.T) {
	e := newEnv(t)
	lead, m1, m2 := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead, m1, m2)
	q1 := e.askOf(m1, room, "@owner first?")
	q2 := e.askOf(m2, room, "@owner second?")
	e.readAs(lead, room)
	e.postOK(lead, room, "@"+m1+" yes, go on")
	if e.askTo(room, q1) != "closed" || e.askTo(room, q2) != lead {
		t.Fatalf("after the answer: #%d %q, #%d %q", q1, e.askTo(room, q1), q2, e.askTo(room, q2))
	}
	e.readAs(m1, room)
	e.postOK(m1, room, "done")
	if got := e.askTo(room, q2); got != "" {
		t.Fatalf("with no turn left the ask goes to %q", got)
	}
	e.say(room, "@"+lead+" over to you") // the lead has a turn again: the ask stays the owner's
	if got := e.askTo(room, q2); got != "" {
		t.Fatalf("the ask went back to %q", got)
	}
	e.readAs(lead, room)
	e.postOK(lead, room, "@"+m2+" yes to that too")
	if got := e.askTo(room, q2); got != "" {
		t.Fatalf("the lead's post ended the owner's ask: %q", got)
	}
	e.say(room, "@"+m2+" yes")
	if got := e.askTo(room, q2); got != "closed" {
		t.Fatalf("the owner's answer left the ask %q", got)
	}
}

// TestALapsedLeadTurnShowsTheAskToTheOwner (rule A, as a read sees it): the
// lead's queued turn passes its time limit; before any write, the room's
// prompts and transcript already show the ask as the owner's; the next write in
// the room stores it, and the lead's read carries it no more.
func TestALapsedLeadTurnShowsTheAskToTheOwner(t *testing.T) {
	e := newEnv(t)
	lead, m := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead, m)
	q := e.askOf(m, room, "@owner may I?")
	e.clock.Advance(idleLimit + time.Hour)
	before := e.dump()
	if got := e.askPrompts(room); !slices.Equal(got, []int{q}) {
		t.Fatalf("prompts %v, want [%d]", got, q)
	}
	for _, r := range e.transcript(room, "").Messages {
		if r.Seq == q && r.AskTo != "" {
			t.Fatalf("the transcript shows the ask to %q", r.AskTo)
		}
	}
	if e.dump() != before {
		t.Fatal("a read wrote")
	}
	if got := e.askTo(room, q); got != lead {
		t.Fatalf("stored before a write: %q", got)
	}
	e.readAs(m, room) // a write in the room stores the lapse
	if got := e.askTo(room, q); got != "" {
		t.Fatalf("stored after a write: %q", got)
	}
	if r := e.readAs(lead, room); len(r.Asks) != 0 {
		t.Fatalf("the lead's read carries %+v", r.Asks)
	}
}

// TestOneQuestionIsOnePrompt (rule C): an ask with an open forward is never a
// prompt itself, whatever happens to the lead; a second forward is 409 naming
// the first; a dismiss of either ends both.
func TestOneQuestionIsOnePrompt(t *testing.T) {
	e := newEnv(t)
	lead, m := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead, m)
	q := e.askOf(m, room, "@owner may I merge?")
	f := e.forwardOK(lead, room, "@owner passing on what @"+m+" asks", q) // m's turn keeps the room busy
	if b := refused(t, e.postFwd(lead, room, "@owner again", q), http.StatusConflict); !strings.Contains(b.Error, "#"+strconv.Itoa(f)) {
		t.Fatalf("the 409 does not name #%d: %+v", f, b)
	}
	if got := e.askPrompts(room); !slices.Equal(got, []int{f}) {
		t.Fatalf("prompts %v, want [%d]", got, f)
	}
	if r := e.readAs(lead, room); len(r.Asks) != 0 {
		t.Fatalf("the lead still carries the forwarded ask: %+v", r.Asks)
	}
	e.ownerOK(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: lead, On: flag(true)})
	e.ownerOK(cockpitapi.RoomOwnerSetLead, ownerReq{Room: room})
	if got := e.askPrompts(room); !slices.Equal(got, []int{f}) {
		t.Fatalf("after a mute and a cleared lead: prompts %v, want [%d]", got, f)
	}
	e.ownerOK(cockpitapi.RoomOwnerDismiss, ownerReq{Room: room, Seq: q})
	if e.askTo(room, f) != "closed" || len(e.askPrompts(room)) != 0 {
		t.Fatal("dismissing the ask left its forward open")
	}
}

// TestDeletingALeadThatForwardedGivesTheAskToTheOwner (rule C): the forward ends
// without an answer; the ask it passed on becomes the owner's, not dismissed.
func TestDeletingALeadThatForwardedGivesTheAskToTheOwner(t *testing.T) {
	e := newEnv(t)
	lead, m := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead, m)
	q := e.askOf(m, room, "@owner may I merge?")
	f := e.forwardOK(lead, room, "@owner passing this on", q)
	e.ownerOK(cockpitapi.RoomOwnerDeleteSeat, ownerReq{Seat: lead})
	if e.askTo(room, f) != "closed" || e.askTo(room, q) != "" {
		t.Fatalf("forward %q, ask %q", e.askTo(room, f), e.askTo(room, q))
	}
	if got := e.askPrompts(room); !slices.Equal(got, []int{q}) {
		t.Fatalf("prompts %v, want [%d]", got, q)
	}
}

// TestAForwardAnswersNothing (rules D and E): a forward that mentions the asker
// and another asking seat ends no ask; the owner's answer to the forward, by
// the lead or by the asker, ends both and gives the asker a turn.
func TestAForwardAnswersNothing(t *testing.T) {
	e := newEnv(t)
	lead, m1, m2 := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead, m1, m2)
	q1 := e.askOf(m1, room, "@owner first?")
	q2 := e.askOf(m2, room, "@owner second?")
	e.forwardOK(lead, room, "@owner passing on what @"+m1+" and @"+m2+" ask", q1)
	if e.askTo(room, q1) != lead || e.askTo(room, q2) != lead {
		t.Fatalf("a forward answered: #%d %q, #%d %q", q1, e.askTo(room, q1), q2, e.askTo(room, q2))
	}

	for name, answer := range map[string]func(e *env, lead, asker, room string){
		"the owner answers the lead":  func(e *env, lead, _, room string) { e.say(room, "@"+lead+" yes") },
		"the owner answers the asker": func(e *env, _, asker, room string) { e.say(room, "@"+asker+" yes") },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			lead, m := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
			room := e.led(lead, m)
			q := e.askOf(m, room, "@owner may I?")
			f := e.forwardOK(lead, room, "@owner passing this on", q)
			answer(e, lead, m, room)
			if e.askTo(room, q) != "closed" || e.askTo(room, f) != "closed" {
				t.Fatalf("ask %q, forward %q", e.askTo(room, q), e.askTo(room, f))
			}
			if ts := turnsOf(e.detail(room), m); len(ts) == 0 || ts[len(ts)-1].Status != cockpitapi.TurnQueued {
				t.Fatalf("the asker has no turn for the answer: %+v", ts)
			}
		})
	}
}

// TestARepeatedAcceptNeedsTheSeatItGot (rule G): after the seat is deleted and
// another session takes its handle, the first session's repeat is 404.
func TestARepeatedAcceptNeedsTheSeatItGot(t *testing.T) {
	e := newEnv(t)
	iv := e.inviteOK(e.room(), cockpitapi.InviteSpec{Seat: "zed", MachineID: "machine-a"})
	mustStatus(t, e.acceptAs(e.tokA, "machine-a", iv.Code, "s-first"), http.StatusOK)
	e.ownerOK(cockpitapi.RoomOwnerDeleteSeat, ownerReq{Seat: "zed"})
	req := e.takeReq(cockpitapi.WakeKindPoll)
	req.Handle = "zed"
	mustStatus(t, e.take(e.tokA, req), http.StatusOK)
	w := e.acceptAs(e.tokA, "machine-a", iv.Code, "s-first")
	refused(t, w, http.StatusNotFound)
	if strings.Contains(w.Body.String(), req.SessionID) {
		t.Fatal("the 404 names the other session")
	}
}

// TestALateStartResultIsRecorded (rule F): after the server read the start as
// failed and the started session accepted, the daemon's result is still
// recorded; a failure the daemon reported is final, whatever its text.
func TestALateStartResultIsRecorded(t *testing.T) {
	e := newEnv(t)
	room := e.room()
	e.claimStarts("ep", true, "repo-w")
	spec := cockpitapi.InviteSpec{Seat: "late", MachineID: "machine-a", Repo: "repo-w", AutoStart: true}
	iv := e.inviteOKAsPerson(room, spec)
	if got := e.claimStarts("ep", true, "repo-w").Starts; len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	e.clock.Advance(startTimeout + time.Minute)
	if x := e.showInvite(iv.ID); x.Start != cockpitapi.StartFailed {
		t.Fatalf("%+v", x)
	}
	mustStatus(t, e.acceptAs(e.tokA, "machine-a", e.showInvite(iv.ID).Code, "s-late"), http.StatusOK)
	w := e.post(e.tokA, cockpitapi.RouteRoomsRelayStarted, cockpitapi.RelayStartResult{Invite: iv.ID, MachineID: "machine-a", OK: true, ThreadID: "thread-late"})
	mustStatus(t, w, http.StatusOK)
	if x := e.showInvite(iv.ID); x.Status != cockpitapi.InviteAccepted || x.Start != cockpitapi.StartStarted || x.ThreadID != "thread-late" {
		t.Fatalf("the late result after the accept was not recorded: %+v", x)
	}

	spec.Seat = "twice"
	two := e.inviteOKAsPerson(room, spec)
	if got := e.claimStarts("ep", true, "repo-w").Starts; len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	mustStatus(t, e.started(two.ID, false, reasonRestarted), http.StatusOK) // the daemon's own failure, in the server's words
	mustStatus(t, e.started(two.ID, true, ""), http.StatusOK)
	if x := e.showInvite(two.ID); x.Start != cockpitapi.StartFailed {
		t.Fatalf("a second result overwrote the daemon's first: %+v", x)
	}
}

// TestAnExpiredInviteFreesItsHandleWithoutAWrite: a take reads whether the
// invite is live; no write needs to have stored its expiry.
func TestAnExpiredInviteFreesItsHandleWithoutAWrite(t *testing.T) {
	e := newEnv(t)
	e.inviteOK(e.room(), cockpitapi.InviteSpec{Seat: "gone", MachineID: "machine-a"})
	e.clock.Advance(inviteLifetime + time.Minute)
	req := e.takeReq(cockpitapi.WakeKindPoll)
	req.Handle = "gone"
	mustStatus(t, e.take(e.tokA, req), http.StatusOK)
	if n := e.count(`SELECT COUNT(*) FROM rooms_invites WHERE status = 'open'`); n != 1 {
		t.Fatalf("the take settled invites: %d open", n)
	}
}

// TestForwardingAnAskOfTheOwnerSaysItNeedsNothing: an ask that is the owner's is
// refused with a text that says so; anything else that is no open ask to the lead
// keeps the plain text.
func TestForwardingAnAskOfTheOwnerSaysItNeedsNothing(t *testing.T) {
	e := newEnv(t)
	lead, m := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead, m)
	said := e.say(room, "@"+m+" please look")
	e.readAs(m, room)
	q := e.postOK(m, room, "@owner which one?").Seq // in a turn the owner caused: straight to the owner
	e.readAs(lead, room)
	for _, c := range []struct {
		seq       int
		error     string
		hintsNone bool
	}{
		{q, "#" + strconv.Itoa(q) + " went to the owner, not to you", true},
		{said, "#" + strconv.Itoa(said) + " is not an open ask to you", false},
		{q + 50, "#" + strconv.Itoa(q+50) + " is not an open ask to you", false},
	} {
		b := refused(t, e.postFwd(lead, room, "@owner passing this on", c.seq), http.StatusConflict)
		if b.Error != c.error || strings.Contains(b.Hint, "needs nothing") != c.hintsNone {
			t.Fatalf("forwarding #%d: %+v, want %q", c.seq, b, c.error)
		}
	}
}

// TestALapsedTurnStaysLapsedAfterACheckIn (rule A): once a read shows the lead's
// queued turn as lapsed and the ask as the owner's, a later check-in of the lead
// (a read in that room or in another) stores the lapse first; it does not bring
// the turn back, and the ask stays the owner's.
func TestALapsedTurnStaysLapsedAfterACheckIn(t *testing.T) {
	for _, where := range []string{"in the room", "in another room"} {
		t.Run(where, func(t *testing.T) {
			e := newEnv(t)
			lead, m := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
			room, other := e.led(lead, m), e.room(lead)
			q := e.askOf(m, room, "@owner may I?") // queues the lead's turn
			e.clock.Advance(idleLimit + time.Hour)
			if got := e.askPrompts(room); !slices.Equal(got, []int{q}) {
				t.Fatalf("before the check-in: prompts %v, want [%d]", got, q)
			}
			if where == "in the room" {
				e.readAs(lead, room)
			} else {
				e.readAs(lead, other)
			}
			if got := e.askPrompts(room); !slices.Equal(got, []int{q}) || e.askTo(room, q) != "" {
				t.Fatalf("after the check-in: prompts %v, ask to %q", got, e.askTo(room, q))
			}
			if got := e.turnStatus(room, lead); !slices.Equal(got, []string{cockpitapi.TurnCancelled}) {
				t.Fatalf("the lead's turn: %v", got)
			}
		})
	}
}

// TestALeadAnswersOnlyTheAsksWithIt: a post of the lead mentioning a seat answers
// that seat's open asks that are with this lead now, and nothing else: not an ask
// that became the owner's, not one that went to the owner directly, not one that
// went to an earlier lead, not one with an open forward, and never a forward.
func TestALeadAnswersOnlyTheAsksWithIt(t *testing.T) {
	for _, c := range []struct {
		name    string
		story   func(e *env, lead, m, room string) (poster string, open []int)
		answers bool
	}{
		{"an ask to the lead", func(e *env, lead, m, room string) (string, []int) {
			q := e.askOf(m, room, "@owner may I?")
			if to := e.askTo(room, q); to != lead {
				e.t.Fatalf("setup: #%d is with %q, not the lead", q, to)
			}
			return lead, []int{q}
		}, true},
		{"an ask to the lead that became the owner's", func(e *env, lead, m, room string) (string, []int) {
			q := e.askOf(m, room, "@owner may I?")
			e.ownerOK(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: lead, On: flag(true)})
			e.ownerOK(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: lead, On: flag(false)})
			if to := e.askTo(room, q); to != "" {
				e.t.Fatalf("setup: #%d is with %q, not the owner's", q, to)
			}
			return lead, []int{q}
		}, false},
		{"an ask that went to the owner directly", func(e *env, lead, m, room string) (string, []int) {
			e.say(room, "@"+m+" please deploy")
			return lead, []int{e.askOf(m, room, "@owner deployed; may I also drop the old table?")}
		}, false},
		{"an ask with an open forward", func(e *env, lead, m, room string) (string, []int) {
			q := e.askOf(m, room, "@owner may I?")
			return lead, []int{q, e.forwardOK(lead, room, "@owner passing this on", q)}
		}, false},
		{"an ask to an earlier lead", func(e *env, lead, m, room string) (string, []int) {
			q := e.askOf(m, room, "@owner may I?")
			next := e.seat(cockpitapi.WakeKindPoll)
			e.ownerOK(cockpitapi.RoomOwnerAddMember, ownerReq{Room: room, Seat: next})
			e.ownerOK(cockpitapi.RoomOwnerSetLead, ownerReq{Room: room, Seat: next})
			return next, []int{q}
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			lead, m := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
			room := e.led(lead, m)
			poster, seqs := c.story(e, lead, m, room)
			e.readAs(poster, room)
			e.postOK(poster, room, "@"+m+" go on")
			for _, q := range seqs {
				if closed := e.askTo(room, q) == "closed"; closed != c.answers {
					t.Fatalf("#%d closed %v after the post of @%s, want %v", q, closed, poster, c.answers)
				}
			}
		})
	}
	// A forward is never the lead's to answer: a new lead's post mentioning the old
	// one leaves its forward and the ask it passes on open.
	e := newEnv(t)
	lead, m, next := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead, m, next)
	q := e.askOf(m, room, "@owner may I?")
	f := e.forwardOK(lead, room, "@owner passing this on", q)
	e.ownerOK(cockpitapi.RoomOwnerSetLead, ownerReq{Room: room, Seat: next})
	e.readAs(next, room)
	e.postOK(next, room, "@"+lead+" please hand over")
	if e.askTo(room, q) == "closed" || e.askTo(room, f) == "closed" {
		t.Fatalf("the new lead's post closed the forward #%d (%q) or its ask #%d (%q)", f, e.askTo(room, f), q, e.askTo(room, q))
	}
}

// TestEveryReadNamesTheLead: every read of every member names the room's lead, a
// peek and a read with nothing new too; no lead, no field.
func TestEveryReadNamesTheLead(t *testing.T) {
	e := newEnv(t)
	lead, m := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(lead, m)
	reads := func(seat string) []cockpitapi.ReadRoomResponse {
		zero := 0
		var out []cockpitapi.ReadRoomResponse
		for _, in := range []cockpitapi.ReadRoomRequest{{}, {SinceSeq: &zero}, {Headers: true}} {
			in.RoomTarget = target(room, seat)
			w := e.post(e.tokA, cockpitapi.RouteRoomsRead, in)
			mustStatus(t, w, http.StatusOK)
			out = append(out, decode[cockpitapi.ReadRoomResponse](t, w))
		}
		return out
	}
	for _, want := range []string{"", lead, ""} {
		e.ownerOK(cockpitapi.RoomOwnerSetLead, ownerReq{Room: room, Seat: want})
		for _, seat := range []string{lead, m} {
			for i, r := range reads(seat) {
				if r.Lead != want {
					t.Fatalf("read %d of @%s names %q as lead, want %q", i, seat, r.Lead, want)
				}
			}
		}
	}
}

// TestAnAskLeavesALeadThatNeverReads (rule A): an ask waits with the lead while
// the lead's turn was queued less than 20 minutes (turnExpiry) ago; at 20
// minutes it is the owner's, as a read shows it before any write. The queued
// turn itself keeps its own life.
func TestAnAskLeavesALeadThatNeverReads(t *testing.T) {
	e := newEnv(t)
	lead, m := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead, m)
	q := e.askOf(m, room, "@owner may I?")
	e.clock.Advance(turnExpiry - time.Second)
	if got := e.askPrompts(room); len(got) != 0 {
		t.Fatalf("a second before 20 minutes: prompts %v, want none", got)
	}
	e.clock.Advance(time.Second)
	before := e.dump()
	if got := e.askPrompts(room); !slices.Equal(got, []int{q}) {
		t.Fatalf("at 20 minutes: prompts %v, want [%d]", got, q)
	}
	if e.dump() != before {
		t.Fatal("a read wrote")
	}
	if got := e.turnStatus(room, lead); !slices.Equal(got, []string{cockpitapi.TurnQueued}) {
		t.Fatalf("the lead's turn: %v, want it still queued", got)
	}
}

// TestALeadThatComesBackLateGetsItsTurnNotTheAsk (rule A): a lead whose queued
// turn starts more than 20 minutes after it was queued, by its read (poll) or by
// its machine's claim (t3), gets that turn; the ask stays the owner's, the lead's
// post does not end it, and the owner's answer does.
func TestALeadThatComesBackLateGetsItsTurnNotTheAsk(t *testing.T) {
	for _, wake := range []string{cockpitapi.WakeKindPoll, cockpitapi.WakeKindT3} {
		t.Run(wake, func(t *testing.T) {
			e := newEnv(t)
			lead, m := e.seat(wake), e.seat(cockpitapi.WakeKindPoll)
			room := e.led(lead, m)
			q := e.askOf(m, room, "@owner may I?")
			e.clock.Advance(turnExpiry + time.Minute)
			var asks []cockpitapi.RoomPinLine
			if wake == cockpitapi.WakeKindPoll {
				asks = e.readAs(lead, room).Asks
			} else {
				e.claim("ep")
			}
			if got := e.turnStatus(room, lead); !slices.Equal(got, []string{cockpitapi.TurnRunning}) {
				t.Fatalf("the lead's turn: %v, want it running", got)
			}
			if got := e.askPrompts(room); !slices.Equal(got, []int{q}) || e.askTo(room, q) != "" || len(asks) != 0 {
				t.Fatalf("the late start took the ask back: prompts %v, ask to %q, the lead's read carries %+v", got, e.askTo(room, q), asks)
			}
			e.postOK(lead, room, "@"+m+" yes, go on")
			if got := e.askTo(room, q); got != "" {
				t.Fatalf("the lead's post ended the owner's ask: %q", got)
			}
			e.say(room, "@"+m+" yes")
			if got := e.askTo(room, q); got != "closed" {
				t.Fatalf("the owner's answer left the ask %q", got)
			}
		})
	}
}

// TestALeadsRunningTurnAndItsAskEndTogether: the SQL rule A (withLead) and the
// lapse of a running turn (rules.go) use one limit, turnExpiry: at its last
// second the turn runs and the ask waits with the lead; a second later the turn
// reads failed and the ask the owner's.
func TestALeadsRunningTurnAndItsAskEndTogether(t *testing.T) {
	e := newEnv(t)
	lead, m := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.led(lead, m)
	q := e.askOf(m, room, "@owner may I?")
	e.readAs(lead, room) // starts the lead's turn now
	for _, c := range []struct {
		after  time.Duration
		status string
		toLead bool
	}{{turnExpiry, cockpitapi.TurnRunning, true}, {time.Second, cockpitapi.TurnFailed, false}} {
		e.clock.Advance(c.after)
		prompts := e.askPrompts(room)
		if got := e.turnStatus(room, lead); !slices.Equal(got, []string{c.status}) || c.toLead != (len(prompts) == 0) ||
			!c.toLead && !slices.Equal(prompts, []int{q}) {
			t.Fatalf("the turn reads %v (want %s), prompts %v (with the lead: %v)", got, c.status, prompts, c.toLead)
		}
	}
}
