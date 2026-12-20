package rooms

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Timed discussions (contract 1.8, rooms.discussion; cockpitapi/rooms_discussion.go
// is the rule text). A discussion lifts the turn budget only while a person is
// there: a person starts it from a browser session, and it ends by itself at its
// time, when the owner has written nothing from a browser session for
// RoomDiscussionAwayMinutes, or at RoomMaxDiscussionTurns turns. While it is
// active every message gives every other member a turn (discussionTurns), and
// those turns, a seat's mention turns and the lead's turn for a seat's ask spend no
// budget and count once in the discussion's turns (queueTurn).
//
// When it is active is one pure rule (rules.go: discussionState). An end by time or
// by absence needs no timer: a read derives it, and the next write that touches the
// room stores it with its line before that write's own rules apply. That write
// passes through expireTurns, which every write into a room already calls first
// (settleDiscussions); a relay claim, which reads the lapse of its machine's turns
// itself, calls settleDiscussions too. A plain discussion turn still queued when
// the discussion ends is cancelled (endDiscussion), and lapse reports one that a
// derived end has cancelled, so a GET, a held wait, a relay claim and a poll
// seat's read all see it ended.

// discussionAway is how long a discussion stays on with no word from the owner.
const discussionAway = cockpitapi.RoomDiscussionAwayMinutes * time.Minute

// whyEnded is the words of each end of a discussion in its line. An end by closing
// the room writes no line (the close is its only record).
var whyEnded = map[string]string{
	cockpitapi.DiscussionEndedTime:   "its time is up",
	cockpitapi.DiscussionEndedAway:   fmt.Sprintf("no word from the owner in the browser for %d minutes", cockpitapi.RoomDiscussionAwayMinutes),
	cockpitapi.DiscussionEndedTurns:  fmt.Sprintf("it reached %d turns", cockpitapi.RoomMaxDiscussionTurns),
	cockpitapi.DiscussionEndedOff:    "the owner turned it off",
	cockpitapi.DiscussionEndedPaused: "the room was paused",
}

// endLine is the line an end writes: why, and how many seat turns are left of the
// room's budget (the count is where the budget rules left it; an end adds none).
func endLine(reason string, budget, used int) string {
	return fmt.Sprintf("Discussion ended: %s. Seat turns left of the budget: %d of %d.", whyEnded[reason], max(0, budget-used), budget)
}

// startLine is the line of a start: the end time and the limits.
func startLine(until time.Time) string {
	return fmt.Sprintf("Discussion on until %s: every message reaches every seat, and a seat replies only when it adds something new. "+
		"It ends then, at %d turns, or after %d minutes without a word from the owner in the browser.",
		stamp(until), cockpitapi.RoomMaxDiscussionTurns, cockpitapi.RoomDiscussionAwayMinutes)
}

// changeLine is the line of an extension or a shortening: the new end time.
func changeLine(until, was time.Time, used int) string {
	verb := "extended"
	if until.Before(was) {
		verb = "shortened"
	}
	return fmt.Sprintf("Discussion %s: it now ends at %s (%d of %d turns used).", verb, stamp(until), used, cockpitapi.RoomMaxDiscussionTurns)
}

// discussionPrompt is the wake text of a plain discussion turn: the room, the end
// time, and that a reply is wanted only when it adds something new. Like every
// wake text it carries only names the server made.
func discussionPrompt(room, handle, until string) string {
	return "You were woken in the room \"" + room + "\" as @" + handle + " for a discussion, which is on until " + until +
		". Read the room. Reply there only if you add something new; otherwise pass."
}

// ---- storing ends ---------------------------------------------------------------

// settleDiscussions stores the derived end (by time or by absence) of the
// discussion of room (when it is not "") and of the room of each turn in turns.
func settleDiscussions(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, room string, turns []turnRow) error {
	seen := map[string]bool{}
	if room != "" {
		seen[room] = true
		var d discRow
		err := tx.QueryRowContext(ctx, `SELECT `+discCols+` FROM rooms_rooms WHERE id = ?`, room).Scan(d.dests()...)
		switch {
		case errors.Is(err, sql.ErrNoRows): // no such room: the caller answers for it
		case err != nil:
			return err
		default:
			if err := settleDiscussion(ctx, tx, now, fx, room, d); err != nil {
				return err
			}
		}
	}
	for _, t := range turns {
		if !seen[t.Room] {
			seen[t.Room] = true
			if err := settleDiscussion(ctx, tx, now, fx, t.Room, t.RoomDisc); err != nil {
				return err
			}
		}
	}
	return nil
}

// settleDiscussion stores the end of a discussion that is no longer active at now
// and has no stored end yet, at the moment it ended.
func settleDiscussion(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, room string, d discRow) error {
	if d.Until == "" || d.Ended != "" {
		return nil
	}
	if active, reason, at := discussionState(d, now); !active {
		return endDiscussion(ctx, tx, at, fx, room, reason)
	}
	return nil
}

// endDiscussion stores that the room's discussion ended at at for reason, cancels
// its plain discussion turns that are still queued, and writes the end's line
// (none for an end by closing the room). A discussion that already ended is left
// as it is.
func endDiscussion(ctx context.Context, tx *sql.Tx, at time.Time, fx *effects, room, reason string) error {
	res, err := tx.ExecContext(ctx, `UPDATE rooms_rooms SET discussion_ended = ?, discussion_ended_at = ?
		WHERE id = ? AND discussion_until IS NOT NULL AND discussion_ended = ''`, reason, stamp(at), room)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	fx.room(room)
	turns, err := loadTurns(ctx, tx, qLiveByRoom, room)
	if err != nil {
		return err
	}
	for _, t := range turns {
		if t.Disc && t.Status == cockpitapi.TurnQueued {
			if _, err := moveTurn(ctx, tx, at, fx, t, evCancel, turnFacts{}, reasonDiscussionEnded); err != nil {
				return err
			}
		}
	}
	if reason == cockpitapi.DiscussionEndedClosed {
		return nil
	}
	var budget, used int
	if err := tx.QueryRowContext(ctx, `SELECT turn_budget, turns_used FROM rooms_rooms WHERE id = ?`, room).Scan(&budget, &used); err != nil {
		return err
	}
	_, err = systemLine(ctx, tx, at, room, endLine(reason, budget, used), 0)
	return err
}

// countDiscussionTurn counts one turn the discussion made free; the turn that
// reaches RoomMaxDiscussionTurns ends it.
func countDiscussionTurn(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, room roomRow) error {
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_rooms SET discussion_turns = discussion_turns + 1 WHERE id = ?`, room.ID); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT discussion_turns FROM rooms_rooms WHERE id = ?`, room.ID).Scan(&n); err != nil {
		return err
	}
	if n >= cockpitapi.RoomMaxDiscussionTurns {
		return endDiscussion(ctx, tx, now, fx, room.ID, cockpitapi.DiscussionEndedTurns)
	}
	return nil
}

// ---- turns ------------------------------------------------------------------------

// discussionTurns queues the discussion turns of a message stored in the room (an
// owner's send or a seat's post, seq, by author: a seat's handle or
// cockpitapi.OwnerMention): while the discussion is active, one for every member
// that is not the author and has not left, in ascending handle order;
// decideMention passes over one that is muted or has no session, as for any
// mention, and such a member costs nothing. A member with a turn queued in the room keeps it (the
// message folds into it, counting nothing); one whose turn is running gets one.
// They write no line. The turn that reaches the ceiling ends the discussion, and no
// more are queued.
func discussionTurns(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, room, author string, seq int) error {
	var d discRow
	if err := tx.QueryRowContext(ctx, `SELECT `+discCols+` FROM rooms_rooms WHERE id = ?`, room).Scan(d.dests()...); err != nil {
		return err
	}
	if !discussionOn(d, now) {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT handle FROM rooms_members
		WHERE room_id = ? AND left_at IS NULL AND handle <> ? ORDER BY handle`, room, author)
	if err != nil {
		return err
	}
	var members []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			_ = rows.Close()
			return err
		}
		members = append(members, h)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, h := range members {
		q, err := queueTurn(ctx, tx, now, fx, queueIn{Room: room, Seat: h, Trigger: cockpitapi.TurnTriggerMention, TriggerSeq: seq, Discussion: true})
		if err != nil {
			return err
		}
		switch q.Outcome {
		case mentionNoDiscussion:
			return nil
		case mentionQueue:
			fx.woke(h, q.Wake == cockpitapi.WakeKindT3)
		}
	}
	return nil
}

// ownerWord moves the away limit of the room's active discussion: the owner wrote
// in the room from a browser session (a send), or started or extended it. AwayAt
// becomes the later of what it was and now plus RoomDiscussionAwayMinutes.
func ownerWord(ctx context.Context, tx *sql.Tx, now time.Time, room roomRow) error {
	if !discussionOn(room.Disc, now) {
		return nil
	}
	away := now.Add(discussionAway)
	if was := parseStamp(room.Disc.AwayAt); was.After(away) {
		away = was
	}
	_, err := tx.ExecContext(ctx, `UPDATE rooms_rooms SET discussion_away_at = ? WHERE id = ?`, stamp(away), room.ID)
	return err
}

// ---- the owner action discuss -----------------------------------------------------

// checkDiscuss is what discuss needs before the database: a room. Minutes is
// judged after the room exists, in the contract's order (applyDiscuss).
func checkDiscuss(in *cockpitapi.RoomOwnerRequest) *refusal {
	if in.Room == "" {
		return bad("room is required")
	}
	return nil
}

// applyDiscuss is the action discuss, with the checks in the contract's order
// after the tier (the router): a room that does not exist (404), minutes missing or
// out of 0 to RoomMaxDiscussionMinutes (400), a closed room (409), minutes above 0
// from anyone but a person signed in to the Cockpit (403), and minutes above 0 in a
// paused room (409). Then minutes above 0 starts a discussion or, with one active,
// moves its end to now plus minutes and keeps its turns; either is a word from the
// owner. Minutes 0 ends an active one, and is in effect with none. A start, an
// extension and an end each write one line.
func applyDiscuss(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, resp *cockpitapi.RoomOwnerResponse) error {
	room, err := roomFor(ctx, tx, now, fx, in.Room, false)
	if err != nil {
		return err
	}
	switch {
	case in.Minutes == nil:
		return bad("minutes is required: 1 to %d starts or extends the discussion, 0 ends it", cockpitapi.RoomMaxDiscussionMinutes)
	case *in.Minutes < 0 || *in.Minutes > cockpitapi.RoomMaxDiscussionMinutes:
		return bad("minutes must be 0 to %d", cockpitapi.RoomMaxDiscussionMinutes)
	case room.Status == cockpitapi.RoomStatusClosed:
		return closedRoom()
	}
	minutes := *in.Minutes
	if minutes > 0 && !byPerson(ctx) {
		return forbidden("a discussion starts in the browser",
			"sign in to the Cockpit and start or extend it there: every bearer token on the owner's machine can be read by its agents, so only a person's session shows that the owner is present")
	}
	if minutes > 0 && room.Status == cockpitapi.RoomStatusPaused {
		return conflict("the room is paused", "resume it first")
	}
	resp.Room = room.ID
	active := discussionOn(room.Disc, now)
	if minutes == 0 {
		if !active {
			return nil
		}
		return endDiscussion(ctx, tx, now, fx, room.ID, cockpitapi.DiscussionEndedOff)
	}
	fx.room(room.ID)
	until := now.Add(time.Duration(minutes) * time.Minute)
	if active {
		if err := ownerWord(ctx, tx, now, room); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE rooms_rooms SET discussion_until = ? WHERE id = ?`, stamp(until), room.ID); err != nil {
			return err
		}
		_, err := systemLine(ctx, tx, now, room.ID, changeLine(until, parseStamp(room.Disc.Until), room.Disc.Turns), 0)
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_rooms SET discussion_until = ?, discussion_away_at = ?, discussion_turns = 0,
		discussion_ended = '', discussion_ended_at = NULL WHERE id = ?`, stamp(until), stamp(now.Add(discussionAway)), room.ID); err != nil {
		return err
	}
	_, err = systemLine(ctx, tx, now, room.ID, startLine(until), 0)
	return err
}
