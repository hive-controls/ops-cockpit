package bus

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// columns is the select list scanMessage reads, in order.
const columns = `seq, id, from_project, to_project, from_session, machine_id, kind, subject, body,
	created_at, COALESCE(read_at, ''), status, to_agent, from_agent, claimed_by,
	COALESCE(claimed_at, ''), COALESCE(lease_until, ''), COALESCE(completed_at, ''), attempts, last_error,
	claimed_machine`

type scanner interface{ Scan(dest ...any) error }

func scanMessage(r scanner) (message, error) {
	var m message
	err := r.Scan(&m.Seq, &m.ID, &m.FromProject, &m.ToProject, &m.FromSession, &m.MachineID, &m.Kind, &m.Subject, &m.Body,
		&m.CreatedAt, &m.ReadAt, &m.Status, &m.ToAgent, &m.FromAgent, &m.ClaimedBy,
		&m.ClaimedAt, &m.LeaseUntil, &m.CompletedAt, &m.Attempts, &m.LastError,
		&m.ClaimedMachine)
	return m, err
}

// load reads one message inside tx; a missing id is a 404 refusal.
func load(ctx context.Context, tx *sql.Tx, id string) (message, error) {
	m, err := scanMessage(tx.QueryRowContext(ctx, `SELECT `+columns+` FROM bus_messages WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return message{}, refuse(http.StatusNotFound, "no such message", "list messages to find its id")
	}
	return m, err
}

// sendResult is what a send did.
type sendResult struct {
	stored     []string // ids newly stored, in order
	duplicates int      // messages already stored with the same content
}

// send stores the messages in one transaction: every message or none. A
// message whose id is stored already with the same content is a duplicate
// (counted, never rewritten: its status, claim and read time are untouched);
// one whose id is stored with different content is a 409 naming its index
// and nothing is stored.
func send(ctx context.Context, tx *sql.Tx, items []sendItem, now time.Time) (sendResult, error) {
	var res sendResult
	received := stamp(now)
	for i, it := range items {
		m := it.msg
		r, err := tx.ExecContext(ctx, `
			INSERT INTO bus_messages (id, from_project, to_project, from_session, machine_id, kind, subject, body,
				created_at, received_at, status, to_agent, from_agent)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'unread', ?, ?)
			ON CONFLICT (id) DO NOTHING`,
			m.ID, m.FromProject, m.ToProject, m.FromSession, m.MachineID, m.Kind, m.Subject, m.Body,
			m.CreatedAt, received, m.ToAgent, m.FromAgent)
		if err != nil {
			return sendResult{}, err
		}
		if n, _ := r.RowsAffected(); n == 1 {
			res.stored = append(res.stored, m.ID)
			continue
		}
		stored, err := load(ctx, tx, m.ID)
		if err != nil {
			return sendResult{}, err
		}
		if !sameContent(stored, it) {
			return sendResult{}, refuse(http.StatusConflict,
				fmt.Sprintf("messages[%d]: a different message with this id is already stored", i),
				"a message id names one message; send a changed message under a new id. Nothing in this request was stored")
		}
		res.duplicates++
	}
	return res, nil
}

// claimOutcome is the answer to a claim.
type claimOutcome struct {
	claimed   bool
	status    string
	claimedBy string
}

// claim moves unread to in_progress for agent in one compare-and-swap and
// records machine, the caller's bound machine ("" for none), as the claiming
// machine. A message that is not unread is a lost race, not an error. A
// message addressed to another agent is a 409: the claimant could never win
// it, and "claimed: 0" would name a claimant that does not exist.
func claim(ctx context.Context, tx *sql.Tx, id, agent, machine string, lease time.Duration, now time.Time) (claimOutcome, error) {
	m, err := load(ctx, tx, id)
	if err != nil {
		return claimOutcome{}, err
	}
	if m.ToAgent != "" && m.ToAgent != agent {
		return claimOutcome{}, refuse(http.StatusConflict, "this message is addressed to another agent",
			"only the agent it is addressed to, or any agent for an unaddressed message, may claim it")
	}
	r, err := tx.ExecContext(ctx, `
		UPDATE bus_messages
		SET status = 'in_progress', claimed_by = ?, claimed_at = ?, lease_until = ?, claimed_machine = ?
		WHERE id = ? AND status = 'unread' AND (to_agent = '' OR to_agent = ?)`,
		agent, stamp(now), stamp(now.Add(lease)), machine, id, agent)
	if err != nil {
		return claimOutcome{}, err
	}
	if n, _ := r.RowsAffected(); n == 1 {
		return claimOutcome{claimed: true, status: statusInProgress, claimedBy: agent}, nil
	}
	return claimOutcome{status: m.Status, claimedBy: m.ClaimedBy}, nil
}

// completeOutcome is what complete did.
type completeOutcome struct {
	changed bool
	status  string
}

// complete records outcome ("done" or "failed") for agent, who must be the
// claimant, calling from machine, the caller's bound machine ("" for none).
// See the state table and "Claiming machine" in the package comment.
func complete(ctx context.Context, tx *sql.Tx, id, agent, machine, outcome, note string, now time.Time) (completeOutcome, error) {
	m, err := load(ctx, tx, id)
	if err != nil {
		return completeOutcome{}, err
	}
	switch m.Status {
	case statusDone, statusFailed:
		if !isClaimant(m, agent, machine) {
			return completeOutcome{}, notClaimant(m, agent)
		}
		if m.Status != outcome {
			return completeOutcome{}, refuse(http.StatusConflict, "the message is already "+m.Status,
				"a finished message is final; release it to return it to unread")
		}
		return completeOutcome{status: m.Status}, nil // the same completion again
	case statusInProgress:
		if !isClaimant(m, agent, machine) {
			return completeOutcome{}, notClaimant(m, agent)
		}
	case statusUnread:
		// Completed without a claim: the kit's outbox does this for a message
		// finished locally. Only a message nobody has ever claimed may be
		// finished that way; one that went through a claim and was released
		// (attempts > 0) has been reopened, and a caller whose claim ended
		// must claim it again, so a stale claimant cannot complete it.
		if m.Attempts > 0 {
			return completeOutcome{}, refuse(http.StatusConflict, "the message was released and is unread again",
				"claim it before completing it; a claim that ended cannot complete it")
		}
	}
	lastError := m.LastError
	if outcome == statusFailed {
		lastError = note
	}
	// The machine that finished it: the caller's, or the one that claimed it
	// when the caller is bound to none.
	finisher := m.ClaimedMachine
	if machine != "" {
		finisher = machine
	}
	stampNow := stamp(now)
	if _, err := tx.ExecContext(ctx, `
		UPDATE bus_messages
		SET status = ?, claimed_by = ?, completed_at = ?, read_at = COALESCE(read_at, ?), last_error = ?, claimed_machine = ?
		WHERE id = ?`, outcome, agent, stampNow, stampNow, lastError, finisher, id); err != nil {
		return completeOutcome{}, err
	}
	return completeOutcome{changed: true, status: outcome}, nil
}

// sameMachine reports whether machine, the caller's bound machine, may act
// on a claim or completion recorded for m.ClaimedMachine: always when either
// is "" (a caller bound to no machine, or a claim made by one or before the
// column existed), otherwise only when they are equal.
func sameMachine(m message, machine string) bool {
	return machine == "" || m.ClaimedMachine == "" || m.ClaimedMachine == machine
}

// isClaimant reports whether agent, calling from machine, holds m's claim or
// finished it.
func isClaimant(m message, agent, machine string) bool {
	return m.ClaimedBy == agent && sameMachine(m, machine)
}

// claimantText names the holder of m's claim for a refusal's hint: the agent,
// and "on another machine" when the caller named that agent from a machine
// other than the claiming one. The other machine's id is not given.
func claimantText(m message, agent string) string {
	if m.ClaimedBy == agent {
		return fmt.Sprintf("%q on another machine", m.ClaimedBy)
	}
	return fmt.Sprintf("%q", m.ClaimedBy)
}

func notClaimant(m message, agent string) *refusal {
	return refuse(http.StatusConflict, "the caller is not the message's claimant",
		"claimed by "+claimantText(m, agent)+"; only the claimant completes a message")
}

// notReleasable is the refusal of a release of a live claim by another agent
// or another machine.
func notReleasable(m message, agent string) *refusal {
	return refuse(http.StatusConflict, "the caller is not the message's claimant",
		fmt.Sprintf("claimed by %s until %s; only the claimant releases a claim before its lease has passed", claimantText(m, agent), m.LeaseUntil))
}

// notReplayable is the refusal of a release of a finished message from a
// machine other than the one that finished it.
func notReplayable(m message) *refusal {
	return refuse(http.StatusConflict, "the caller is not the message's claimant",
		fmt.Sprintf("finished by %q on another machine; only that machine releases a finished message", m.ClaimedBy))
}

// release returns a message to unread. It is allowed to the claimant, to any
// caller once the lease has passed (a stale claim), and for a finished
// message to any caller of the machine that finished it (replaying it); see
// "Claiming machine" in the package comment for machine, the caller's bound
// machine. A message already unread is a no-op: there is nothing to release,
// and a retry must not count as another failed attempt.
func release(ctx context.Context, tx *sql.Tx, id, agent, machine string, now time.Time) (changed bool, err error) {
	m, err := load(ctx, tx, id)
	if err != nil {
		return false, err
	}
	switch m.Status {
	case statusUnread:
		return false, nil
	case statusInProgress:
		stale := false
		if t, ok := parseTime(m.LeaseUntil); ok {
			stale = t.Before(now)
		}
		if !isClaimant(m, agent, machine) && !stale {
			return false, notReleasable(m, agent)
		}
	case statusDone, statusFailed:
		if !sameMachine(m, machine) {
			return false, notReplayable(m)
		}
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE bus_messages
		SET status = 'unread', claimed_by = '', claimed_at = NULL, lease_until = NULL,
		    completed_at = NULL, read_at = NULL, attempts = attempts + 1, claimed_machine = ''
		WHERE id = ?`, id)
	return err == nil, err
}

// markRead sets read_at on every id, once: ids already read keep their
// time. An unknown id is a 404 and nothing is marked. changed lists the ids
// that were unread.
func markRead(ctx context.Context, tx *sql.Tx, ids []string, now time.Time) (changed []string, err error) {
	for _, id := range ids {
		m, err := load(ctx, tx, id)
		if err != nil {
			var ref *refusal
			if errors.As(err, &ref) {
				return nil, refuse(http.StatusNotFound, "no such message: "+id, "list messages to find its id")
			}
			return nil, err
		}
		if m.ReadAt != "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE bus_messages SET read_at = ? WHERE id = ? AND read_at IS NULL`, stamp(now), id); err != nil {
			return nil, err
		}
		changed = append(changed, id)
	}
	return changed, nil
}
