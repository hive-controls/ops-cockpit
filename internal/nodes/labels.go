package nodes

import (
	"context"

	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/store"
)

// Labels is the node registry's answer to feature.Labels: the one source of
// machine labels. A machine's label is the label of its latest accepted
// inventory push (validated by the push rules: the kit's label, 1 to 40 of
// A-Z a-z 0-9 . _ -). internal/app builds it and wires it into feature.Deps,
// so other lanes read labels through that line and never import this package.
type Labels struct{ db *store.DB }

var _ feature.Labels = Labels{}

// NewLabels returns the registry's label lookup over db.
func NewLabels(db *store.DB) Labels { return Labels{db: db} }

// MachineLabels implements feature.Labels. The registry holds at most
// maxNodes rows, so it reads the labelled ones and picks the asked ids from
// them; a machine with no row, or a row with no label, is not in the result.
func (l Labels) MachineLabels(ctx context.Context, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	rows, err := l.db.QueryContext(ctx, "SELECT machine_id, label FROM nodes_inventory WHERE label != ''")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, label string
		if err := rows.Scan(&id, &label); err != nil {
			return nil, err
		}
		if want[id] {
			out[id] = label
		}
	}
	return out, rows.Err()
}
