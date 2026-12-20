package nodes

import (
	"context"
	"reflect"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/feature"
)

// TestLabelsAreTheRegistrys: the node registry answers feature.Labels with the
// label of each machine's latest accepted push; a machine with no stored push
// or no label is absent, and a forgotten machine drops out.
func TestLabelsAreTheRegistrys(t *testing.T) {
	e := newEnv(t)
	var _ feature.Labels = NewLabels(e.db)
	ctx := context.Background()
	ask := func(ids ...string) map[string]string {
		t.Helper()
		got, err := NewLabels(e.db).MachineLabels(ctx, ids)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	push := func(machine, label string) {
		t.Helper()
		doc := pushDoc(machine)
		doc.Label = label
		if w := e.push(e.admin, doc); w.Code != 204 {
			t.Fatalf("push %s: %d %s", machine, w.Code, w.Body.String())
		}
	}
	push("m-1", "workstation-1")
	push("m-2", "") // no label
	if got, want := ask("m-1", "m-2", "m-3"), map[string]string{"m-1": "workstation-1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("labels %v, want %v", got, want)
	}
	if got := ask("m-2", "m-3"); len(got) != 0 {
		t.Fatalf("unlabelled machines have labels: %v", got)
	}
	if got := ask(); got == nil || len(got) != 0 {
		t.Fatalf("no ids: %v", got)
	}
	// The latest push decides.
	push("m-1", "renamed")
	if got := ask("m-1"); got["m-1"] != "renamed" {
		t.Fatalf("after a re-push: %v", got)
	}
	// Only the machines asked for are returned.
	push("m-3", "third")
	if got := ask("m-3"); len(got) != 1 || got["m-3"] != "third" {
		t.Fatalf("labels %v", got)
	}
	if removed, err := Forget(ctx, e.db, "m-1"); err != nil || !removed {
		t.Fatalf("forget: %v %v", removed, err)
	}
	if got := ask("m-1"); len(got) != 0 {
		t.Fatalf("a forgotten machine still has a label: %v", got)
	}
}
