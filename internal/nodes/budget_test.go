package nodes

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// kitClientReadLimit is the most the shipped kit client reads of one response
// (ops-kit internal/cockpit maxResponseBodyBytes).
const kitClientReadLimit = 4 << 20

func TestBudgetIsDerivedFromThePushCap(t *testing.T) {
	// The push cap is the contract's number (98,304 bytes, 96 KiB; the largest
	// push a client may send and every server must accept), the machine cap is
	// 32; the node and list maxima follow from them.
	if cockpitapi.NodePushMaxBodyBytes != 98304 || maxNodes != 32 {
		t.Fatalf("push cap %d and machine cap %d are not the documented 98,304 and 32", cockpitapi.NodePushMaxBodyBytes, maxNodes)
	}
	if maxNodeBytes != cockpitapi.NodePushMaxBodyBytes+nodeEnvelope || maxListBytes != maxNodes*(maxNodeBytes+1)+listEnvelope {
		t.Fatalf("node %d and list %d maxima are not derived from the push cap", maxNodeBytes, maxListBytes)
	}
	if maxListBytes <= 3<<20 || maxListBytes > 3<<20+64<<10 || maxListBytes >= kitClientReadLimit {
		t.Fatalf("list maximum %d is not a little over 3 MiB and under the kit client's %d", maxListBytes, kitClientReadLimit)
	}
}

// TestTheLargestPushTheContractAllowsIsAccepted: a body of exactly 96 KiB
// (every conforming server must accept it) is accepted; one byte more is not.
func TestTheLargestPushTheContractAllowsIsAccepted(t *testing.T) {
	e := newEnv(t)
	bound := e.issue("largest")
	base := mustJSON(t, pushDoc(""))
	pad := func(total int) string {
		fill := total - len(base) - len(`,"pad":""`)
		return base[:len(base)-1] + `,"pad":"` + strings.Repeat("a", fill) + `"}`
	}
	exact := pad(98304)
	if len(exact) != 98304 {
		t.Fatalf("test body is %d bytes", len(exact))
	}
	if w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: exact, bearer: bound}); w.Code != 204 {
		t.Fatalf("a 98,304-byte push: %d %s", w.Code, w.Body.String())
	}
	over := pad(98305)
	if w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: over, bearer: bound}); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a 98,305-byte push: %d", w.Code)
	}
	// The same, with a document that really fills the cap: the node the
	// server serves from it (with its two times) fits the node maximum.
	n, body, _ := e.largest(t, bound, "", true)
	if len(body) > cockpitapi.NodePushMaxBodyBytes {
		t.Fatalf("largest body %d bytes (%d repositories)", len(body), n)
	}
}

// doc builds a push body with n repositories. When bare is true each
// repository carries only its slug, so the server's re-encoding adds
// "exists":false and the served node is larger than the body.
func (e *env) bigBody(t *testing.T, machine string, n int, bare bool) string {
	t.Helper()
	d := pushDoc(machine)
	d.Label = strings.Repeat("l", 40)
	d.Inventory.Repos = nil
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	repos := make([]any, n)
	for i := range repos {
		if bare {
			repos[i] = map[string]any{"slug": "r" + itoa(i)}
		} else {
			repos[i] = map[string]any{"slug": "organisation-service-repository-name-" + itoa(i), "projection": "local", "exists": true, "updated_at": "2026-03-04T04:00:00Z"}
		}
	}
	m["inventory"].(map[string]any)["repos"] = repos
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// largest returns the greatest repository count the server accepts, and the
// answer for one more.
func (e *env) largest(t *testing.T, bearer, machine string, bare bool) (n int, body string, over int) {
	t.Helper()
	post := func(n int) int {
		return e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: e.bigBody(t, machine, n, bare), bearer: bearer}).Code
	}
	lo, hi := 1, 20000
	if post(lo) != 204 || post(hi) == 204 {
		t.Fatalf("search range is wrong: %d repos -> %d, %d repos -> %d", lo, post(lo), hi, post(hi))
	}
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		if post(mid) == 204 {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo, e.bigBody(t, machine, lo, bare), post(lo + 1)
}

// TestWorstCasePushesAtTheCapKeepTheListUnderTheBudget fills every machine
// slot with the largest document the server accepts and measures the answers.
func TestWorstCasePushesAtTheCapKeepTheListUnderTheBudget(t *testing.T) {
	for _, bare := range []bool{false, true} {
		name := "realistic repositories"
		if bare {
			name = "slug-only repositories (the served node outgrows the body)"
		}
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			longID := strings.Repeat("m", 100)
			n, _, over := e.largest(t, e.admin, longID+"-1000", bare) // the probe is one of the machines below
			if over != http.StatusRequestEntityTooLarge {
				t.Fatalf("one repository over the largest accepted (%d) answered %d, want 413", n, over)
			}
			t.Logf("largest accepted push: %d repositories (bare=%v)", n, bare)
			if !bare && n < 500 {
				t.Fatalf("only %d realistic repositories fit a push: the budget is too small for a real machine", n)
			}
			// Fill the cap. Machine ids are the longest sensible, so the
			// envelope is as large as it gets.
			for i := 0; i < maxNodes; i++ {
				id := longID + "-" + itoa(1000+i)
				if w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: e.bigBody(t, id, n, bare), bearer: e.admin}); w.Code != 204 {
					t.Fatalf("machine %d: %d %.200s", i, w.Code, w.Body.String())
				}
			}
			if rows := e.rows(); rows != maxNodes {
				t.Fatalf("rows %d, want %d ", rows, maxNodes)
			}
			w := e.do(req{method: "GET", path: cockpitapi.RouteFleetNodes, bearer: e.read})
			if w.Code != 200 {
				t.Fatalf("list %d", w.Code)
			}
			size := w.Body.Len()
			t.Logf("list of %d worst-case machines: %d bytes (budget %d, kit client reads %d)", maxNodes, size, maxListBytes, kitClientReadLimit)
			if size > maxListBytes || size >= kitClientReadLimit {
				t.Fatalf("list is %d bytes", size)
			}
			// No stored node is larger than the budget for one machine.
			var list cockpitapi.NodeListResponse
			decode(t, w.Body.Bytes(), &list)
			for _, nd := range list.Nodes {
				if b, _ := json.Marshal(nd); len(b) > maxNodeBytes {
					t.Fatalf("node %.20s is %d bytes", nd.MachineID, len(b))
				}
			}
		})
	}
}

// TestServedNodeIsMeasuredNotJustTheBody: a body under the body cap whose
// served node is over the node budget is refused (413) and writes nothing.
func TestServedNodeIsMeasuredNotJustTheBody(t *testing.T) {
	e := newEnv(t)
	n, _, _ := e.largest(t, e.admin, "probe", true)
	e.mustPush(pushDoc("keep")) // an earlier document must survive the refusal
	over := e.bigBody(t, "keep", n+1, true)
	if len(over) >= cockpitapi.NodePushMaxBodyBytes {
		t.Fatalf("the test body is %d bytes: not under the body cap %d", len(over), cockpitapi.NodePushMaxBodyBytes)
	}
	w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: over, bearer: e.admin})
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("%d %.200s", w.Code, w.Body.String())
	}
	errorBody(t, w)
	if got, _ := e.getNode("keep"); got.Label != "workstation-1" || len(got.Inventory.Repos) != 2 {
		t.Fatalf("the refused push changed the stored document: %s", mustJSON(t, got))
	}
}
