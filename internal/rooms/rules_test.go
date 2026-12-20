package rooms

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

const (
	t3   = cockpitapi.WakeKindT3
	poll = cockpitapi.WakeKindPoll
)

// contractMoves is the contract's diagram of turn moves (cockpitapi RoomTurn):
// the only moves stepTurn may make from a status that is not queued-from-nothing.
var contractMoves = map[string][]string{
	cockpitapi.TurnQueued:  {cockpitapi.TurnReplied, cockpitapi.TurnSilent, cockpitapi.TurnSkipped, cockpitapi.TurnCancelled},
	cockpitapi.TurnRunning: {cockpitapi.TurnReplied, cockpitapi.TurnSilent, cockpitapi.TurnFailed},
}

// TestTurnStateMachine states every row of stepTurn (the table in its comment),
// then checks over every combination that nothing else moves and that the moves
// obey the contract's diagram.
func TestTurnStateMachine(t *testing.T) {
	q, run := cockpitapi.TurnQueued, cockpitapi.TurnRunning
	rows := []struct {
		name  string
		from  string
		ev    turnEvent
		f     turnFacts
		to    string
		moves bool
	}{
		{"queue from none", noTurn, evQueue, turnFacts{}, q, true},
		{"fold keeps the queued turn", q, evFold, turnFacts{}, q, false},
		{"poll read with something unread starts the turn", q, evSeatRead, turnFacts{Wake: poll, Unread: true}, run, true},
		{"poll read with nothing unread skips it", q, evSeatRead, turnFacts{Wake: poll}, cockpitapi.TurnSkipped, true},
		{"t3 read does not start a relay turn", q, evSeatRead, turnFacts{Wake: t3, Unread: true}, q, false},
		{"t3 claim with something unread starts the turn", q, evClaim, turnFacts{Wake: t3, Unread: true}, run, true},
		{"t3 claim with nothing unread skips it", q, evClaim, turnFacts{Wake: t3}, cockpitapi.TurnSkipped, true},
		{"a relay never claims a poll turn", q, evClaim, turnFacts{Wake: poll, Unread: true}, q, false},
		{"own post answers a queued turn (t3)", q, evSeatPost, turnFacts{Wake: t3}, cockpitapi.TurnReplied, true},
		{"own post answers a queued turn (poll)", q, evSeatPost, turnFacts{Wake: poll}, cockpitapi.TurnReplied, true},
		{"own pass closes a queued turn silently", q, evSeatPass, turnFacts{Wake: poll}, cockpitapi.TurnSilent, true},
		{"cancel", q, evCancel, turnFacts{}, cockpitapi.TurnCancelled, true},
		{"poll post ends the running turn as replied", run, evSeatPost, turnFacts{Wake: poll}, cockpitapi.TurnReplied, true},
		{"t3 post leaves the running turn to the relay", run, evSeatPost, turnFacts{Wake: t3}, run, false},
		{"pass ends a running turn silent (t3)", run, evSeatPass, turnFacts{Wake: t3}, cockpitapi.TurnSilent, true},
		{"pass ends a running turn silent (poll)", run, evSeatPass, turnFacts{Wake: poll}, cockpitapi.TurnSilent, true},
		{"done ok after a post is replied", run, evDoneOK, turnFacts{Wake: t3, Posted: true}, cockpitapi.TurnReplied, true},
		{"done ok with no post is silent", run, evDoneOK, turnFacts{Wake: t3}, cockpitapi.TurnSilent, true},
		{"done not ok fails", run, evDoneFailed, turnFacts{Wake: t3}, cockpitapi.TurnFailed, true},
		{"a new epoch fails it", run, evEpochChanged, turnFacts{Wake: t3}, cockpitapi.TurnFailed, true},
		{"expiry fails it", run, evExpire, turnFacts{Wake: poll}, cockpitapi.TurnFailed, true},
		{"cancel does not stop a running turn", run, evCancel, turnFacts{}, run, false},
		{"a queued turn cannot be done", q, evDoneOK, turnFacts{}, q, false},
		{"a queued turn does not expire", q, evExpire, turnFacts{}, q, false},
	}
	for _, r := range rows {
		to, moved := stepTurn(r.from, r.ev, r.f)
		if to != r.to || moved != r.moves {
			t.Errorf("%s: stepTurn(%q, %v, %+v) = %q, %v; want %q, %v", r.name, r.from, r.ev, r.f, to, moved, r.to, r.moves)
		}
	}

	statuses := []string{noTurn, cockpitapi.TurnQueued, cockpitapi.TurnRunning, cockpitapi.TurnReplied, cockpitapi.TurnSilent,
		cockpitapi.TurnFailed, cockpitapi.TurnSkipped, cockpitapi.TurnCancelled}
	for _, from := range statuses {
		for ev := evQueue; ev <= evExpire; ev++ {
			for _, wake := range []string{t3, poll} {
				for _, unread := range []bool{false, true} {
					for _, posted := range []bool{false, true} {
						f := turnFacts{Wake: wake, Unread: unread, Posted: posted}
						to, moved := stepTurn(from, ev, f)
						if !moved {
							if to != from {
								t.Errorf("stepTurn(%q, %v, %+v) does not move but answers %q", from, ev, f, to)
							}
							continue
						}
						if isEnded(from) {
							t.Errorf("an ended turn (%q) moved to %q on %v", from, to, ev)
						}
						switch {
						case from == noTurn:
							if to != cockpitapi.TurnQueued {
								t.Errorf("a turn started as %q", to)
							}
						case to == cockpitapi.TurnRunning:
							if from != cockpitapi.TurnQueued {
								t.Errorf("%q moved to running", from)
							}
						case !slices.Contains(contractMoves[from], to):
							t.Errorf("stepTurn(%q, %v, %+v) = %q, which the contract's diagram does not have", from, ev, f, to)
						}
					}
				}
			}
		}
	}
}

func TestDecideMention(t *testing.T) {
	open := mentionFacts{RoomStatus: cockpitapi.RoomStatusOpen, Active: true, HasSession: true, TurnBudget: 2}
	with := func(f func(*mentionFacts)) mentionFacts { x := open; f(&x); return x }
	for _, c := range []struct {
		name string
		f    mentionFacts
		want mentionOutcome
		why  string
	}{
		{"an eligible seat gets a turn", open, mentionQueue, ""},
		{"a paused room records only", with(func(f *mentionFacts) { f.RoomStatus = cockpitapi.RoomStatusPaused }), mentionPaused, ""},
		{"a closed room refuses", with(func(f *mentionFacts) { f.RoomStatus = cockpitapi.RoomStatusClosed }), mentionIneligible, "the room is closed"},
		{"a seat that left", with(func(f *mentionFacts) { f.Active = false }), mentionIneligible, "is not in the room"},
		{"a muted seat", with(func(f *mentionFacts) { f.Muted = true }), mentionIneligible, "is muted"},
		{"a seat with no session", with(func(f *mentionFacts) { f.HasSession = false }), mentionIneligible, "has no session to wake"},
		{"a queued turn folds", with(func(f *mentionFacts) { f.Queued = true }), mentionFold, ""},
		{"a fold costs no budget even when it is spent", with(func(f *mentionFacts) { f.Queued, f.TurnsUsed = true, 2 }), mentionFold, ""},
		{"a seat's mention with budget left", with(func(f *mentionFacts) { f.TurnsUsed = 1 }), mentionQueue, ""},
		{"a seat's mention with the budget spent", with(func(f *mentionFacts) { f.TurnsUsed = 2 }), mentionBudget, "the turn budget is spent"},
		{"a budget of zero starts no seat turn", with(func(f *mentionFacts) { f.TurnBudget = 0 }), mentionBudget, "the turn budget is spent"},
		{"the owner's mention spends no budget", with(func(f *mentionFacts) { f.ByOwner, f.TurnsUsed = true, 99 }), mentionQueue, ""},
		{"ineligible beats a fold", with(func(f *mentionFacts) { f.Queued, f.Muted = true, true }), mentionIneligible, "is muted"},
	} {
		got, why := decideMention(c.f)
		if got != c.want || why != c.why {
			t.Errorf("%s: decideMention = %v %q; want %v %q", c.name, got, why, c.want, c.why)
		}
	}
}

// TestParseMentions runs the cases in testdata/mentions.json, the same file the screen's own port of this rule
// (web/src/rooms/mentions.test.ts) runs, so the two cannot drift. Add a case there, not here.
func TestParseMentions(t *testing.T) {
	raw, err := os.ReadFile("testdata/mentions.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Text string   `json:"text"`
		Want []string `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 20 {
		t.Fatalf("only %d cases", len(cases))
	}
	for _, c := range cases {
		if got := parseMentions(c.Text); !slices.Equal(got, c.Want) && !(len(got) == 0 && len(c.Want) == 0) {
			t.Errorf("parseMentions(%q) = %v, want %v", c.Text, got, c.Want)
		}
	}
}

func TestExpiryIsMoreThanTwentyMinutes(t *testing.T) {
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	expired := func(started, now time.Time) bool {
		t := turnRow{Status: cockpitapi.TurnRunning}
		if !started.IsZero() {
			t.Started = stamp(started)
		}
		_, _, _, ok := lapse(t, now)
		return ok
	}
	for _, c := range []struct {
		after time.Duration
		want  bool
	}{{0, false}, {20 * time.Minute, false}, {20*time.Minute + time.Second, true}, {time.Hour, true}} {
		if got := expired(start, start.Add(c.after)); got != c.want {
			t.Errorf("expired after %v = %v", c.after, got)
		}
	}
	if expired(time.Time{}, start) {
		t.Error("a turn with no start time expired")
	}
	run := turnRow{Status: cockpitapi.TurnRunning, Started: stamp(start)}
	if got := effective(run, start.Add(21*time.Minute)); got.Status != cockpitapi.TurnFailed || got.Reason != reasonExpired || got.Ended != stamp(start.Add(turnExpiry)) {
		t.Errorf("an expired running turn reads as %+v", got)
	}
	if got := effective(run, start.Add(time.Minute)); got != run {
		t.Errorf("a fresh running turn changed: %+v", got)
	}
	queued := turnRow{Status: cockpitapi.TurnQueued, Requested: stamp(start)}
	if got := effective(queued, start.Add(idleLimit)); got != queued {
		t.Errorf("a queued turn at the idle limit changed: %+v", got)
	}
}

// TestAQueuedTurnLapsesWhenItsSeatIsNotCheckingIn is the rule that a seat that has
// not checked in for 24 hours (a poll seat) or whose machine has not claimed for
// 24 hours (a t3 seat) does not keep a turn forever: the turn is cancelled, at the
// moment the 24 hours were over, counted from the later of the turn's request and
// the seat's last check-in.
func TestAQueuedTurnLapsesWhenItsSeatIsNotCheckingIn(t *testing.T) {
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	q := turnRow{Status: cockpitapi.TurnQueued, Requested: stamp(start)}
	got := effective(q, start.Add(idleLimit+time.Second))
	if got.Status != cockpitapi.TurnCancelled || got.Reason != reasonIdle || got.Ended != stamp(start.Add(idleLimit)) {
		t.Fatalf("an idle queued turn reads as %+v", got)
	}
	if ev, _, _, ok := lapse(q, start.Add(idleLimit)); ok {
		t.Errorf("a turn queued exactly 24h ago lapsed: %v", ev)
	}
	seen := q
	seen.Seen = stamp(start.Add(23 * time.Hour))
	if got := effective(seen, start.Add(40*time.Hour)); got.Status != cockpitapi.TurnQueued {
		t.Errorf("a seat that checked in 17h ago has a turn that lapsed: %+v", got)
	}
	if got := effective(seen, start.Add(47*time.Hour+time.Minute)); got.Status != cockpitapi.TurnCancelled {
		t.Errorf("24h after the last check-in the turn stayed: %+v", got)
	}
	run := turnRow{Status: cockpitapi.TurnRunning, Requested: stamp(start), Started: stamp(start.Add(23 * time.Hour))}
	if got := effective(run, start.Add(23*time.Hour+time.Minute)); got.Status != cockpitapi.TurnRunning {
		t.Errorf("the idle rule touched a running turn: %+v", got)
	}
}

func TestDeriveRoom(t *testing.T) {
	ask := cockpitapi.RoomPrompt{Kind: cockpitapi.PromptAsk, Seq: 3, Seat: "a"}
	failed := []turnRow{{ID: 9, Handle: "b", Status: cockpitapi.TurnFailed}}
	for _, c := range []struct {
		name  string
		f     roomFacts
		state string
		kinds []string
	}{
		{"quiet", roomFacts{Status: cockpitapi.RoomStatusOpen}, cockpitapi.RoomStateQuiet, nil},
		{"working", roomFacts{Status: cockpitapi.RoomStatusOpen, Active: true}, cockpitapi.RoomStateWorking, nil},
		{"an ask waits on the owner", roomFacts{Status: cockpitapi.RoomStatusOpen, Active: true, OpenAsks: []cockpitapi.RoomPrompt{ask}}, cockpitapi.RoomStateWaiting, []string{"ask"}},
		{"a failed turn waits", roomFacts{Status: cockpitapi.RoomStatusOpen, Failed: failed}, cockpitapi.RoomStateWaiting, []string{"failed"}},
		{"a spent budget waits", roomFacts{Status: cockpitapi.RoomStatusOpen, BudgetBlockedSeat: "c"}, cockpitapi.RoomStateWaiting, []string{"budget"}},
		{"all three, in order", roomFacts{Status: cockpitapi.RoomStatusOpen, OpenAsks: []cockpitapi.RoomPrompt{ask}, Failed: failed, BudgetBlockedSeat: "c"}, cockpitapi.RoomStateWaiting, []string{"ask", "failed", "budget"}},
		{"paused beats waiting", roomFacts{Status: cockpitapi.RoomStatusPaused, OpenAsks: []cockpitapi.RoomPrompt{ask}}, cockpitapi.RoomStatePaused, []string{"ask"}},
		{"closed beats everything", roomFacts{Status: cockpitapi.RoomStatusClosed, Active: true, OpenAsks: []cockpitapi.RoomPrompt{ask}}, cockpitapi.RoomStateClosed, []string{"ask"}},
	} {
		state, waiting, prompts := deriveRoom(c.f)
		var kinds []string
		for _, p := range prompts {
			kinds = append(kinds, p.Kind)
		}
		if state != c.state || !slices.Equal(kinds, c.kinds) {
			t.Errorf("%s: state %q prompts %v; want %q %v", c.name, state, kinds, c.state, c.kinds)
		}
		if (state == cockpitapi.RoomStateWaiting) != (waiting != "") {
			t.Errorf("%s: waiting reason %q for state %q", c.name, waiting, state)
		}
	}
}

// TestWaitingTextNamesWhatWaits: the words of waiting_reason in the list.
func TestWaitingTextNamesWhatWaits(t *testing.T) {
	ask := cockpitapi.RoomPrompt{Kind: cockpitapi.PromptAsk, Seq: 5, Seat: "beta"}
	failed := []turnRow{{ID: 9, Handle: "gamma", Status: cockpitapi.TurnFailed, Reason: "no result in time"}}
	open := cockpitapi.RoomStatusOpen
	for _, c := range []struct {
		name string
		f    roomFacts
		want string
	}{
		{"an ask", roomFacts{Status: open, OpenAsks: []cockpitapi.RoomPrompt{ask}}, "@beta asked you (#5)"},
		{"a failed turn", roomFacts{Status: open, Failed: failed}, "@gamma's turn failed: no result in time"},
		{"a failed turn with no reason", roomFacts{Status: open, Failed: []turnRow{{Handle: "gamma"}}}, "@gamma's turn failed"},
		{"a spent budget", roomFacts{Status: open, BudgetBlockedSeat: "delta"}, "the turn budget is spent for @delta"},
		{"several things", roomFacts{Status: open, OpenAsks: []cockpitapi.RoomPrompt{ask}, Failed: failed, BudgetBlockedSeat: "delta"}, "@beta asked you (#5) and 2 more"},
		{"a long reason is clipped", roomFacts{Status: open, Failed: []turnRow{{Handle: "g", Reason: strings.Repeat("x", 200)}}}, "@g's turn failed: " + strings.Repeat("x", 80)},
	} {
		if _, got, _ := deriveRoom(c.f); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDeriveSeat(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	fresh, stale := now.Add(-10*time.Second), now.Add(-46*time.Second)
	base := seatFacts{Wake: t3, HasSession: true, LastClaim: fresh}
	with := func(f func(*seatFacts)) seatFacts { x := base; f(&x); return x }
	for _, c := range []struct {
		name          string
		f             seatFacts
		state, detail string
	}{
		{"idle", base, cockpitapi.SeatStateIdle, ""},
		{"muted beats working", with(func(f *seatFacts) { f.Muted, f.Running = true, true }), cockpitapi.SeatStateMuted, ""},
		{"working beats waking", with(func(f *seatFacts) { f.Running, f.Queued = true, true }), cockpitapi.SeatStateWorking, ""},
		{"a queued turn is waking, not working", with(func(f *seatFacts) { f.Queued = true }), cockpitapi.SeatStateWaking, ""},
		{"a t3 turn whose daemon is silent", with(func(f *seatFacts) { f.Queued, f.LastClaim = true, now.Add(-60*time.Second) }), cockpitapi.SeatStateWaking, cockpitapi.SeatDetailDaemonSilent},
		{"a t3 turn whose machine never claimed", with(func(f *seatFacts) { f.Queued, f.LastClaim = true, time.Time{} }), cockpitapi.SeatStateWaking, cockpitapi.SeatDetailDaemonSilent},
		{"a poll seat that is checking", with(func(f *seatFacts) { f.Wake, f.Queued, f.LastChecked = poll, true, fresh }), cockpitapi.SeatStateWaking, ""},
		{"a poll seat that is not checking", with(func(f *seatFacts) { f.Wake, f.Queued, f.LastChecked = poll, true, stale }), cockpitapi.SeatStateWaking, cockpitapi.SeatDetailNotChecking},
		{"a poll seat's silent daemon does not matter", with(func(f *seatFacts) { f.Wake, f.Queued, f.LastChecked, f.LastClaim = poll, true, fresh, time.Time{} }), cockpitapi.SeatStateWaking, ""},
		{"a daemon claimed 45 s ago may be stored up to the heartbeat late: not yet silent", with(func(f *seatFacts) { f.Queued, f.LastClaim = true, now.Add(-daemonSilent-claimHeartbeat) }), cockpitapi.SeatStateWaking, ""},
		{"a daemon last stored past 45 s and the heartbeat is silent", with(func(f *seatFacts) { f.Queued, f.LastClaim = true, now.Add(-daemonSilent-claimHeartbeat-time.Second) }), cockpitapi.SeatStateWaking, cockpitapi.SeatDetailDaemonSilent},
		{"unreachable", with(func(f *seatFacts) { f.Failed = true }), cockpitapi.SeatStateUnreachable, ""},
		{"waking beats unreachable", with(func(f *seatFacts) { f.Failed, f.Queued = true, true }), cockpitapi.SeatStateWaking, ""},
		{"empty", with(func(f *seatFacts) { f.HasSession = false }), cockpitapi.SeatStateEmpty, ""},
		{"unreachable beats empty", with(func(f *seatFacts) { f.HasSession, f.Failed = false, true }), cockpitapi.SeatStateUnreachable, ""},
	} {
		state, detail := deriveSeat(c.f, now)
		if state != c.state || detail != c.detail {
			t.Errorf("%s: %q %q; want %q %q", c.name, state, detail, c.state, c.detail)
		}
	}
}

func TestDefaultHandle(t *testing.T) {
	for _, c := range []struct{ repo, lane, want string }{
		{"ops-kit", "", "ops-kit"},
		{"Ops Kit", "", "ops-kit"},
		{"org/ops-kit", "", "ops-kit"},
		{`work\My_Repo`, "", "my-repo"},
		{"ops-kit", "Review", "ops-kit-review"},
		{"x", "", "seatx"},
		{"", "", "seat"},
		{"owner", "", "seatowner"},
		{"é", "", "seat"},
		{"a-very-long-repository-name-that-goes-past-the-limit-of-handles", "", "a-very-long-repository-name-that-goe"},
	} {
		got := defaultHandle(c.repo, c.lane)
		if got != c.want || !validHandle(got) || cockpitapi.ReservedHandle(got) {
			t.Errorf("defaultHandle(%q, %q) = %q, want %q (and a valid handle)", c.repo, c.lane, got, c.want)
		}
	}
}

func TestSessionKeysDoNotCollideAcrossKinds(t *testing.T) {
	if sessionKey(t3, "x", "") == sessionKey(poll, "", "x") {
		t.Fatal("a thread id and a session id with the same text share a key")
	}
}

// isEnded reports whether a turn status is one a turn never leaves.
func isEnded(status string) bool {
	switch status {
	case cockpitapi.TurnReplied, cockpitapi.TurnSilent, cockpitapi.TurnFailed, cockpitapi.TurnSkipped, cockpitapi.TurnCancelled:
		return true
	}
	return false
}

func (e turnEvent) String() string {
	return [...]string{"", "queue", "fold", "seat-read", "seat-post", "seat-pass", "cancel", "claim", "done-ok",
		"done-failed", "epoch-changed", "expire"}[e]
}
