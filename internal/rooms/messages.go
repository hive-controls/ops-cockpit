package rooms

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// msgRow is one stored message.
type msgRow struct {
	Seq                               int
	Kind, Author, Doing, Mentions, At string
	TurnID                            int64
	Body                              string
}

const msgCols = `seq, author_kind, author_handle, doing, mentions, COALESCE(turn_id, 0), created_at, body`

// scanMsg scans msgCols.
func scanMsg(r scanner) (msgRow, error) {
	var m msgRow
	err := r.Scan(&m.Seq, &m.Kind, &m.Author, &m.Doing, &m.Mentions, &m.TurnID, &m.At, &m.Body)
	return m, err
}

// loadMessages runs a query that selects msgCols and returns its rows.
func loadMessages(ctx context.Context, q queryer, query string, args ...any) ([]msgRow, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []msgRow
	for rows.Next() {
		m, err := scanMsg(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// records turns stored messages (in seq order) into wire records with their ask
// state and reaction counts. headersOnly leaves the body out. An open ask to the
// lead reads as the owner's once it no longer waits with the lead (withLead at
// now, contract 1.7 rule A), unless it has an open forward.
func records(ctx context.Context, q queryer, now time.Time, room string, msgs []msgRow, headersOnly bool) ([]cockpitapi.RoomMessageRecord, error) {
	if len(msgs) == 0 {
		return nil, nil
	}
	lo, hi := msgs[0].Seq, msgs[len(msgs)-1].Seq
	type ask struct {
		state, to string
		forward   int
	}
	asks := map[int]ask{}
	rows, err := q.QueryContext(ctx, `SELECT a.seq, a.state,
		CASE WHEN a.state = 'open' AND a.ask_to <> '' AND NOT `+forwarded+` AND NOT `+withLead+` THEN '' ELSE a.ask_to END,
		a.forward FROM rooms_asks a WHERE a.room_id = @room AND a.seq BETWEEN @lo AND @hi`,
		append(leadArgs(now), sql.Named("room", room), sql.Named("lo", lo), sql.Named("hi", hi))...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var seq int
		var a ask
		if err := rows.Scan(&seq, &a.state, &a.to, &a.forward); err != nil {
			_ = rows.Close()
			return nil, err
		}
		asks[seq] = a
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	type votes struct{ up, down int }
	counts := map[int]votes{}
	rows, err = q.QueryContext(ctx, `SELECT seq, value, COUNT(*) FROM rooms_reactions WHERE room_id = ? AND seq BETWEEN ? AND ? GROUP BY seq, value`, room, lo, hi)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var seq, n int
		var v string
		if err := rows.Scan(&seq, &v, &n); err != nil {
			_ = rows.Close()
			return nil, err
		}
		c := counts[seq]
		if v == "up" {
			c.up = n
		} else {
			c.down = n
		}
		counts[seq] = c
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	out := make([]cockpitapi.RoomMessageRecord, len(msgs))
	for i, m := range msgs {
		rec := cockpitapi.RoomMessageRecord{Seq: m.Seq, Author: m.Author, Doing: m.Doing, At: m.At, Kind: m.Kind,
			Ask: asks[m.Seq].state, AskTo: asks[m.Seq].to, Forward: asks[m.Seq].forward, TurnID: m.TurnID, Up: counts[m.Seq].up, Down: counts[m.Seq].down}
		if m.Mentions != "" {
			rec.Mentions = strings.Split(m.Mentions, ",")
		}
		if !headersOnly {
			rec.Body = m.Body
		}
		out[i] = rec
	}
	return out, nil
}

// sameSend reports whether a stored message is the one a retry of a send or a post
// repeats: the same author and the same content.
func (m msgRow) sameSend(kind, author, body, doing string) bool {
	return m.Kind == kind && m.Author == author && m.Body == body && m.Doing == doing
}

// findByClientID returns the message of a room that a client id names, if any.
func findByClientID(ctx context.Context, q queryer, room, id string) (msgRow, bool, error) {
	ms, err := loadMessages(ctx, q, `SELECT `+msgCols+` FROM rooms_messages WHERE room_id = ? AND client_id = ?`, room, id)
	if err != nil || len(ms) == 0 {
		return msgRow{}, false, err
	}
	return ms[0], true, nil
}

// ---- mentions of a message ---------------------------------------------------

// mentionPlan is what a message addresses: Stored are the handles recorded on
// the message ("owner" and the room's seats), Targets those of them that are
// seats other than the author, in order, and Unknown the names that are no seat
// of the room (said in the reply's notes, never stored). All is true when the text
// mentions cockpitapi.AllMention or HereMention (contract 1.8, rooms.all), which
// are neither stored nor unknown; AllWord is the word the text used (AllMention
// when it has both, else HereMention). AliasOf maps an unknown name that is a seat's
// alias to that seat's handle (contract 1.8, rooms.alias), for the first
// maxUnknownNotes unknown names (the ones a note is written for).
type mentionPlan struct {
	Stored, Targets, Unknown []string
	All                      bool
	AllWord                  string
	AliasOf                  map[string]string
}

// unknownNote is the note of a mentioned name that is no seat of the room; for a
// seat's alias it names that seat, since only the handle is a mention name.
func (p mentionPlan) unknownNote(name string) string {
	if h := p.AliasOf[name]; h != "" {
		return "no seat @" + name + " in this room: " + name + " is the shown name of @" + h + ", mention it as @" + h
	}
	return "no seat @" + name + " in this room"
}

// allNote is the note of a seat's post that mentions @all or @here: it starts no
// turn by it (contract 1.8, rooms.all).
const allNote = "@all and @here wake every member only in a message from the owner: yours woke no one by it"

// planMentions reads the mentions of a text for a message of author in a room: one
// query for the room's seats, however many names the text holds.
func planMentions(ctx context.Context, q queryer, room, author, text string) (mentionPlan, error) {
	var p mentionPlan
	names := parseMentions(text)
	if len(names) == 0 {
		return p, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT handle FROM rooms_members WHERE room_id = ?`, room)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	members := map[string]bool{}
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return p, err
		}
		members[h] = true
	}
	if err := rows.Err(); err != nil {
		return p, err
	}
	for _, h := range names {
		switch {
		case h == author:
		case h == cockpitapi.OwnerMention:
			p.Stored = append(p.Stored, h)
		case h == cockpitapi.AllMention || h == cockpitapi.HereMention:
			p.All = true
			if p.AllWord != cockpitapi.AllMention {
				p.AllWord = h
			}
		case members[h]:
			p.Stored = append(p.Stored, h)
			p.Targets = append(p.Targets, h)
		default:
			p.Unknown = append(p.Unknown, h)
		}
	}
	if len(p.Unknown) == 0 {
		return p, nil
	}
	look := p.Unknown[:min(len(p.Unknown), maxUnknownNotes)]
	args := make([]any, 0, len(look))
	for _, u := range look {
		args = append(args, u)
	}
	arows, err := q.QueryContext(ctx, `SELECT alias, handle FROM rooms_seats WHERE alias IN (`+marks(len(look))+`)`, args...)
	if err != nil {
		return p, err
	}
	defer arows.Close()
	for arows.Next() {
		var alias, handle string
		if err := arows.Scan(&alias, &handle); err != nil {
			return p, err
		}
		if p.AliasOf == nil {
			p.AliasOf = map[string]string{}
		}
		p.AliasOf[alias] = handle
	}
	return p, arows.Err()
}

// maxUnknownNotes bounds the notes about names that are no seat of the room.
const maxUnknownNotes = 8

// mentionResult is what the mentions of a message did.
type mentionResult struct {
	Started []string // seats a turn was queued for
	Notes   []string // one per mention that did not start a turn, and a bounded few for unknown names
}

// startTurns runs queueTurn for each target of a message, at most
// cockpitapi.RoomMaxMentions of them; the rest are ignored and a system line
// says so. A seat whose turn was queued is reported in fx, to wake its waiter or
// its relay. A seat's mention turn is free while the room's discussion is active
// (contract 1.8: queueTurn decides it turn by turn).
func startTurns(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, room string, plan mentionPlan, seq int, byOwner bool) (mentionResult, error) {
	var res mentionResult
	for i, u := range plan.Unknown {
		if i == maxUnknownNotes {
			res.Notes = append(res.Notes, fmt.Sprintf("and %d more names are no seat of this room", len(plan.Unknown)-i))
			break
		}
		res.Notes = append(res.Notes, plan.unknownNote(u))
	}
	if plan.All && !byOwner {
		res.Notes = append(res.Notes, allNote)
	}
	for i, h := range plan.Targets {
		if i >= cockpitapi.RoomMaxMentions {
			line := fmt.Sprintf("Only the first %d mentions start turns; %d ignored", cockpitapi.RoomMaxMentions, len(plan.Targets)-i)
			if _, err := systemLine(ctx, tx, now, room, line, 0); err != nil {
				return res, err
			}
			res.Notes = append(res.Notes, line)
			break
		}
		q, err := queueTurn(ctx, tx, now, fx, queueIn{Room: room, Seat: h, Trigger: cockpitapi.TurnTriggerMention, TriggerSeq: seq, ByOwner: byOwner, Free: !byOwner})
		if err != nil {
			return res, err
		}
		switch q.Outcome {
		case mentionQueue:
			res.Started = append(res.Started, h)
			fx.woke(h, q.Wake == cockpitapi.WakeKindT3)
		case mentionPaused:
		default:
			res.Notes = append(res.Notes, q.Note)
		}
	}
	return res, nil
}
