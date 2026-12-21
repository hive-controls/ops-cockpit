package bus

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// The import rule (ops-cockpit import, docs/reference.md "Import"): messages
// of an export file come in through the same checks as a send (checkMessage:
// the contract's bounds, the identifier rule, text without NUL) and the same
// insert as a send. What differs:
//
//   - The row names its machine: machine_id must be a valid machine id
//     (auth.ValidMachineID). No token binds it; the operator runs the import.
//   - Only an open message is imported: status must be unread or
//     in_progress, and it arrives unread, unclaimed and not read. The other
//     life-cycle fields of the row (read_at, claimed_by, claimed_at,
//     lease_until, completed_at, attempts, last_error) are not imported, as a
//     send ignores them. A done or failed row is rejected.
//   - An import never changes a stored message: an id that is stored with
//     the same content (sameContent) is unchanged, with other content it is
//     rejected as a conflict.
//   - created_at is the row's own, as for a send; received_at is the import's
//     time.
//   - No wake event is sent: an import is not news.
//
// A row that breaks a rule is rejected with a reason in fixed text and never
// shortened to fit; it never stops the other rows.

// errDryRun ends a dry run's transaction: the gate rolls it back.
var errDryRun = errors.New("bus import: dry run")

// Import imports messages, in one write transaction through db's write gate,
// at now (the server's clock), and returns one result per message, in order.
// Without apply it makes the same checks and writes, then rolls the
// transaction back, so the results say what an import would do and nothing
// is changed. An error means the transaction did not commit (or, in a dry
// run, did not finish) and the results are not valid.
func Import(ctx context.Context, db *store.DB, messages []cockpitapi.BusEnvelope, now time.Time, apply bool) ([]feature.ImportResult, error) {
	results := make([]feature.ImportResult, len(messages))
	items := make([]sendItem, len(messages))
	for i, e := range messages {
		it, reason := importItem(e, now)
		if reason != "" {
			results[i] = feature.ImportResult{Outcome: feature.ImportRejected, Reason: reason}
			continue
		}
		items[i] = it
	}
	err := db.Writes().Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for i := range messages {
			if results[i].Outcome == feature.ImportRejected {
				continue
			}
			res, err := importTx(ctx, tx, items[i], now)
			if err != nil {
				return err
			}
			results[i] = res
		}
		if !apply {
			return errDryRun
		}
		return nil
	})
	if err != nil && !(errors.Is(err, errDryRun) && !apply) {
		return nil, err
	}
	return results, nil
}

// notOpenReason is the rejection of a message that is not open.
const notOpenReason = "status must be unread or in_progress: only an open message is imported"

// importItem checks one row as a send is checked, and its machine_id and
// status. A non-empty reason is the rejection.
func importItem(e cockpitapi.BusEnvelope, now time.Time) (sendItem, string) {
	if !auth.ValidMachineID(e.MachineID) {
		return sendItem{}, "machine_id is missing or not valid: " + auth.MachineIDRule
	}
	if e.Status != statusUnread && e.Status != statusInProgress {
		return sendItem{}, notOpenReason
	}
	it, ref := checkMessage(e, e.MachineID, now)
	if ref != nil {
		return sendItem{}, ref.msg
	}
	return it, ""
}

// conflictReason is the rejection of a row whose id is stored with other
// content.
const conflictReason = "conflict: a message with this id is stored with other content, and an import never changes a stored message"

// importTx stores it as a new unread message unless its id is stored already.
func importTx(ctx context.Context, tx *sql.Tx, it sendItem, now time.Time) (feature.ImportResult, error) {
	m := it.msg
	r, err := tx.ExecContext(ctx, `
		INSERT INTO bus_messages (id, from_project, to_project, from_session, machine_id, kind, subject, body,
			created_at, received_at, status, to_agent, from_agent)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'unread', ?, ?)
		ON CONFLICT (id) DO NOTHING`,
		m.ID, m.FromProject, m.ToProject, m.FromSession, m.MachineID, m.Kind, m.Subject, m.Body,
		m.CreatedAt, stamp(now), m.ToAgent, m.FromAgent)
	if err != nil {
		return feature.ImportResult{}, err
	}
	if n, _ := r.RowsAffected(); n == 1 {
		return feature.ImportResult{Outcome: feature.ImportInserted}, nil
	}
	stored, err := load(ctx, tx, m.ID)
	if err != nil {
		return feature.ImportResult{}, err
	}
	if !sameContent(stored, it) {
		return feature.ImportResult{Outcome: feature.ImportRejected, Reason: conflictReason}, nil
	}
	return feature.ImportResult{Outcome: feature.ImportUnchanged}, nil
}

// Verify compares each message with the stored message of its id, field by
// field, reading only: the fields an import stores from the row (the
// sender's), not the life cycle, which may have moved on since. A row the
// import would reject, a missing message and every differing field are
// problems. created_at is compared only when the row has one.
func Verify(ctx context.Context, db *store.DB, messages []cockpitapi.BusEnvelope) ([]feature.VerifyResult, error) {
	out := make([]feature.VerifyResult, len(messages))
	for i, e := range messages {
		it, reason := importItem(e, time.Time{})
		if reason != "" {
			out[i].Problem = "the import rejects this row: " + reason
			continue
		}
		want := it.msg
		got, err := scanMessage(db.QueryRowContext(ctx, `SELECT `+columns+` FROM bus_messages WHERE id = ?`, want.ID))
		if errors.Is(err, sql.ErrNoRows) {
			out[i].Problem = "no stored message has this id"
			continue
		}
		if err != nil {
			return nil, err
		}
		var differ []string
		for _, f := range []struct {
			name      string
			got, want string
		}{
			{"from_project", got.FromProject, want.FromProject}, {"to_project", got.ToProject, want.ToProject},
			{"from_session", got.FromSession, want.FromSession}, {"machine_id", got.MachineID, want.MachineID},
			{"kind", got.Kind, want.Kind}, {"subject", got.Subject, want.Subject}, {"body", got.Body, want.Body},
			{"to_agent", got.ToAgent, want.ToAgent}, {"from_agent", got.FromAgent, want.FromAgent},
		} {
			if f.got != f.want {
				differ = append(differ, f.name)
			}
		}
		if it.hasCreated && got.CreatedAt != want.CreatedAt {
			differ = append(differ, "created_at")
		}
		if len(differ) > 0 {
			out[i].Problem = fmt.Sprintf("the stored message differs in %s", strings.Join(differ, ", "))
		}
	}
	return out, nil
}
