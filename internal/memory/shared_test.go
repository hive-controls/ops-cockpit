package memory

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestMachineLabelIsTheRegistrys: a hit and an entry carry the label of the
// machine in the node registry (feature.Deps.Labels), whatever the pusher put
// in machine_label; a machine the registry has no label for shows none. The
// pusher's label is kept in the store and never served (negative control: it
// used to be served as sent).
func TestMachineLabelIsTheRegistrys(t *testing.T) {
	e := newEnv(t) // the registry labels machineA "Machine A", machineB nothing
	a := entry("lab-a", "Capybara label check")
	a.MachineLabel = "Pusher Says A"
	mustStatus(t, e.push(e.tokA, a), 201)
	b := entry("lab-b", "Capybara label check")
	b.MachineID, b.MachineLabel = machineB, "Pusher Says B"
	mustStatus(t, e.push(e.tokB, b), 201)

	byID := map[string]cockpitapi.FleetMemoryHit{}
	for _, h := range decodeHits(t, e.search("q=capybara")) {
		byID[h.ID] = h
	}
	if len(byID) != 2 || byID["lab-a"].MachineLabel != "Machine A" {
		t.Fatalf("hits %+v: want the registry's label for machine A", byID)
	}
	if got := byID["lab-b"].MachineLabel; got != "" {
		t.Fatalf("machine B has no registry label, its hit shows %q", got)
	}
	if g := getEntry(t, e, "lab-a"); g.MachineLabel != "Machine A" {
		t.Fatalf("entry label %q", g.MachineLabel)
	}
	if g := getEntry(t, e, "lab-b"); g.MachineLabel != "" {
		t.Fatalf("entry label %q", g.MachineLabel)
	}
	// A change in the registry shows at once: there is no copy of the label here.
	e.labels.set(machineB, "Renamed In Registry")
	if h := decodeHits(t, e.search("q=capybara")); h[0].MachineLabel == "" || h[1].MachineLabel == "" {
		t.Fatalf("hits after the registry changed: %+v", h)
	}
	if g := getEntry(t, e, "lab-b"); g.MachineLabel != "Renamed In Registry" {
		t.Fatalf("entry label %q", g.MachineLabel)
	}
	// One lookup per search, however many hits.
	before := e.labels.asks
	decodeHits(t, e.search("q=capybara"))
	if e.labels.asks != before+1 {
		t.Fatalf("a search asked the registry %d times", e.labels.asks-before)
	}
}

// TestRegistryFailureIsNotAnEmptyLabel: a registry that fails fails the
// request (500, or 503 when it is busy); it never answers with the label left
// out as if the machine had none.
func TestRegistryFailureIsNotAnEmptyLabel(t *testing.T) {
	e := newEnv(t)
	mustStatus(t, e.push(e.tokA, entry("rf-1", "Capybara registry failure")), 201)
	e.labels.err = errors.New("registry broke")
	for _, path := range []string{cockpitapi.RouteMemorySearch + "?q=capybara", cockpitapi.RouteMemory + "/rf-1"} {
		w := e.do(req{method: "GET", path: path, bearer: e.read})
		mustStatus(t, w, 500)
		errorBody(t, w)
	}
}

// TestMemoryDoesNotImportNodes: the lanes meet only through internal/feature.
func TestMemoryDoesNotImportNodes(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob: %v %v", files, err)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range af.Imports {
			if strings.Contains(imp.Path.Value, "/internal/nodes") {
				t.Errorf("%s imports %s: read machine labels through feature.Deps.Labels", f, imp.Path.Value)
			}
		}
	}
}

// TestTruncatedIsSetExactlyWhenTextWasShortened: a hit whose narrative or body
// was cut to keep the answer small says so; a hit that is whole, including one
// exactly at the limit, never carries the key, and an entry read is never cut.
func TestTruncatedIsSetExactlyWhenTextWasShortened(t *testing.T) {
	e := newEnv(t)
	mk := func(id, narrative, body string) {
		pe := entry(id, "Capybara truncation check")
		pe.Narrative, pe.Body = narrative, body
		mustStatus(t, e.push(e.tokA, pe), 201)
	}
	mk("tr-whole", "short", "short")
	mk("tr-at-limit", strings.Repeat("n", maxHitNarrativeBytes), strings.Repeat("b", maxHitBodyBytes))
	mk("tr-narrative", strings.Repeat("n", maxHitNarrativeBytes+1), "short")
	mk("tr-body", "short", strings.Repeat("b", maxHitBodyBytes+1))
	mk("tr-both", strings.Repeat("n", 3*maxHitNarrativeBytes), strings.Repeat("b", 3*maxHitBodyBytes))
	// A multi-byte character that straddles the cut: the cut moves back to a
	// boundary and the hit is still marked.
	mk("tr-multibyte", strings.Repeat("é", maxHitNarrativeBytes), "short")

	w := e.search("q=capybara&limit=100")
	mustStatus(t, w, 200)
	want := map[string]bool{"tr-whole": false, "tr-at-limit": false, "tr-narrative": true, "tr-body": true, "tr-both": true, "tr-multibyte": true}
	hits := decodeHits(t, w)
	if len(hits) != len(want) {
		t.Fatalf("%d hits", len(hits))
	}
	for _, h := range hits {
		if h.Truncated != want[h.ID] {
			t.Errorf("%s: truncated=%v, want %v (narrative %d bytes, body %d bytes)", h.ID, h.Truncated, want[h.ID], len(h.Narrative), len(h.Body))
		}
	}
	// On the wire: the key is there for a cut hit and absent for a whole one.
	raw := w.Body.String()
	if n := strings.Count(raw, `"truncated":true`); n != 4 {
		t.Errorf(`"truncated":true appears %d times, want 4: %s`, n, raw)
	}
	if strings.Contains(raw, `"truncated":false`) {
		t.Error(`a whole hit carries "truncated":false`)
	}
	// The entry read is whole and has no such field.
	got := e.do(req{method: "GET", path: cockpitapi.RouteMemory + "/tr-both", bearer: e.read})
	mustStatus(t, got, 200)
	if strings.Contains(got.Body.String(), "truncated") {
		t.Errorf("an entry read carries truncated: %s", got.Body.String())
	}
	if g := getEntry(t, e, "tr-both"); len(g.Narrative) != 3*maxHitNarrativeBytes || len(g.Body) != 3*maxHitBodyBytes {
		t.Errorf("the entry read was cut: %d, %d", len(g.Narrative), len(g.Body))
	}
}

// TestSearchStopsAtTheAnswerBudget: the answer is built hit by hit and stops
// when the next hit would pass the budget (the first hit is always kept), so a
// search never holds more hits than the answer can carry. Truncated still says
// which hits were cut.
func TestSearchStopsAtTheAnswerBudget(t *testing.T) {
	big := strings.Repeat("b", 3*maxHitBodyBytes)
	run := func(budget int) []cockpitapi.FleetMemoryHit {
		e := newEnvWith(t, envOpts{tune: tuning{answerBudget: budget}})
		for i := 0; i < 20; i++ {
			pe := entry(fmt.Sprintf("bud-%02d", i), "Capybara budget check")
			pe.Body = big
			mustStatus(t, e.push(e.tokA, pe), 201)
		}
		w := e.search("q=capybara&limit=100")
		mustStatus(t, w, 200)
		return decodeHits(t, w)
	}
	all := run(maxSearchResponseBytes)
	if len(all) != 20 {
		t.Fatalf("%d hits under the real budget, want all 20", len(all))
	}
	// Each hit is about maxHitBodyBytes; a budget of three of them keeps three.
	few := run(3*maxHitBodyBytes + 3*512)
	if len(few) < 2 || len(few) > 4 {
		t.Fatalf("%d hits under a small budget", len(few))
	}
	for _, h := range few {
		if !h.Truncated {
			t.Errorf("%s: cut to %d bytes and not marked", h.ID, len(h.Body))
		}
	}
	if one := run(1); len(one) != 1 {
		t.Fatalf("%d hits under a budget of 1 byte: the first hit is always kept, nothing more", len(one))
	}
}

// TestClippedTextIsACopy: a cut text does not alias the entry's full text, so
// holding a hit does not hold a 128 KiB body.
func TestClippedTextIsACopy(t *testing.T) {
	full := strings.Repeat("x", 1000)
	cut, was := clip(full, 100)
	if !was || len(cut) != 100 {
		t.Fatalf("clip: %d bytes, cut %v", len(cut), was)
	}
	if unsafe.StringData(cut) == unsafe.StringData(full) {
		t.Fatal("the clipped text is a slice of the full text and keeps all of it alive")
	}
	if whole, was := clip(full, 1000); was || whole != full {
		t.Fatalf("a text at the limit was cut: %d, %v", len(whole), was)
	}
}
