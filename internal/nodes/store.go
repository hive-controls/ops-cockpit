package nodes

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/store"
)

// errTooManyNodes: a push for a new machine while the table is at maxNodes.
var errTooManyNodes = errors.New("nodes: the server stores its maximum number of machines")

// row is one stored machine. inventory and doctor are canonical JSON.
type row struct {
	machineID  string
	label      string
	inventory  string
	doctor     sql.NullString
	receivedAt time.Time
}

// put stores r for its machine, last writer wins, in one short IMMEDIATE
// transaction through the database's write gate (store.Writes: two pushes
// queue instead of failing on a read-to-write upgrade, and the row count
// check and the insert are atomic). It reports whether the stored document
// (label, inventory or doctor) differs from what was there; a push of an
// identical document still refreshes received_at. A machine that has no row
// when maxNodes rows exist is refused with errTooManyNodes and nothing is
// written.
func put(ctx context.Context, db *store.DB, r row) (changed bool, err error) {
	err = db.Writes().Do(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
		changed, err = putTx(ctx, tx, r)
		return err
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// putTx is put's body: it reads and writes inside tx and leaves the commit to
// the write gate.
func putTx(ctx context.Context, tx *sql.Tx, r row) (changed bool, err error) {
	var label, inventory string
	var doctor sql.NullString
	err = tx.QueryRowContext(ctx,
		"SELECT label, inventory, doctor FROM nodes_inventory WHERE machine_id = ?", r.machineID).
		Scan(&label, &inventory, &doctor)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		changed = true
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM nodes_inventory").Scan(&n); err != nil {
			return false, err
		}
		if n >= maxNodes {
			return false, errTooManyNodes
		}
	case err != nil:
		return false, err
	default:
		changed = label != r.label || inventory != r.inventory || doctor != r.doctor
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO nodes_inventory (machine_id, label, inventory, doctor, received_at) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (machine_id) DO UPDATE SET
		   label = excluded.label, inventory = excluded.inventory, doctor = excluded.doctor, received_at = excluded.received_at`,
		r.machineID, r.label, r.inventory, r.doctor, r.receivedAt.UnixMilli()); err != nil {
		return false, err
	}
	return changed, nil
}

func scanRow(s interface{ Scan(...any) error }) (row, error) {
	var r row
	var ms int64
	if err := s.Scan(&r.machineID, &r.label, &r.inventory, &r.doctor, &ms); err != nil {
		return row{}, err
	}
	r.receivedAt = time.UnixMilli(ms).UTC()
	return r, nil
}

const selectRow = "SELECT machine_id, label, inventory, doctor, received_at FROM nodes_inventory"

// get returns one machine's row; ok is false when it has none.
func get(ctx context.Context, db *store.DB, machineID string) (r row, ok bool, err error) {
	r, err = scanRow(db.QueryRowContext(ctx, selectRow+" WHERE machine_id = ?", machineID))
	if errors.Is(err, sql.ErrNoRows) {
		return row{}, false, nil
	}
	if err != nil {
		return row{}, false, err
	}
	return r, true, nil
}

// list returns every row, in no particular order (the handler orders the
// nodes, which also include the machines that have only made contact).
func list(ctx context.Context, db *store.DB) ([]row, error) {
	rows, err := db.QueryContext(ctx, selectRow)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []row
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Forget removes a machine's stored inventory and reports whether there was
// one. It is the operator's way to free a slot (ops-cockpit nodes forget); it
// does not touch tokens, so a machine that still holds an active token
// reappears on its next push.
func Forget(ctx context.Context, db *store.DB, machineID string) (bool, error) {
	res, err := db.Unguarded().ExecContext(ctx, "DELETE FROM nodes_inventory WHERE machine_id = ?", machineID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
