package rooms

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// The owner actions, POST /v1/rooms/owner/{action} (the tier is auth.RequireOwner: the
// admin tier or a human session). Each is a row of ownerActions: what makes its request
// valid (400, 413) and its rule, which runs in one write. Every change of a turn goes
// through moveTurn (or queueTurn for a new one), so the state machine in rules.go is the
// only place that decides what a turn does.
//
// An action that is already in effect answers 2xx with the effect (a repeat is harmless),
// as the contract says: pause of a paused room, mute of a muted seat, close of a closed
// room, remove_member of a removed seat, set_budget with the same budget, dismiss of a
// dismissed ask or turn. A repeat that cannot be a no-op follows the contract's 409 or
// 404: confirm_request and deny_request of a decided request (409), delete_seat of a
// deleted seat (404), force_turn of a seat that has a turn (409), add_member of a member
// (409). A closed room takes nothing more: every action that would change it is 409,
// except close itself and dismiss (which only clears what waits on the owner), and
// show_invite and revoke_invite (closing revoked its invites already). The actions
// of contract 1.7 (invite, show_invite, revoke_invite, set_lead) are in invites.go, and
// set_alias of contract 1.8 is in alias.go and discuss in discussion.go.

type ownerAction struct {
	// check is the validity of the request that needs no database: 400 and 413.
	check func(in *cockpitapi.RoomOwnerRequest) *refusal
	// apply is the rule of the action.
	apply func(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error
}

var ownerActions = map[string]ownerAction{
	cockpitapi.RoomOwnerCreate:         {checkCreate, applyCreate},
	cockpitapi.RoomOwnerAddMember:      {need("room", "seat"), applyAddMember},
	cockpitapi.RoomOwnerRemoveMember:   {need("room", "seat"), applyRemoveMember},
	cockpitapi.RoomOwnerSend:           {checkSend, applySend},
	cockpitapi.RoomOwnerForceTurn:      {need("room", "seat"), applyForceTurn},
	cockpitapi.RoomOwnerPause:          {need("room", "on"), applyPause},
	cockpitapi.RoomOwnerClose:          {need("room"), applyClose},
	cockpitapi.RoomOwnerMute:           {need("room", "seat", "on"), applyMute},
	cockpitapi.RoomOwnerDeleteSeat:     {need("seat"), applyDeleteSeat},
	cockpitapi.RoomOwnerSetBudget:      {checkSetBudget, applySetBudget},
	cockpitapi.RoomOwnerDismiss:        {checkDismiss, applyDismiss},
	cockpitapi.RoomOwnerConfirmRequest: {needRequest, applyConfirmRequest},
	cockpitapi.RoomOwnerDenyRequest:    {checkDeny, applyDenyRequest},
	cockpitapi.RoomOwnerInvite:         {checkInvite, applyInvite},
	cockpitapi.RoomOwnerShowInvite:     {needInvite, applyShowInvite},
	cockpitapi.RoomOwnerRevokeInvite:   {needInvite, applyRevokeInvite},
	cockpitapi.RoomOwnerSetLead:        {need("room"), applySetLead},
	cockpitapi.RoomOwnerSetAlias:       {need("seat"), applySetAlias},
	cockpitapi.RoomOwnerDiscuss:        {checkDiscuss, applyDiscuss},
}

// OwnerActions returns the names of the owner actions, sorted: the {action}
// values POST /v1/rooms/owner/{action} serves, each a state change the admin
// token may make. internal/app's A11 test lists them one by one, so a new
// action must be read against ADR-0008 A11 before it passes.
func OwnerActions() []string {
	names := make([]string, 0, len(ownerActions))
	for name := range ownerActions {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// handleOwner is POST /v1/rooms/owner/{action}; an action the server does not define is 404.
func (s *service) handleOwner(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("action")
	act, ok := ownerActions[name]
	if !ok {
		writeRefusal(w, notFound("owner action", "this server does not define it"))
		return
	}
	var in cockpitapi.RoomOwnerRequest
	if !readJSON(w, r, &in) {
		return
	}
	if ref := act.check(&in); ref != nil {
		writeRefusal(w, ref)
		return
	}
	var resp cockpitapi.RoomOwnerResponse
	now := s.now()
	if !s.write(w, r, name, func(ctx context.Context, tx *sql.Tx, fx *effects) error {
		resp = cockpitapi.RoomOwnerResponse{}
		return act.apply(ctx, tx, now, fx, &in, &resp)
	}) {
		return
	}
	s.withCodes(resp.Invites, false) // invite and show_invite: the owner sees the codes
	writeJSON(w, http.StatusOK, resp)
}

// ---- what the requests need ---------------------------------------------------

// need is the check of an action whose request must carry the named fields (room, seat,
// on): 400 naming all of them when one is missing.
func need(fields ...string) func(in *cockpitapi.RoomOwnerRequest) *refusal {
	msg := fields[0] + " is required"
	if n := len(fields); n > 1 {
		msg = strings.Join(fields[:n-1], ", ") + " and " + fields[n-1] + " are required"
	}
	return func(in *cockpitapi.RoomOwnerRequest) *refusal {
		for _, f := range fields {
			if f == "room" && in.Room == "" || f == "seat" && in.Seat == "" || f == "on" && in.On == nil {
				return bad("%s", msg)
			}
		}
		return nil
	}
}

var requestIDRE = regexp.MustCompile(`^rq-[0-9]{1,15}$`)

func needRequest(in *cockpitapi.RoomOwnerRequest) *refusal {
	if !requestIDRE.MatchString(in.Request) {
		return bad("request is required: the id of a request, rq-<number>")
	}
	return nil
}

func checkDeny(in *cockpitapi.RoomOwnerRequest) *refusal {
	if ref := needRequest(in); ref != nil {
		return ref
	}
	return checkNote("reason", in.Reason, cockpitapi.RoomMaxNoteBytes, false)
}

func checkSetBudget(in *cockpitapi.RoomOwnerRequest) *refusal {
	switch {
	case in.Room == "" || in.Budget == nil:
		return bad("room and budget are required")
	case *in.Budget < 0 || *in.Budget > cockpitapi.RoomMaxTurnBudget:
		return bad("budget must be 0 to %d", cockpitapi.RoomMaxTurnBudget)
	}
	return nil
}

func checkDismiss(in *cockpitapi.RoomOwnerRequest) *refusal {
	switch {
	case in.Room == "":
		return bad("room is required")
	case (in.Seq != 0) == (in.TurnID != 0):
		return bad("send either seq (an ask) or turn_id (a failed turn), not both and not neither")
	case in.Seq < 0 || in.TurnID < 0:
		return bad("seq and turn_id are positive")
	}
	return nil
}

// ---- shared steps ---------------------------------------------------------------

func closedRoom() *refusal {
	return conflict("the room is closed", "a closed room keeps its transcript and briefing and takes nothing more")
}

// roomFor loads a room for an action and stores the lapse of its turns first, like
// every write into a room (and the end of a discussion that ended by its time or
// by the owner's absence), and returns the room as that left it. open is true for
// an action a closed room refuses.
func roomFor(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, id string, open bool) (roomRow, error) {
	room, err := loadRoom(ctx, tx, id)
	if err != nil {
		return room, err
	}
	if err := expireTurns(ctx, tx, now, fx, scope{room: room.ID}); err != nil {
		return room, err
	}
	if room, err = loadRoom(ctx, tx, id); err != nil {
		return room, err
	}
	if open && room.Status == cockpitapi.RoomStatusClosed {
		return room, closedRoom()
	}
	return room, nil
}

// seatOf loads a seat for an action: 404 when there is none.
func seatOf(ctx context.Context, tx *sql.Tx, handle string) (seatRow, error) {
	seat, ok, err := loadSeat(ctx, tx, handle)
	if err == nil && !ok {
		err = notFound("seat", "a seat exists once its session has taken one")
	}
	return seat, err
}

// roomIDFor makes a room's id from its name: the name in handle form, at most 40
// characters (a hash of the name when that is under two). An id that would be a route
// segment is 400.
func roomIDFor(name string) (string, *refusal) {
	id := strings.TrimRight(clip(slug(name), 40), "-")
	if len(id) < 2 {
		// A name with fewer than two Latin letters or digits (Cyrillic, Japanese, emoji, "A")
		// takes an id from a hash of the name: ASCII, so a valid path segment, and the same
		// name gives the same id, so that "name in use" still holds.
		sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(name))))
		id = "room-" + hex.EncodeToString(sum[:4])
	}
	if reservedIDs[id] {
		return "", bad("a room named %q would take the id %q, which is a route of this API", name, id)
	}
	return id, nil
}

// makeRoom makes a room with members (seats that exist: 404 for one that does not) and
// returns its id: 409 for a name or id in use or at the cap of open rooms. It is the one
// place a room is made: the owner's create and the approval of a create request.
func makeRoom(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, name, purpose string, listed bool, budget int, members []string) (string, error) {
	id, ref := roomIDFor(name)
	if ref != nil {
		return "", ref
	}
	for _, m := range members {
		if _, err := seatOf(ctx, tx, m); err != nil {
			return "", err
		}
	}
	var open, taken int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms_rooms WHERE status <> 'closed'`).Scan(&open); err != nil {
		return "", err
	}
	if open >= maxOpenRooms {
		return "", conflict("the server holds its limit of open rooms", "close a room first")
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms_rooms WHERE id = ? OR name = ?`, id, name).Scan(&taken); err != nil {
		return "", err
	}
	if taken > 0 {
		return "", conflict("a room with that name or id exists", "choose another name; a closed room keeps its name")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO rooms_rooms (id, name, purpose, listed, turn_budget, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, name, purpose, listed, budget, stamp(now)); err != nil {
		return "", err
	}
	for _, m := range members {
		if _, err := tx.ExecContext(ctx, `INSERT INTO rooms_members (room_id, handle, joined_at) VALUES (?, ?, ?)`, id, m, stamp(now)); err != nil {
			return "", err
		}
	}
	fx.room(id)
	return id, nil
}

// admit makes the seat a current member of the room (not removed, its cursor and its
// mute where they were), with room for it, and reports whether anything changed: a seat that
// is a member already is left as it is.
func admit(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, room, handle string) (changed bool, err error) {
	mem, ok, err := loadMember(ctx, tx, room, handle)
	if err != nil || (ok && mem.active()) {
		return false, err
	}
	if err := roomHasSpace(ctx, tx, room); err != nil {
		return false, err
	}
	if ok {
		_, err = tx.ExecContext(ctx, `UPDATE rooms_members SET left_at = NULL, removed_by_owner = 0, joined_at = ? WHERE room_id = ? AND handle = ?`,
			stamp(now), room, handle)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO rooms_members (room_id, handle, joined_at) VALUES (?, ?, ?)`, room, handle, stamp(now))
	}
	fx.room(room)
	return err == nil, err
}

// ---- create, add_member, remove_member, send ----------------------------------------

func checkCreate(in *cockpitapi.RoomOwnerRequest) *refusal {
	if ref := checkLine("name", in.Name, cockpitapi.RoomMaxNameBytes, true); ref != nil {
		return ref
	}
	if ref := checkNote("purpose", in.Purpose, cockpitapi.RoomMaxPurposeBytes, false); ref != nil {
		return ref
	}
	if len(in.Members) > cockpitapi.RoomMaxMembers {
		return tooLarge("members", cockpitapi.RoomMaxMembers, "seats")
	}
	if in.Budget != nil && (*in.Budget < 0 || *in.Budget > cockpitapi.RoomMaxTurnBudget) {
		return bad("budget must be 0 to %d", cockpitapi.RoomMaxTurnBudget)
	}
	if _, ref := roomIDFor(in.Name); ref != nil {
		return ref
	}
	for _, m := range in.Members {
		if !validHandle(m) {
			return bad("members are seat handles")
		}
	}
	return nil
}

// applyCreate is the action create: a room with its members, budget and whether it is
// listed. The reply's room is the new id.
func applyCreate(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	budget := cockpitapi.RoomDefaultTurnBudget
	if in.Budget != nil {
		budget = *in.Budget
	}
	id, err := makeRoom(ctx, tx, now, fx, in.Name, in.Purpose, in.Listed, budget, slices.Compact(slices.Sorted(slices.Values(in.Members))))
	resp.Room = id
	return err
}

// applyAddMember is the action add_member: the seat becomes a member, also one the owner
// removed earlier or that left (it is a member again, with its cursor and its mute where
// they were). 409 when it is a member already, the room is closed or the room is full.
func applyAddMember(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	room, err := roomFor(ctx, tx, now, fx, in.Room, true)
	if err != nil {
		return err
	}
	if _, err := seatOf(ctx, tx, in.Seat); err != nil {
		return err
	}
	resp.Room = room.ID
	if changed, err := admit(ctx, tx, now, fx, room.ID, in.Seat); err != nil {
		return err
	} else if !changed {
		return conflict("the seat is already a member", "")
	}
	return nil
}

// applyRemoveMember is the action remove_member: the seat leaves the room and cannot
// rejoin by itself. Its queued turn there is cancelled and its running turn ends, as
// replied or silent by what the seat posted since it started, because it can no longer
// pass or post. A lead removed is no longer the lead. A seat that was removed already is
// left as it is (2xx); one that left by itself is marked removed.
func applyRemoveMember(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	room, err := roomFor(ctx, tx, now, fx, in.Room, true)
	if err != nil {
		return err
	}
	seat, err := seatOf(ctx, tx, in.Seat)
	if err != nil {
		return err
	}
	resp.Room = room.ID
	mem, ok, err := loadMember(ctx, tx, room.ID, seat.Handle)
	switch {
	case err != nil:
		return err
	case !ok:
		return notFound("member", "the seat is not a member of this room")
	case mem.Removed:
		return nil
	}
	fx.room(room.ID)
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_members SET left_at = COALESCE(left_at, ?), removed_by_owner = 1 WHERE room_id = ? AND handle = ?`,
		stamp(now), room.ID, seat.Handle); err != nil {
		return err
	}
	if err := cancelQueued(ctx, tx, now, fx, room.ID, seat.Handle, "the owner removed the seat from the room"); err != nil {
		return err
	}
	if err := dropLead(ctx, tx, now, fx, room.ID, seat.Handle); err != nil {
		return err
	}
	return settleOwn(ctx, tx, now, fx, seat, room.ID, evDoneOK)
}

func checkSend(in *cockpitapi.RoomOwnerRequest) *refusal {
	switch {
	case !validClientID(in.ID):
		return bad("id is required: 1 to %d of A-Z a-z 0-9 . _ : @ + ~ -", maxClientIDBytes)
	case in.Room == "":
		return bad("room is required")
	}
	return checkBody("text", in.Text, cockpitapi.RoomMaxTextBytes, true)
}

// applySend is the action send: the owner's message. It is idempotent on its id (a
// repeat with the same text answers the original seq with duplicate true, other text is
// 409). It resets the room's turn budget, answers the open asks of the seats it
// mentions (and the asks they forward, whose askers get a turn as if mentioned), and
// starts a turn for each seat it mentions (the owner's turns spend no budget). A closed
// room is 409; a paused room records it and starts nothing. Its "@all" or "@here"
// (contract 1.8, rooms.all) starts a turn for every member that can answer
// (planAll); a mention of a seat's alias reaches nobody and a line says whose it is.
// While the room's discussion is active (contract 1.8, rooms.discussion) it gives
// the other members discussion turns after its mention turns, and, sent by a
// person signed in to the Cockpit, it moves the discussion's away limit.
func applySend(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	resp.Room = in.Room
	room, err := roomFor(ctx, tx, now, fx, in.Room, false)
	if err != nil {
		return err
	}
	if prev, ok, err := findByClientID(ctx, tx, room.ID, in.ID); err != nil {
		return err
	} else if ok {
		if !prev.sameSend(cockpitapi.MessageKindOwner, cockpitapi.OwnerMention, in.Text, "") {
			return conflict("a different message with this id is already stored", "send a changed message under a new id")
		}
		resp.Seq, resp.Duplicate = prev.Seq, true
		return nil
	}
	if room.Status == cockpitapi.RoomStatusClosed {
		return closedRoom()
	}
	plan, err := planMentions(ctx, tx, room.ID, cockpitapi.OwnerMention, in.Text)
	if err != nil {
		return err
	}
	var all allPlan
	if plan.All {
		if all, err = planAll(ctx, tx, room); err != nil {
			return err
		}
		for _, h := range all.reach {
			if !slices.Contains(plan.Stored, h) {
				plan.Stored = append(plan.Stored, h)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_rooms SET turns_used = 0, budget_blocked_seat = '' WHERE id = ?`, room.ID); err != nil {
		return err
	}
	// Only a person's message is a word from the owner for the away limit of a
	// discussion: a bearer token on the owner's machine can be read by its agents.
	if byPerson(ctx) {
		if err := ownerWord(ctx, tx, now, room); err != nil {
			return err
		}
	}
	if resp.Seq, err = appendMessage(ctx, tx, now, room.ID, newMessage{Kind: cockpitapi.MessageKindOwner, Author: cockpitapi.OwnerMention,
		ClientID: in.ID, Body: in.Text, Mentions: plan.Stored}); err != nil {
		return err
	}
	if len(plan.Targets) > 0 {
		args := []any{room.ID}
		for _, h := range plan.Targets {
			args = append(args, h)
		}
		seqs, err := askSeqs(ctx, tx, `room_id = ? AND state = 'open' AND handle IN (`+marks(len(plan.Targets))+`)`, args...)
		if err != nil {
			return err
		}
		ended, err := endAsks(ctx, tx, room.ID, seqs, cockpitapi.AskAnswered)
		if err != nil {
			return err
		}
		for _, h := range forwardedAskers(ended) {
			if !slices.Contains(plan.Targets, h) {
				plan.Targets = append(plan.Targets, h)
			}
		}
	}
	if plan.All {
		// Every member @all reaches has its turn from it; the other mentions make the
		// lines they make without it.
		plan.Targets = slices.DeleteFunc(plan.Targets, func(h string) bool { return slices.Contains(all.reach, h) })
		if err := wakeAll(ctx, tx, now, fx, room.ID, all, plan.AllWord, resp.Seq); err != nil {
			return err
		}
	}
	for _, u := range plan.Unknown {
		if plan.AliasOf[u] != "" {
			if _, err := systemLine(ctx, tx, now, room.ID, plan.unknownNote(u), 0); err != nil {
				return err
			}
		}
	}
	if _, err := startTurns(ctx, tx, now, fx, room.ID, plan, resp.Seq, true); err != nil {
		return err
	}
	if err := discussionTurns(ctx, tx, now, fx, room.ID, cockpitapi.OwnerMention, resp.Seq); err != nil {
		return err
	}
	fx.room(room.ID)
	return nil
}

// allPlan is who the owner's "@all" reaches: reach are the members it starts a
// turn for (or folds into the one queued), noSession the members it cannot wake
// because they have no session; both in handle order. A paused room is reached by
// nothing and gets no line.
type allPlan struct {
	paused           bool
	reach, noSession []string
}

// planAll reads the room's members for the owner's "@all": every member that has
// not left and is not muted, split by whether it has a session to wake. It does not
// spend budget and RoomMaxMentions does not bound it (RoomMaxMembers does).
func planAll(ctx context.Context, tx *sql.Tx, room roomRow) (allPlan, error) {
	if room.Status == cockpitapi.RoomStatusPaused {
		return allPlan{paused: true}, nil
	}
	var p allPlan
	rows, err := tx.QueryContext(ctx, `SELECT m.handle, s.wake_address <> '' OR s.session_id <> '' FROM rooms_members m
		JOIN rooms_seats s ON s.handle = m.handle WHERE m.room_id = ? AND m.left_at IS NULL AND m.muted = 0 ORDER BY m.handle`, room.ID)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var h string
		var session bool
		if err := rows.Scan(&h, &session); err != nil {
			return p, err
		}
		if session {
			p.reach = append(p.reach, h)
		} else {
			p.noSession = append(p.noSession, h)
		}
	}
	return p, rows.Err()
}

// wakeAll queues the turns of the owner's "@all" (as the owner's mentions: no
// budget, a queued turn folds the mention in) and writes the one line that counts
// them and names the members with no session, instead of a line per turn. The line
// names the word the owner typed (word: "all", or "here" when "@all" is not in the text).
func wakeAll(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, room string, all allPlan, word string, seq int) error {
	if all.paused {
		return nil
	}
	woken, folded := 0, 0
	for _, h := range all.reach {
		q, err := queueTurn(ctx, tx, now, fx, queueIn{Room: room, Seat: h, Trigger: cockpitapi.TurnTriggerMention, TriggerSeq: seq, ByOwner: true, Quiet: true})
		if err != nil {
			return err
		}
		switch q.Outcome {
		case mentionQueue:
			woken++
			fx.woke(h, q.Wake == cockpitapi.WakeKindT3)
		case mentionFold:
			folded++
		}
	}
	line := fmt.Sprintf("@%s from the owner: waking %d %s", word, woken, plural(woken, "seat", "seats"))
	if folded > 0 {
		line += fmt.Sprintf("; %d already had a turn waiting", folded)
	}
	if len(all.noSession) > 0 {
		line += "; no session to wake: @" + strings.Join(all.noSession, ", @")
	}
	_, err := systemLine(ctx, tx, now, room, line, 0)
	return err
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// ---- force_turn, pause, close, mute, set_budget --------------------------------------

// applyForceTurn is the action force_turn: a turn for the seat, spending no budget. The
// reply's turn_id is the turn. 409 for a seat that is not a member, has no session, is
// muted, or has a turn queued or running in the room, and for a paused room. Nothing is
// stored for a refusal.
func applyForceTurn(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	room, err := roomFor(ctx, tx, now, fx, in.Room, true)
	if err != nil {
		return err
	}
	if _, err := seatOf(ctx, tx, in.Seat); err != nil {
		return err
	}
	var running int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rooms_turns WHERE room_id = ? AND handle = ? AND status = 'running'`, room.ID, in.Seat).Scan(&running); err != nil {
		return err
	}
	if running > 0 {
		return conflict("@"+in.Seat+" already has a turn running in the room", "")
	}
	if mem, ok, err := loadMember(ctx, tx, room.ID, in.Seat); err != nil {
		return err
	} else if !ok || !mem.active() {
		return conflict("@"+in.Seat+" is not in the room", "add it first")
	}
	q, err := queueTurn(ctx, tx, now, fx, queueIn{Room: room.ID, Seat: in.Seat, Trigger: cockpitapi.TurnTriggerOwner, ByOwner: true})
	switch {
	case err != nil:
		return err
	case q.Outcome == mentionPaused:
		return conflict("the room is paused", "resume it first")
	case q.Outcome != mentionQueue:
		return conflict(q.Note, "")
	}
	fx.woke(in.Seat, q.Wake == cockpitapi.WakeKindT3)
	fx.room(room.ID)
	resp.Room, resp.TurnID = room.ID, q.TurnID
	return nil
}

// applyPause is the action pause: on pauses the room (it records messages and starts no
// turn; its queued turns are cancelled, a running one goes on), off resumes it (nothing
// starts). Pausing ends the room's discussion (contract 1.8). A room that is in the
// state asked for answers 2xx; a closed room is 409.
func applyPause(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	room, err := roomFor(ctx, tx, now, fx, in.Room, true)
	if err != nil {
		return err
	}
	resp.Room = room.ID
	want := cockpitapi.RoomStatusOpen
	if *in.On {
		want = cockpitapi.RoomStatusPaused
	}
	if room.Status == want {
		return nil
	}
	fx.room(room.ID)
	if want == cockpitapi.RoomStatusPaused && discussionOn(room.Disc, now) {
		// Pausing ends the discussion; resuming starts none.
		if err := endDiscussion(ctx, tx, now, fx, room.ID, cockpitapi.DiscussionEndedPaused); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_rooms SET status = ? WHERE id = ?`, want, room.ID); err != nil {
		return err
	}
	if want == cockpitapi.RoomStatusPaused {
		return cancelQueued(ctx, tx, now, fx, room.ID, "", "the room is paused")
	}
	return nil
}

// applyClose is the action close: the room is closed for good and takes nothing more.
// Its queued turns are cancelled and its running ones end (a seat cannot post to a
// closed room), as replied or silent by what the seat posted since they started; the transcript and the latest brief stay readable
// (until retention, when the operator set it, deletes the closed room: retention.go). Its
// pending and open invites are revoked, and its discussion ends with no line of its
// own (contract 1.8). A closed room answers 2xx.
func applyClose(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	room, err := roomFor(ctx, tx, now, fx, in.Room, false)
	if err != nil {
		return err
	}
	resp.Room = room.ID
	if room.Status == cockpitapi.RoomStatusClosed {
		return nil
	}
	fx.room(room.ID)
	if discussionOn(room.Disc, now) {
		// Closing ends the discussion, with no line of its own.
		if err := endDiscussion(ctx, tx, now, fx, room.ID, cockpitapi.DiscussionEndedClosed); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_rooms SET status = 'closed', closed_at = ? WHERE id = ?`, stamp(now), room.ID); err != nil {
		return err
	}
	if err := revokeRoomInvites(ctx, tx, room.ID); err != nil {
		return err
	}
	turns, err := loadTurns(ctx, tx, qLiveByRoom, room.ID)
	if err != nil {
		return err
	}
	for _, t := range turns {
		ev := evCancel
		if t.Status == cockpitapi.TurnRunning {
			ev = evDoneOK
		}
		if _, err := moveTurn(ctx, tx, now, fx, t, ev, turnFacts{Wake: t.Wake}, "the room was closed"); err != nil {
			return err
		}
	}
	return nil
}

// applyMute is the action mute: a muted seat gets no turn and cannot post, and muting
// cancels its queued turn in the room (a running one goes on: the seat can still pass).
// Muting the lead sends its open asks to the owner. A seat already in the state asked
// for answers 2xx.
func applyMute(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	room, err := roomFor(ctx, tx, now, fx, in.Room, true)
	if err != nil {
		return err
	}
	if _, err := seatOf(ctx, tx, in.Seat); err != nil {
		return err
	}
	resp.Room = room.ID
	mem, ok, err := loadMember(ctx, tx, room.ID, in.Seat)
	switch {
	case err != nil:
		return err
	case !ok:
		return notFound("member", "the seat is not a member of this room")
	case mem.Muted == *in.On:
		return nil
	}
	fx.room(room.ID)
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_members SET muted = ? WHERE room_id = ? AND handle = ?`, *in.On, room.ID, in.Seat); err != nil {
		return err
	}
	if *in.On {
		if err := settleAsks(ctx, tx, now, room.ID); err != nil { // a muted lead's asks go to the owner
			return err
		}
		return cancelQueued(ctx, tx, now, fx, room.ID, in.Seat, "the seat is muted")
	}
	return nil
}

// applySetBudget is the action set_budget: it sets the room's turn budget and resets the
// turns used and the budget refusal. The same budget again answers 2xx.
func applySetBudget(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	room, err := roomFor(ctx, tx, now, fx, in.Room, true)
	if err != nil {
		return err
	}
	resp.Room = room.ID
	fx.room(room.ID)
	_, err = tx.ExecContext(ctx, `UPDATE rooms_rooms SET turn_budget = ?, turns_used = 0, budget_blocked_seat = '' WHERE id = ?`, *in.Budget, room.ID)
	return err
}

// ---- delete_seat, dismiss ---------------------------------------------------------------

// applyDeleteSeat is the action delete_seat: the seat and its memberships go; its messages,
// turns, pins, reactions and the history of its requests stay, they hold the handle as
// text; the pending requests to make a room that proposed it no longer do. 409 while the seat has a
// turn running; its queued turns are cancelled. What waited on the owner for the seat (its
// open asks and the asks they forward or that forward them, its failed turns, a budget
// refusal, its pending requests) is cleared, so that a room does not wait on a seat that
// is gone. A room it led has no lead, and the asks to it go to the owner. The invites it
// asked for that are pending or open are revoked. A deleted seat is 404 on a repeat.
func applyDeleteSeat(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	seat, err := seatOf(ctx, tx, in.Seat)
	if err != nil {
		return err
	}
	if err := expireTurns(ctx, tx, now, fx, scope{handle: seat.Handle}); err != nil {
		return err
	}
	turns, err := loadTurns(ctx, tx, qLiveBySeat, seat.Handle)
	if err != nil {
		return err
	}
	for _, t := range turns {
		if t.Status == cockpitapi.TurnRunning {
			return conflict("the seat has a turn running", "wait for it to end")
		}
	}
	for _, t := range turns {
		if _, err := moveTurn(ctx, tx, now, fx, t, evCancel, turnFacts{}, "the seat was deleted"); err != nil {
			return err
		}
	}
	rooms, err := roomsOfSeat(ctx, tx, seat.Handle)
	if err != nil {
		return err
	}
	for _, id := range rooms {
		fx.room(id)
	}
	if err := stripFromCreateRequests(ctx, tx, seat.Handle); err != nil {
		return err
	}
	// The seat's asks end. Its forwards end alone: the asks they pass on become the
	// owner's (rule C). Its other asks end with their forwards.
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_asks SET state = 'dismissed' WHERE handle = ? AND forward <> 0 AND state = 'open'`, seat.Handle); err != nil {
		return err
	}
	for _, id := range rooms {
		seqs, err := askSeqs(ctx, tx, `room_id = ? AND handle = ? AND state = 'open'`, id, seat.Handle)
		if err != nil {
			return err
		}
		if _, err := endAsks(ctx, tx, id, seqs, cockpitapi.AskDismissed); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_rooms SET lead = '' WHERE lead = ?`, seat.Handle); err != nil {
		return err
	}
	for _, id := range rooms {
		if err := settleAsks(ctx, tx, now, id); err != nil {
			return err
		}
	}
	for _, q := range []string{
		`UPDATE rooms_turns SET dismissed = 1 WHERE handle = ? AND status = 'failed' AND dismissed = 0`,
		`UPDATE rooms_invites SET status = 'revoked' WHERE asked_by = ? AND status IN ('pending', 'open')`,
		`UPDATE rooms_rooms SET budget_blocked_seat = '' WHERE budget_blocked_seat = ?`,
		`DELETE FROM rooms_members WHERE handle = ?`,
		`DELETE FROM rooms_seats WHERE handle = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, seat.Handle); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_requests SET status = 'denied', reason = 'the seat was deleted', decided_at = ? WHERE handle = ? AND status = 'pending'`,
		stamp(now), seat.Handle); err != nil {
		return err
	}
	fx.seatOnly = true
	return nil
}

// stripFromCreateRequests takes the handle out of the members of the pending requests to
// make a room, so that a later seat with the handle is never a member through them.
func stripFromCreateRequests(ctx context.Context, tx *sql.Tx, handle string) error {
	rows, err := tx.QueryContext(ctx, `SELECT n, members FROM rooms_requests WHERE status = 'pending' AND kind = 'create' AND ',' || members || ',' LIKE ?`, "%,"+handle+",%")
	if err != nil {
		return err
	}
	type edit struct {
		n       int64
		members string
	}
	var edits []edit
	for rows.Next() {
		var e edit
		if err := rows.Scan(&e.n, &e.members); err != nil {
			_ = rows.Close()
			return err
		}
		edits = append(edits, e)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, e := range edits {
		kept := slices.DeleteFunc(strings.Split(e.members, ","), func(m string) bool { return m == handle })
		if _, err := tx.ExecContext(ctx, `UPDATE rooms_requests SET members = ? WHERE n = ?`, strings.Join(kept, ","), e.n); err != nil {
			return err
		}
	}
	return nil
}

// roomsOfSeat is the rooms that hold something of the seat: its memberships, its asks, a
// budget refusal for it and its failed turns that wait on the owner.
func roomsOfSeat(ctx context.Context, q queryer, handle string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT room_id FROM rooms_members WHERE handle = ? UNION SELECT room_id FROM rooms_asks WHERE handle = ?
		UNION SELECT id FROM rooms_rooms WHERE budget_blocked_seat = ?
		UNION SELECT room_id FROM rooms_turns WHERE handle = ? AND status = 'failed' AND dismissed = 0`, handle, handle, handle, handle)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// applyDismiss is the action dismiss: an open ask to the owner (seq) becomes dismissed, or
// a failed turn (turn_id) no longer waits on the owner. One that is dismissed already
// answers 2xx; an ask that was answered, or a turn that did not fail, is 409.
func applyDismiss(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	room, err := roomFor(ctx, tx, now, fx, in.Room, false)
	if err != nil {
		return err
	}
	resp.Room = room.ID
	if in.TurnID != 0 {
		t, err := loadTurn(ctx, tx, in.TurnID)
		switch {
		case err != nil:
			return err
		case t.Room != room.ID:
			return notFound("turn", "")
		case t.Dismissed:
			return nil
		case t.Status != cockpitapi.TurnFailed:
			return conflict("only a failed turn waits on the owner", "")
		}
		fx.room(room.ID)
		return dismissTurn(ctx, tx, t.ID)
	}
	var state string
	err = tx.QueryRowContext(ctx, `SELECT state FROM rooms_asks WHERE room_id = ? AND seq = ?`, room.ID, in.Seq).Scan(&state)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return notFound("ask", "an ask is a seat's message that mentions @owner")
	case err != nil:
		return err
	case state == "dismissed":
		return nil
	case state != "open":
		return conflict("the ask was answered already", "")
	}
	fx.room(room.ID)
	_, err = endAsks(ctx, tx, room.ID, []int{in.Seq}, cockpitapi.AskDismissed)
	return err
}
