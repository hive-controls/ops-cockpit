package memory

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

// The import rule (ops-cockpit import, docs/reference.md "Import"): rows of an
// export file come in through the same checks as a push (validateEntry: the
// contract's bounds, the id rule, no NUL, some content) and the same insert
// (insertTx: the server's digest, the full-text triggers). What differs:
//
//   - The row names its machine: machine_id must be a valid machine id
//     (auth.ValidMachineID). No token binds it; the operator runs the import.
//   - An import never changes a stored entry. An id that is stored with the
//     same digest is unchanged; with another digest the row is rejected as a
//     conflict, whichever machine holds it.
//   - created_at is the row's own, as for a push; received_ms and updated_ms
//     are the import's time, so retention counts an imported entry from the
//     day it was imported.
//   - No wake event is sent: an import is not news.
//
// A row that breaks a rule is rejected with a reason in fixed text and never
// shortened to fit; it never stops the other rows.

// errDryRun ends a dry run's transaction: the gate rolls it back.
var errDryRun = errors.New("memory import: dry run")

// Import imports entries, in one write transaction through db's write gate,
// at now (the server's clock), and returns one result per entry, in order.
// Without apply it makes the same checks and writes, then rolls the
// transaction back, so the results say what an import would do and nothing
// is changed. An error means the transaction did not commit (or, in a dry
// run, did not finish) and the results are not valid.
func Import(ctx context.Context, db *store.DB, entries []cockpitapi.MemoryPushEntry, now time.Time, apply bool) ([]feature.ImportResult, error) {
	results := make([]feature.ImportResult, len(entries))
	rows := make([]row, len(entries))
	for i, pe := range entries {
		e, reason := importRow(pe, now)
		if reason != "" {
			results[i] = feature.ImportResult{Outcome: feature.ImportRejected, Reason: reason}
			continue
		}
		rows[i] = e
	}
	err := db.Writes().Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for i := range entries {
			if results[i].Outcome == feature.ImportRejected {
				continue
			}
			res, err := importTx(ctx, tx, rows[i], now)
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

// importRow checks one row as a push is checked, and its machine_id, and
// builds the sealed row to store. A non-empty reason is the rejection.
func importRow(pe cockpitapi.MemoryPushEntry, now time.Time) (row, string) {
	if !auth.ValidMachineID(pe.MachineID) {
		return row{}, "machine_id is missing or not valid: " + auth.MachineIDRule
	}
	e, status, msg := validateEntry(pe, func() time.Time { return now })
	if status != 0 {
		return row{}, msg
	}
	e.MachineID = pe.MachineID
	e.seal()
	return e, ""
}

// conflictReason is the rejection of a row whose id is stored with other
// content.
const conflictReason = "conflict: an entry with this id is stored with other content, and an import never changes a stored entry"

// importTx stores e unless its id is stored already.
func importTx(ctx context.Context, tx *sql.Tx, e row, now time.Time) (feature.ImportResult, error) {
	var digest string
	err := tx.QueryRowContext(ctx, "SELECT digest FROM memory_entries WHERE id = ?", e.ID).Scan(&digest)
	switch {
	case err == nil && digest == e.Digest:
		return feature.ImportResult{Outcome: feature.ImportUnchanged}, nil
	case err == nil:
		return feature.ImportResult{Outcome: feature.ImportRejected, Reason: conflictReason}, nil
	case !errors.Is(err, sql.ErrNoRows):
		return feature.ImportResult{}, err
	}
	tagsJSON, tagsText, err := tagsColumns(e.Tags)
	if err != nil {
		return feature.ImportResult{}, err
	}
	if err := insertTx(ctx, tx, e, tagsJSON, tagsText, now.UnixMilli()); err != nil {
		return feature.ImportResult{}, err
	}
	return feature.ImportResult{Outcome: feature.ImportInserted}, nil
}

// Verify compares each entry with the stored entry of its id, field by
// field, reading only. A row the import would reject, a missing entry and
// every differing field are problems. created_at is compared only when the
// row's parses (an unparsable one was stored as the time of receipt).
func Verify(ctx context.Context, db *store.DB, entries []cockpitapi.MemoryPushEntry) ([]feature.VerifyResult, error) {
	out := make([]feature.VerifyResult, len(entries))
	for i, pe := range entries {
		want, reason := importRow(pe, time.Time{})
		if reason != "" {
			out[i].Problem = "the import rejects this row: " + reason
			continue
		}
		var digest string
		got, err := scanRow(db.QueryRowContext(ctx, "SELECT "+columns+", e.digest FROM memory_entries e WHERE e.id = ?", want.ID), &digest)
		if errors.Is(err, sql.ErrNoRows) {
			out[i].Problem = "no stored entry has this id"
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
			{"origin_id", got.OriginID, want.OriginID}, {"content_hash", got.ContentHash, want.ContentHash}, {"repo", got.Repo, want.Repo},
			{"summary", got.Summary, want.Summary}, {"narrative", got.Narrative, want.Narrative}, {"body", got.Body, want.Body},
			{"top_type", got.TopType, want.TopType}, {"action", got.Action, want.Action}, {"subtype", got.Kind, want.Kind},
			{"machine_id", got.MachineID, want.MachineID}, {"machine_label", got.MachineLabel, want.MachineLabel},
			// A tag holds no NUL and no stored tag is blank, so the joined
			// lists are equal exactly when the lists are.
			{"tags", strings.Join(got.Tags, "\x00"), strings.Join(want.Tags, "\x00")},
		} {
			if f.got != f.want {
				differ = append(differ, f.name)
			}
		}
		if want.CreatedRaw != "" && want.CreatedAt == want.CreatedRaw && got.CreatedAt != want.CreatedAt {
			differ = append(differ, "created_at")
		}
		if digest != want.Digest {
			differ = append(differ, "digest")
		}
		if len(differ) > 0 {
			out[i].Problem = fmt.Sprintf("the stored entry differs in %s", strings.Join(differ, ", "))
		}
	}
	return out, nil
}
