package memory

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/store"
)

// row is one stored entry.
type row struct {
	ID, OriginID, ContentHash, Repo string
	Summary, Narrative, Body        string
	TopType, Action, Kind           string
	MachineID, MachineLabel         string
	Tags                            []string
	CreatedAt                       string // as stored: the pushed text, or the time of receipt when none parsed
	CreatedMS                       int64
	CreatedRaw                      string // the pushed created_at, trimmed; feeds the digest only
	Digest                          string // see seal
}

// digestOf is the server's own digest over every field of the entry that is
// stored: a push changes nothing exactly when it matches the stored digest.
// machine_label is one of those fields although no route serves it any more
// (the label of a hit is the node registry's), so a re-push that changes only
// machine_label still counts as an update of the entry.
// The pusher's content_hash is one of the hashed fields and decides nothing
// by itself (the kit's covers only title, summary and body). Fields are
// length-prefixed, so no two different entries hash alike by concatenation.
func digestOf(r row) string {
	h := sha256.New()
	put := func(s string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	for _, f := range []string{r.ID, r.OriginID, r.ContentHash, r.Repo, r.Summary, r.Narrative, r.Body,
		r.TopType, r.Action, r.Kind, r.MachineID, r.MachineLabel, r.CreatedRaw} {
		put(f)
	}
	put(strconv.Itoa(len(r.Tags)))
	for _, t := range r.Tags {
		put(t)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// seal computes the digest. upsert seals a row that was not sealed.
func (r *row) seal() { r.Digest = digestOf(*r) }

// Outcomes of an upsert.
type outcome string

const (
	created   outcome = "created"
	updated   outcome = "updated"
	unchanged outcome = "unchanged"
)

// errOwnedElsewhere: the id is held by another machine and the content
// differs.
var errOwnedElsewhere = errors.New("memory entry id belongs to another machine")

// upsert stores e by id under the write rules in the package comment, in one
// transaction, through the database's write gate (store.Writes). The
// transaction is IMMEDIATE, so the read of the stored row and the write cannot
// interleave with another writer's.
func upsert(ctx context.Context, db *store.DB, e row, now time.Time) (res outcome, err error) {
	if e.Digest == "" {
		e.seal()
	}
	err = db.Writes().Do(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
		res, err = upsertTx(ctx, tx, e, now)
		return err
	})
	if err != nil {
		return "", err
	}
	return res, nil
}

// upsertTx is upsert's body: it reads and writes inside tx and leaves the
// commit to the write gate.
func upsertTx(ctx context.Context, tx *sql.Tx, e row, now time.Time) (outcome, error) {
	var machine, digest string
	err := tx.QueryRowContext(ctx, "SELECT machine_id, digest FROM memory_entries WHERE id = ?", e.ID).Scan(&machine, &digest)
	tagsJSON, tagsText, terr := tagsColumns(e.Tags)
	if terr != nil {
		return "", terr
	}
	ms := now.UnixMilli()
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if err := insertTx(ctx, tx, e, tagsJSON, tagsText, ms); err != nil {
			return "", err
		}
		return created, nil
	case err != nil:
		return "", err
	case e.Digest == digest:
		// Every stored field is the same: nothing changes, not even updated_ms.
		return unchanged, nil
	case machine != e.MachineID:
		return "", errOwnedElsewhere
	}
	_, err = tx.ExecContext(ctx, `UPDATE memory_entries SET
			origin_id = ?, content_hash = ?, digest = ?, repo = ?, summary = ?, narrative = ?, body = ?,
			top_type = ?, action = ?, kind = ?, machine_label = ?, tags_json = ?, tags_text = ?,
			created_at = ?, created_ms = ?, updated_ms = ?
		WHERE id = ?`,
		e.OriginID, e.ContentHash, e.Digest, e.Repo, e.Summary, e.Narrative, e.Body,
		e.TopType, e.Action, e.Kind, e.MachineLabel, tagsJSON, tagsText,
		e.CreatedAt, e.CreatedMS, ms, e.ID)
	if err != nil {
		return "", err
	}
	return updated, nil
}

// insertTx stores e as a new entry received at ms (Unix milliseconds, the
// server's clock): received_ms and updated_ms are ms, and created_at is e's.
func insertTx(ctx context.Context, tx *sql.Tx, e row, tagsJSON, tagsText string, ms int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO memory_entries
		(id, origin_id, content_hash, digest, repo, summary, narrative, body, top_type, action, kind,
		 machine_id, machine_label, tags_json, tags_text, created_at, created_ms, received_ms, updated_ms)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.ID, e.OriginID, e.ContentHash, e.Digest, e.Repo, e.Summary, e.Narrative, e.Body, e.TopType, e.Action, e.Kind,
		e.MachineID, e.MachineLabel, tagsJSON, tagsText, e.CreatedAt, e.CreatedMS, ms, ms)
	return err
}

// tagsColumns are the two stored forms of an entry's tags: JSON for reading
// back, and space-joined text for the full-text index. Both are "" for none.
func tagsColumns(tags []string) (tagsJSON, tagsText string, err error) {
	if len(tags) == 0 {
		return "", "", nil
	}
	b, err := json.Marshal(tags)
	if err != nil {
		return "", "", err
	}
	return string(b), strings.Join(tags, " "), nil
}

// columns are the selected entry columns, in scanRow's order.
const columns = `e.id, e.origin_id, e.content_hash, e.repo, e.summary, e.narrative, e.body,
	e.top_type, e.action, e.kind, e.machine_id, e.machine_label, e.tags_json, e.created_at`

type scanner interface{ Scan(dest ...any) error }

// scanRow reads columns, then any extra destinations.
func scanRow(s scanner, extra ...any) (row, error) {
	var r row
	var tags string
	dest := append([]any{&r.ID, &r.OriginID, &r.ContentHash, &r.Repo, &r.Summary, &r.Narrative, &r.Body,
		&r.TopType, &r.Action, &r.Kind, &r.MachineID, &r.MachineLabel, &tags, &r.CreatedAt}, extra...)
	if err := s.Scan(dest...); err != nil {
		return row{}, err
	}
	if tags != "" {
		if err := json.Unmarshal([]byte(tags), &r.Tags); err != nil {
			return row{}, fmt.Errorf("memory entry %q: stored tags: %w", r.ID, err)
		}
	}
	return r, nil
}

func getByID(ctx context.Context, db *store.DB, id string) (row, error) {
	return scanRow(db.QueryRowContext(ctx, "SELECT "+columns+" FROM memory_entries e WHERE e.id = ?", id))
}
