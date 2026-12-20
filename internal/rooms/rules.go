package rooms

import (
	"strconv"
	"strings"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// This file is the one place where the rules of rooms are decided, as pure
// functions with no database, no clock of their own and no I/O: stepTurn (the
// turn state machine), decideMention (what a mention does), lapse (the lazy
// expiry), deriveRoom and deriveSeat (the states a reader sees) and
// parseMentions. The store code (store.go) loads the facts, asks
// here, and applies the answer; TestTurnStateMachine states every row.

// ---- the turn state machine ----------------------------------------------

// turnEvent is something that happens to a turn.
type turnEvent int

const (
	// evQueue: a mention or the owner starts a turn (from no turn).
	evQueue turnEvent = iota + 1
	// evFold: another mention of a seat that has a queued turn in the room.
	evFold
	// evSeatRead: the seat's own read of the room (not a peek).
	evSeatRead
	// evSeatPost: the seat posted in the room.
	evSeatPost
	// evSeatPass: the seat passed in the room.
	evSeatPass
	// evCancel: the room was paused or closed, or the seat was muted, removed
	// or left; or a claim's re-check found it was.
	evCancel
	// evClaim: the seat's machine claimed the turn (relay).
	evClaim
	// evDoneOK: the relay reported the turn finished.
	evDoneOK
	// evDoneFailed: the relay reported the turn failed.
	evDoneFailed
	// evEpochChanged: the machine's daemon claimed with a new epoch.
	evEpochChanged
	// evExpire: the turn has run longer than turnExpiry.
	evExpire
)

// turnFacts are what a transition looks at besides the turn's status.
type turnFacts struct {
	// Wake is the seat's wake kind (WakeKindT3 or WakeKindPoll).
	Wake string
	// Unread is true when the seat has something unread from others in the room.
	Unread bool
	// Posted is true when the seat posted in the room since the turn started.
	Posted bool
}

// noTurn is the status of a seat that has no turn: the "from" of evQueue.
const noTurn = ""

// stepTurn is the turn state machine: the status a turn in `from` moves to on ev,
// and whether it moves at all (ok false: the turn stays as it is, which is the
// answer for every event that does not apply). A turn moves only forward and
// never leaves an ended status (replied, silent, failed, skipped, cancelled).
//
//	from     event                                    to
//	(none)   queue                                    queued
//	queued   fold                                     queued (the mention is folded; no change)
//	queued   seat-read, poll seat                     running; skipped when nothing is unread from others
//	queued   claim, t3 seat                           running; skipped when nothing is unread from others
//	queued   seat-post                                replied
//	queued   seat-pass                                silent
//	queued   cancel                                   cancelled
//	running  seat-post, poll seat                     replied
//	running  seat-pass                                silent
//	running  done-ok                                  replied when the seat posted since the start, else silent
//	running  done-failed, epoch-changed, expire       failed
//
// The claim of a poll seat's turn and the read of a t3 seat's turn do not apply:
// a relay hands out only t3 turns, and a t3 seat's turn is run by its daemon, not
// by a read.
func stepTurn(from string, ev turnEvent, f turnFacts) (to string, ok bool) {
	switch from {
	case noTurn:
		if ev == evQueue {
			return cockpitapi.TurnQueued, true
		}
	case cockpitapi.TurnQueued:
		switch ev {
		case evFold:
			return cockpitapi.TurnQueued, false
		case evSeatRead:
			if f.Wake == cockpitapi.WakeKindPoll {
				return startOrSkip(f), true
			}
		case evClaim:
			if f.Wake == cockpitapi.WakeKindT3 {
				return startOrSkip(f), true
			}
		case evSeatPost:
			return cockpitapi.TurnReplied, true
		case evSeatPass:
			return cockpitapi.TurnSilent, true
		case evCancel:
			return cockpitapi.TurnCancelled, true
		}
	case cockpitapi.TurnRunning:
		switch ev {
		case evSeatPost:
			if f.Wake == cockpitapi.WakeKindPoll {
				return cockpitapi.TurnReplied, true
			}
		case evSeatPass:
			return cockpitapi.TurnSilent, true
		case evDoneOK:
			if f.Posted {
				return cockpitapi.TurnReplied, true
			}
			return cockpitapi.TurnSilent, true
		case evDoneFailed, evEpochChanged, evExpire:
			return cockpitapi.TurnFailed, true
		}
	}
	return from, false
}

func startOrSkip(f turnFacts) string {
	if f.Unread {
		return cockpitapi.TurnRunning
	}
	return cockpitapi.TurnSkipped
}

// ---- mentions -------------------------------------------------------------

// blankCode replaces fenced blocks (``` ... ```, to the end of the text when
// unterminated) and inline code spans (`...` on one line) with spaces: a handle
// quoted as code is not a mention.
func blankCode(text string) string {
	b := []byte(text)
	blank := func(from, to int) {
		for i := from; i < to; i++ {
			if b[i] != '\n' {
				b[i] = ' '
			}
		}
	}
	for i := 0; i < len(b); {
		switch {
		case strings.HasPrefix(text[i:], "```"):
			end := strings.Index(text[i+3:], "```")
			stop := len(b)
			if end >= 0 {
				stop = i + 3 + end + 3
			}
			blank(i, stop)
			i = stop
		case b[i] == '`':
			end := strings.IndexAny(text[i+1:], "`\n")
			if end >= 0 && text[i+1+end] == '`' {
				blank(i, i+1+end+1)
				i += end + 2
			} else {
				i++
			}
		default:
			i++
		}
	}
	return string(b)
}

func isWordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

// parseMentions returns the distinct handles a text addresses, lower-cased, in
// order of first appearance ("owner" included). It does not know which handles
// exist. A mention is "@" at the start of the text or after a character that is
// not part of a word, an address or a path, then a handle (2 to 40 of a-z 0-9 -),
// then a character that cannot continue it: so "a@b.example", "x/@y", "@bob_x",
// "@types/node" and a word longer than a handle address nobody, and neither does
// anything inside code.
func parseMentions(text string) []string {
	text = blankCode(text)
	var out []string
	seen := map[string]bool{}
	for i := 0; i < len(text); i++ {
		if text[i] != '@' || i > 0 && (isWordByte(text[i-1]) || strings.IndexByte("@/.-", text[i-1]) >= 0) {
			continue
		}
		j := i + 1
		for j < len(text) && (isWordByte(text[j]) && text[j] != '_' || text[j] == '-') {
			j++
		}
		if j < len(text) && (isWordByte(text[j]) || text[j] == '/') || j-i-1 > 40 {
			continue
		}
		h := strings.TrimRight(strings.ToLower(text[i+1:j]), "-")
		if len(h) >= 2 && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
		i = j - 1
	}
	return out
}

// mentionOutcome is what a mention of a seat does.
type mentionOutcome int

const (
	// mentionQueue: a turn is queued for the seat.
	mentionQueue mentionOutcome = iota + 1
	// mentionFold: the seat has a queued turn in the room; the mention joins it.
	mentionFold
	// mentionIneligible: the seat cannot be woken (see the reason).
	mentionIneligible
	// mentionBudget: a seat-started turn, and the room's turn budget is spent.
	mentionBudget
	// mentionPaused: the room is paused; the message is recorded and no turn starts.
	mentionPaused
	// mentionNoDiscussion: a discussion turn, and the room's discussion is not
	// active (it never was, or this write ended it); nothing is queued.
	mentionNoDiscussion
)

// mentionFacts are what decideMention looks at.
type mentionFacts struct {
	// ByOwner is true when the owner's message made the mention (the owner's
	// turns spend no budget), false for a seat's message.
	ByOwner bool
	// Free is true for a seat-started turn that an active discussion makes free
	// (contract 1.8): it spends no budget and is never refused for it.
	Free bool
	// RoomStatus is the room's stored status.
	RoomStatus string
	// Active is true while the seat is a member that has not left or been removed.
	Active bool
	Muted  bool
	// HasSession is false for a seat with no session to wake.
	HasSession bool
	// Queued is true when the seat already has a queued turn in the room.
	Queued bool
	// TurnsUsed and TurnBudget are the room's budget.
	TurnsUsed, TurnBudget int
}

// decideMention is the rule of a mention of one seat, in this order: a room that is
// not open starts nothing (paused: recorded only); a seat that is not in the
// room, is muted or has no session is ineligible (no turn, no budget spent); a
// seat with a queued turn folds the mention in (no budget spent); a seat-started
// turn needs budget; otherwise a turn is queued. The reason is the words of the
// transcript line for an outcome that has one.
func decideMention(f mentionFacts) (mentionOutcome, string) {
	switch {
	case f.RoomStatus == cockpitapi.RoomStatusPaused:
		return mentionPaused, ""
	case f.RoomStatus != cockpitapi.RoomStatusOpen:
		return mentionIneligible, "the room is closed"
	case !f.Active:
		return mentionIneligible, "is not in the room"
	case f.Muted:
		return mentionIneligible, "is muted"
	case !f.HasSession:
		return mentionIneligible, "has no session to wake"
	case f.Queued:
		return mentionFold, ""
	case !f.ByOwner && !f.Free && f.TurnsUsed >= f.TurnBudget:
		return mentionBudget, "the turn budget is spent"
	}
	return mentionQueue, ""
}

// ---- derived states -------------------------------------------------------

// idleLimit is how long a queued turn waits for a seat that does not check in
// (a poll seat that does not read or wait, a t3 seat whose machine does not
// claim) before it is cancelled.
const idleLimit = 24 * time.Hour

const (
	reasonExpired = "no result in time"
	reasonIdle    = "the seat did not check in for 24 hours"
	// reasonDiscussionEnded is the reason of a plain discussion turn that was
	// still queued when its discussion ended.
	reasonDiscussionEnded = "the discussion ended before the turn started"
)

// lapse is the rule of the three lazy endings of a turn: a running turn that has
// run for more than turnExpiry fails (evExpire, at the moment it expired); a
// queued turn whose seat has not checked in for idleLimit since the turn was
// queued is cancelled (evCancel, at the moment that was so); and a queued plain
// discussion turn is cancelled when its room's discussion has ended (evCancel, at
// the moment it ended: contract 1.8, a claim or a read never starts one after
// the end). The earlier of the last two wins. Seen is when the seat last checked
// in (poll) or its machine last claimed (t3). ok is false for a turn that has not
// lapsed. A GET reports the ending (effective); the next write that touches the
// room or the seat stores it (expireTurns).
func lapse(t turnRow, now time.Time) (ev turnEvent, reason string, at time.Time, ok bool) {
	switch t.Status {
	case cockpitapi.TurnRunning:
		if started := parseStamp(t.Started); !started.IsZero() && now.Sub(started) > turnExpiry {
			return evExpire, reasonExpired, started.Add(turnExpiry), true
		}
	case cockpitapi.TurnQueued:
		base := parseStamp(t.Requested)
		if seen := parseStamp(t.Seen); seen.After(base) {
			base = seen
		}
		if now.Sub(base) > idleLimit {
			ev, reason, at, ok = evCancel, reasonIdle, base.Add(idleLimit), true
		}
		if t.Disc {
			if active, _, ended := discussionState(t.RoomDisc, now); !active && (!ok || ended.Before(at)) {
				ev, reason, at, ok = evCancel, reasonDiscussionEnded, ended, true
			}
		}
		return ev, reason, at, ok
	}
	return 0, "", time.Time{}, false
}

// ---- discussions (contract 1.8, rooms.discussion) ----------------------------

// discRow is a room's latest discussion as stored (migration 0003). Until is ""
// for a room that never had one. Ended is "" until an end is stored (then a
// cockpitapi.DiscussionEnded* value, EndedAt when it happened); an end by time
// or by absence is derived (discussionState) before a write stores it.
type discRow struct {
	Until, AwayAt  string
	Turns          int
	Ended, EndedAt string
}

// discussionState is the rule of when a discussion is active (contract 1.8): at
// now it is active while nothing ended it, now is before Until, now is before
// AwayAt and fewer than RoomMaxDiscussionTurns turns were made free. For one that
// is not active it gives the reason it ended and when; an end by time and by
// absence that both passed is the one whose time came first, and at the same
// instant it is by time. A room that never had a discussion is not active and has
// no reason.
func discussionState(d discRow, now time.Time) (active bool, reason string, at time.Time) {
	switch {
	case d.Until == "":
		return false, "", time.Time{}
	case d.Ended != "":
		at = parseStamp(d.EndedAt)
		if at.IsZero() {
			at = now
		}
		return false, d.Ended, at
	}
	until, away := parseStamp(d.Until), parseStamp(d.AwayAt)
	switch {
	case !until.After(away) && !now.Before(until):
		return false, cockpitapi.DiscussionEndedTime, until
	case !now.Before(away):
		return false, cockpitapi.DiscussionEndedAway, away
	case d.Turns >= cockpitapi.RoomMaxDiscussionTurns:
		// The write that reaches the ceiling stores this end; it is here so that no
		// row could make a discussion active past it.
		return false, cockpitapi.DiscussionEndedTurns, now
	}
	return true, "", time.Time{}
}

// discussionOn reports whether the room's discussion is active at now.
func discussionOn(d discRow, now time.Time) bool {
	active, _, _ := discussionState(d, now)
	return active
}

// discussionWire is the room's latest discussion as a client sees it at now
// (RoomSummary.Discussion): nil for a room that never had one, an ended one with
// its reason. Until, AwayAt and TurnsUsed are always sent.
func discussionWire(d discRow, now time.Time) *cockpitapi.RoomDiscussion {
	if d.Until == "" {
		return nil
	}
	active, reason, _ := discussionState(d, now)
	out := &cockpitapi.RoomDiscussion{Until: d.Until, AwayAt: d.AwayAt, TurnsUsed: d.Turns}
	if !active {
		out.EndedReason = reason
	}
	return out
}

// activeDiscussion is the discussion a seat's read carries
// (ReadRoomResponse.Discussion): the room's while it is active, else nil.
func activeDiscussion(d discRow, now time.Time) *cockpitapi.RoomDiscussion {
	if !discussionOn(d, now) {
		return nil
	}
	return discussionWire(d, now)
}

// effective is the turn as a reader sees it at now: a lapsed turn is reported as
// it will be stored. Every other turn is as stored.
func effective(t turnRow, now time.Time) turnRow {
	if ev, reason, at, ok := lapse(t, now); ok {
		if to, moved := stepTurn(t.Status, ev, turnFacts{}); moved {
			t.Status, t.Reason, t.Ended = to, reason, stamp(at)
		}
	}
	return t
}

// roomFacts are what deriveRoom looks at: the room's status and what is waiting
// in it. Turns are the effective ones.
type roomFacts struct {
	Status string
	// BudgetBlockedSeat is the seat the spent budget refused, "" when none.
	BudgetBlockedSeat string
	// Active is true when any turn is queued or running.
	Active bool
	// OpenAsks are the seats' open asks to the owner (Seq, Seat), oldest first.
	OpenAsks []cockpitapi.RoomPrompt
	// Failed are the latest turns that failed and were not dismissed, oldest first.
	Failed []turnRow
}

// deriveRoom returns the room's state (closed, paused, waiting, working, quiet:
// the first that holds), the words for why it is waiting, and what waits on the
// owner, in the order asks, failed turns, budget.
func deriveRoom(f roomFacts) (state, waiting string, prompts []cockpitapi.RoomPrompt) {
	prompts = append(prompts, f.OpenAsks...)
	for _, t := range f.Failed {
		prompts = append(prompts, cockpitapi.RoomPrompt{Kind: cockpitapi.PromptFailed, Seat: t.Handle, TurnID: t.ID})
	}
	if f.BudgetBlockedSeat != "" {
		prompts = append(prompts, cockpitapi.RoomPrompt{Kind: cockpitapi.PromptBudget, Seat: f.BudgetBlockedSeat})
	}
	switch {
	case f.Status == cockpitapi.RoomStatusClosed:
		return cockpitapi.RoomStateClosed, "", prompts
	case f.Status == cockpitapi.RoomStatusPaused:
		return cockpitapi.RoomStatePaused, "", prompts
	case len(prompts) > 0:
		return cockpitapi.RoomStateWaiting, waitingText(f, prompts), prompts
	case f.Active:
		return cockpitapi.RoomStateWorking, "", prompts
	}
	return cockpitapi.RoomStateQuiet, "", prompts
}

// waitingText says what the room waits on, for the list the owner decides from: the
// first prompt by name ("@beta asked you (#5)", "@gamma's turn failed: <reason>",
// "the turn budget is spent for @delta") and "and N more" when others wait too. The
// contract leaves the words free; they are made of data the list already loads.
func waitingText(f roomFacts, prompts []cockpitapi.RoomPrompt) string {
	var text string
	switch p := prompts[0]; p.Kind {
	case cockpitapi.PromptAsk:
		text = "@" + p.Seat + " asked you (#" + strconv.Itoa(p.Seq) + ")"
	case cockpitapi.PromptFailed:
		text = "@" + p.Seat + "'s turn failed"
		if len(f.Failed) > 0 && f.Failed[0].Reason != "" {
			text += ": " + clip(f.Failed[0].Reason, 80)
		}
	default:
		text = "the turn budget is spent for @" + p.Seat
	}
	if n := len(prompts) - 1; n > 0 {
		text += " and " + strconv.Itoa(n) + " more"
	}
	return text
}

// seatFacts are what deriveSeat looks at, for one seat in one room.
type seatFacts struct {
	Wake       string
	Muted      bool
	HasSession bool
	// Running and Queued: the seat has such a turn in this room.
	Running, Queued bool
	// Failed: the seat's latest turn in this room failed and was not dismissed.
	Failed bool
	// LastClaim is when the seat's machine last claimed (zero: never).
	LastClaim time.Time
	// LastChecked is when the seat last read or waited (zero: never).
	LastChecked time.Time
}

// deriveSeat returns a seat's state in a room (muted, working, waking,
// unreachable, empty, idle: the first that holds) and, for waking, the detail:
// the daemon has not claimed for daemonSilent (t3 seat; the stored claim lags the last by
// up to claimHeartbeat, which is allowed for) or the poll seat has not read or waited for
// that long.
func deriveSeat(f seatFacts, now time.Time) (state, detail string) {
	switch {
	case f.Muted:
		return cockpitapi.SeatStateMuted, ""
	case f.Running:
		return cockpitapi.SeatStateWorking, ""
	case f.Queued:
		if f.Wake == cockpitapi.WakeKindT3 && (f.LastClaim.IsZero() || now.Sub(f.LastClaim) > daemonSilent+claimHeartbeat) {
			return cockpitapi.SeatStateWaking, cockpitapi.SeatDetailDaemonSilent
		}
		if f.Wake == cockpitapi.WakeKindPoll && (f.LastChecked.IsZero() || now.Sub(f.LastChecked) > daemonSilent) {
			return cockpitapi.SeatStateWaking, cockpitapi.SeatDetailNotChecking
		}
		return cockpitapi.SeatStateWaking, ""
	case f.Failed:
		return cockpitapi.SeatStateUnreachable, ""
	case !f.HasSession:
		return cockpitapi.SeatStateEmpty, ""
	}
	return cockpitapi.SeatStateIdle, ""
}
