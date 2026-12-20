package rooms

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// The relay: the daemon of a machine claims the turns of the t3 seats of that
// machine, runs them, and reports each result. Both routes are the machine tier,
// bound to the machine the token is bound to (the admin tier acts for any).
//
// claim is the machine's heartbeat as well as a claim. Every rule it applies is a
// row of the turn state machine (stepTurn) or of lapse; this file only decides
// which turns to offer to it.

// clockSkewLimit is how far in the future a claim's start value may parse as a time
// before the server answers 422 (the contract's one comparison with the clock).
const clockSkewLimit = 5 * time.Minute

const (
	reasonRestarted = "the daemon restarted"
	reasonNoResult  = "the daemon reported a failure"
)

// claimHeartbeat is how stale the stored claim of a machine may be before another
// claim stores itself. The kit's daemon claims every 2 s by default (a service it
// installs, every 15 s), so with 6 s two claims in three, or seven in eight at 15 s,
// are reads. The stored time is never more than this behind the last claim, so a seat
// reads "daemon not answering" when the stored claim is older than daemonSilent plus
// this (deriveSeat): a daemon that claims is never read as silent, and one that stopped
// reads silent from 45 s after its last claim at the earliest and 51 s at the latest.
const claimHeartbeat = 6 * time.Second

// handleRelayClaim is POST /v1/rooms/relay/claim. The start value (relay_started_at)
// is an opaque epoch compared by equality with the machine's previous one; a
// different one means the daemon restarted and the machine's running turns of t3
// seats fail. A turn is handed out once: it moves to running in the same
// transaction, so a claim whose answer was lost does not get it again (it ends
// through done, the next epoch change or the expiry). Before it is handed out a
// turn is checked again (a seat that left or was muted, a room that is paused or
// closed cancel it) and one with nothing unread is skipped. A seat that already
// runs a turn gets none.
//
// A claim that has nothing to do (the epoch and what it says about daemon starts are
// the ones stored, the stored claim is fresh, the machine has no live t3 turn and,
// when it allows starts, no start waits for it) is answered from a read: the kit
// claims every two seconds, and that is no write.
//
// Daemon starts (contract 1.7): a claim with start_sessions stores that the machine
// allows starts in its repos (the AutoStart check of an invite reads it), and is
// handed the starts that wait for one of those repos, each once (handOut); a claim
// without it stores that the machine allows none and is handed nothing. A new epoch
// fails the machine's starts that were handed out and have no result, as it fails
// its running turns. Two daemons that claim with one
// machine id and different epochs fail each other's turns at every claim; the
// contract allows nothing else, and a copied configuration is the usual cause.
//
// The request log writes a claim at debug level (httpapi.Quiet) only when it
// changed nothing an operator needs to see: an idle claim, or a write that only
// refreshed the stored claim time (the same epoch and start settings, nothing
// failed, lapsed or handed out). A machine's first claim, a new epoch (a
// restart, or two daemons with one machine id), new start settings and every
// claim that moved a turn or a start are logged at info.
func (s *service) handleRelayClaim(w http.ResponseWriter, r *http.Request) {
	var in cockpitapi.RelayClaimRequest
	if !readJSON(w, r, &in) {
		return
	}
	machine, ref := bindCaller(principal(r), in.MachineID)
	switch {
	case ref != nil:
		writeRefusal(w, ref)
		return
	case machine == "":
		writeRefusal(w, bad("machine_id is required"))
		return
	}
	now := s.now()
	if at, err := time.Parse(time.RFC3339Nano, in.RelayStartedAt); err == nil && at.After(now.Add(clockSkewLimit)) {
		writeRefusal(w, refuse(http.StatusUnprocessableEntity, "relay_started_at is more than five minutes in the future",
			"the daemon's clock is ahead of the server's: check the system time"))
		return
	}
	out := cockpitapi.RelayClaimResponse{Turns: []cockpitapi.RelayTurn{}}
	st := startSettings(in)
	if s.idleClaim(r.Context(), machine, in.RelayStartedAt, st, now) {
		httpapi.Quiet(r)
		writeJSON(w, http.StatusOK, out)
		return
	}
	quiet := false
	if !s.write(w, r, "relay claim", func(ctx context.Context, tx *sql.Tx, fx *effects) error {
		out.Turns, out.Starts = out.Turns[:0], nil
		beat, err := claim(ctx, tx, now, fx, machine, in.RelayStartedAt, st, &out.Turns)
		if err != nil {
			return err
		}
		if in.StartSessions {
			if err := handOut(ctx, tx, now, fx, machine, in.Repos, &out.Starts); err != nil {
				return err
			}
		}
		quiet = beat && len(out.Turns) == 0 && len(out.Starts) == 0 && fx.none()
		return nil
	}) {
		return
	}
	if quiet {
		httpapi.Quiet(r)
	}
	for i := range out.Starts {
		out.Starts[i].Code = s.code(out.Starts[i].Invite)
	}
	writeJSON(w, http.StatusOK, out)
}

// starts is what a claim says about daemon starts, as stored: whether the machine
// allows them, and the repos it may start in (a JSON array; "[]" without starts).
type starts struct {
	allowed bool
	repos   string
}

func startSettings(in cockpitapi.RelayClaimRequest) starts {
	if !in.StartSessions {
		return starts{repos: "[]"}
	}
	repos, _ := json.Marshal(append([]string{}, in.Repos...))
	return starts{allowed: true, repos: string(repos)}
}

// stored is the machine's stored epoch and claim time, whether the stored epoch
// and start settings are the claim's (same), and whether the claim is fresh
// enough that storing it again would change nothing that is read: the same
// epoch and start settings, stored less than claimHeartbeat ago.
func stored(ctx context.Context, q queryer, now time.Time, machine, epoch string, st starts) (prev string, known, same, fresh bool, err error) {
	var at string
	var was starts
	err = q.QueryRowContext(ctx, `SELECT epoch, last_claim_at, start_sessions, start_repos FROM rooms_relays WHERE machine_id = ?`, machine).Scan(&prev, &at, &was.allowed, &was.repos)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, false, false, nil
	}
	age := now.Sub(parseStamp(at))
	same = err == nil && prev == epoch && was == st
	return prev, true, same, same && age >= 0 && age < claimHeartbeat, err
}

// idleClaim reports whether a claim has nothing to read or write (see handleRelayClaim).
func (s *service) idleClaim(ctx context.Context, machine, epoch string, st starts, now time.Time) bool {
	if _, _, _, fresh, err := stored(ctx, s.db, now, machine, epoch, st); err != nil || !fresh {
		return false
	}
	if st.allowed {
		var waiting int
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM rooms_invites WHERE machine_id = ? AND start = 'waiting' AND status = 'open'
			AND opened_at >= ? AND repo IN (SELECT value FROM json_each(?)))`, machine, stamp(now.Add(-inviteLifetime)), st.repos).Scan(&waiting); err != nil || waiting == 1 {
			return false
		}
	}
	turns, err := loadTurns(ctx, s.db, qLiveByMachine, machine)
	if err != nil {
		return false
	}
	for _, t := range turns {
		if t.Wake == cockpitapi.WakeKindT3 {
			return false
		}
	}
	return true
}

// claim is the write of a claim. The machine's live turns are loaded once, as they
// are stored before this claim counts as a sign of life, so that the lapse of a turn
// (24 hours without a claim, for a queued one) is judged against the previous claim:
// a daemon that was away that long does not rescue the turns that lapsed meanwhile.
// Each turn is then, in this order: stored as lapsed; failed with the daemon's
// restart when it is a running t3 turn and the epoch changed (the first claim of a
// machine has no previous epoch and fails nothing); or, when it is a queued t3
// turn, offered. beat reports that the machine's stored epoch and start settings
// were already the claim's, so the claim at most refreshed the stored claim time.
func claim(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, machine, epoch string, st starts, out *[]cockpitapi.RelayTurn) (beat bool, err error) {
	turns, err := loadTurns(ctx, tx, qLiveByMachine, machine)
	if err != nil {
		return false, err
	}
	prev, known, same, fresh, err := stored(ctx, tx, now, machine, epoch, st)
	if err != nil {
		return false, err
	}
	// The discussions of the turns' rooms that ended by time or by absence are
	// stored first (contract 1.8): the claim then cancels a plain discussion turn
	// whose discussion ended (lapse) and never hands it out.
	if err := settleDiscussions(ctx, tx, now, fx, "", turns); err != nil {
		return false, err
	}
	if !fresh {
		if _, err := tx.ExecContext(ctx, `INSERT INTO rooms_relays (machine_id, epoch, last_claim_at, start_sessions, start_repos) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (machine_id) DO UPDATE SET epoch = excluded.epoch, last_claim_at = excluded.last_claim_at,
			start_sessions = excluded.start_sessions, start_repos = excluded.start_repos`, machine, epoch, stamp(now), st.allowed, st.repos); err != nil {
			return false, err
		}
	}
	restarted := known && prev != epoch
	if restarted {
		rows, err := loadInvites(ctx, tx, `machine_id = ? AND start = 'starting'`, machine)
		if err != nil {
			return false, err
		}
		for _, x := range rows {
			fx.room(x.Room)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE rooms_invites SET start = 'failed', reason = ? WHERE machine_id = ? AND start = 'starting'`,
			reasonRestarted, machine); err != nil {
			return false, err
		}
	}
	for _, t := range turns {
		if ev, reason, at, ok := lapse(t, now); ok {
			if _, err := moveTurn(ctx, tx, at, fx, t, ev, turnFacts{}, reason); err != nil {
				return false, err
			}
			continue
		}
		switch {
		case t.Wake != cockpitapi.WakeKindT3:
		case t.Status == cockpitapi.TurnRunning && restarted:
			if _, err := moveTurn(ctx, tx, now, fx, t, evEpochChanged, turnFacts{Wake: t.Wake}, reasonRestarted); err != nil {
				return false, err
			}
		case t.Status == cockpitapi.TurnQueued:
			rt, handed, err := offer(ctx, tx, now, fx, t)
			if err != nil {
				return false, err
			}
			if handed {
				*out = append(*out, rt)
			}
		}
	}
	return known && same, nil
}

// offer decides what a claim does with one queued turn of a t3 seat: cancel it when
// the seat or the room no longer allows it, otherwise hand it out (running), skip it
// (nothing unread) or leave it queued (the seat runs a turn already). A turn the owner
// forced (force_turn) is never skipped for want of unread messages: the owner asked.
func offer(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, t turnRow) (cockpitapi.RelayTurn, bool, error) {
	seat, ok, err := loadSeat(ctx, tx, t.Handle)
	if err != nil || !ok || seat.MachineID != t.Machine {
		return cockpitapi.RelayTurn{}, false, err
	}
	room, err := loadRoom(ctx, tx, t.Room)
	if err != nil {
		return cockpitapi.RelayTurn{}, false, err
	}
	mem, isMember, err := loadMember(ctx, tx, t.Room, t.Handle)
	if err != nil {
		return cockpitapi.RelayTurn{}, false, err
	}
	reason := ""
	switch {
	case !isMember || !mem.active():
		reason = "the seat is no longer a member of the room"
	case mem.Muted:
		reason = "the seat is muted"
	case room.Status != cockpitapi.RoomStatusOpen:
		reason = "the room is " + room.Status
	}
	if reason != "" {
		_, err := moveTurn(ctx, tx, now, fx, t, evCancel, turnFacts{}, reason)
		return cockpitapi.RelayTurn{}, false, err
	}
	var unread int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM rooms_messages WHERE room_id = ? AND seq > ? AND author_kind <> 'system' AND author_handle <> ?)`,
		t.Room, mem.LastRead, t.Handle).Scan(&unread); err != nil {
		return cockpitapi.RelayTurn{}, false, err
	}
	moved, err := moveTurn(ctx, tx, now, fx, t, evClaim, turnFacts{Wake: t.Wake, Unread: unread == 1 || t.Trigger == cockpitapi.TurnTriggerOwner}, "nothing new to read")
	if err != nil || !moved {
		return cockpitapi.RelayTurn{}, false, err
	}
	if t, err = loadTurn(ctx, tx, t.ID); err != nil || t.Status != cockpitapi.TurnRunning {
		return cockpitapi.RelayTurn{}, false, err
	}
	prompt := wakePrompt(t.Room, seat.Handle, t.Trigger)
	if t.Disc {
		prompt = discussionPrompt(t.Room, seat.Handle, t.RoomDisc.Until)
	}
	return cockpitapi.RelayTurn{TurnID: t.ID, Room: t.Room, Handle: seat.Handle, Repo: seat.Repo, Runtime: seat.Runtime,
		WakeKind: seat.WakeKind, WakeAddress: seat.WakeAddress, Lane: seat.Lane, Prompt: prompt, Trigger: t.Trigger}, true, nil
}

// wakePrompt is what a woken seat is told. It carries no message text, only the
// names the server made itself: a wake path never carries what a person or a seat
// wrote, and the seat reads the room itself. A turn the owner forced says so and does
// not offer to pass: the owner asked for an answer, whether or not anything is new.
// A plain discussion turn has its own text (discussionPrompt).
func wakePrompt(room, handle, trigger string) string {
	head := "You were woken in the room \"" + room + "\" as @" + handle + ". "
	if trigger == cockpitapi.TurnTriggerOwner {
		return head + "The owner asked you to take a turn now, even if nothing in the room is new. Read the room and reply there."
	}
	return head + "Read the room, reply there if you have something to add, and otherwise pass."
}

// plainReason makes the daemon's reason one line of text: a control character (a
// line break included) or a direction character becomes a space, so that nothing in
// it can shape how the reason is shown. The daemon's report is read by no person
// first, so this one is cleaned, where a field a person writes is refused.
func plainReason(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || isBidi(r) {
			return ' '
		}
		return r
	}, s))
}

// handleRelayDone is POST /v1/rooms/relay/done: the daemon's report of a turn. A
// turn of another machine is 403 and an unknown one 404. Everything else is 2xx:
// the result is stored when the turn is running, and a turn that ended otherwise
// meanwhile (a pass, the expiry, an epoch change), or was never handed out, is left
// as it is, so that the daemon stops retrying.
func (s *service) handleRelayDone(w http.ResponseWriter, r *http.Request) {
	var in cockpitapi.RelayDonePayload
	if !readJSON(w, r, &in) {
		return
	}
	p := principal(r)
	machine, ref := bindCaller(p, in.MachineID)
	switch {
	case ref != nil:
		writeRefusal(w, ref)
		return
	case in.TurnID < 1 || in.TurnID > cockpitapi.MaxRelayTurnID:
		writeRefusal(w, bad("turn_id is a whole number from 1 to %d", cockpitapi.MaxRelayTurnID))
		return
	}
	now := s.now()
	if !s.write(w, r, "relay done", func(ctx context.Context, tx *sql.Tx, fx *effects) error {
		t, err := loadTurn(ctx, tx, in.TurnID)
		if err != nil {
			return err
		}
		if machine != "" && t.Machine != machine {
			return forbidden("this turn belongs to another machine", "")
		}
		if err := expireTurns(ctx, tx, now, fx, scope{room: t.Room}); err != nil {
			return err
		}
		if t, err = loadTurn(ctx, tx, in.TurnID); err != nil {
			return err
		}
		ev, reason := evDoneOK, ""
		if !in.OK {
			ev, reason = evDoneFailed, plainReason(in.Reason)
			if reason == "" {
				reason = reasonNoResult
			}
		}
		_, err = moveTurn(ctx, tx, now, fx, t, ev, turnFacts{Wake: t.Wake}, reason)
		return err
	}) {
		return
	}
	writeJSON(w, http.StatusOK, cockpitapi.RoomActionResponse{Status: "recorded"})
}
