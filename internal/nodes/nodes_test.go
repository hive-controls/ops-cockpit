package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

func TestFeatureAdvertisesTheContractsCapability(t *testing.T) {
	f := Feature()
	if f.Name != "nodes" || f.Migrations == nil || f.Register == nil {
		t.Fatalf("feature %+v", f)
	}
	if got := f.Capabilities(); len(got) != 1 || got[0] != cockpitapi.CapabilityFleetNodes {
		t.Fatalf("capabilities %v", got)
	}
	e := newEnv(t)
	w := e.do(req{method: "GET", path: cockpitapi.RouteMeta, bearer: e.read})
	var m cockpitapi.Meta
	decode(t, w.Body.Bytes(), &m)
	found := false
	for _, c := range m.Capabilities {
		found = found || c == cockpitapi.CapabilityFleetNodes
	}
	if !found {
		t.Fatalf("meta capabilities %v lack %s", m.Capabilities, cockpitapi.CapabilityFleetNodes)
	}
}

// TestTierMatrix: every principal against every route, through the real
// router and verifier chain.
func TestTierMatrix(t *testing.T) {
	e := newEnv(t)
	e.mustPush(pushDoc("seeded"))
	bound := e.issue("bound-1")
	cookie := e.signIn()

	type who struct {
		name           string
		bearer, cookie string
		origin         string
		postWithID     bool // the body names a machine (a shared machine token and admin must)
		post, get      int  // wanted status
	}
	cases := []who{
		{name: "anonymous", post: 401, get: 401},
		{name: "invalid bearer", bearer: "not-a-token-" + strings.Repeat("x", 40), post: 401, get: 401},
		{name: "invalid machine token", bearer: "ocm_" + strings.Repeat("A", 43), post: 401, get: 401},
		{name: "read token", bearer: e.read, postWithID: true, post: 403, get: 200},
		{name: "human session", cookie: cookie, origin: testOrigin, postWithID: true, post: 403, get: 200},
		{name: "bound machine token", bearer: bound, post: 204, get: 200},
		{name: "shared machine token", bearer: e.mach, postWithID: true, post: 204, get: 200},
		{name: "admin token", bearer: e.admin, postWithID: true, post: 204, get: 200},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id := ""
			if c.postWithID {
				id = "named-by-body"
			}
			body := mustJSON(t, pushDoc(id))
			if w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: body, bearer: c.bearer, cookie: c.cookie, origin: c.origin}); w.Code != c.post {
				t.Errorf("POST: %d, want %d: %s", w.Code, c.post, w.Body.String())
			} else if w.Code >= 400 {
				errorBody(t, w)
				if w.Code == 401 && w.Header().Get("WWW-Authenticate") == "" {
					t.Errorf("401 without WWW-Authenticate")
				}
			}
			for _, path := range []string{cockpitapi.RouteFleetNodes, cockpitapi.RouteFleetNodes + "/seeded"} {
				w := e.do(req{method: "GET", path: path, bearer: c.bearer, cookie: c.cookie})
				if w.Code != c.get {
					t.Errorf("GET %s: %d, want %d: %s", path, w.Code, c.get, w.Body.String())
				} else if w.Code >= 400 {
					errorBody(t, w)
				}
			}
		})
	}
	// The accepted pushes stored; a human session's rejected POST did not.
	if _, code := e.getNode("bound-1"); code != 200 {
		t.Errorf("bound machine's push not stored: %d", code)
	}
}

func TestOtherMethodsAre405(t *testing.T) {
	e := newEnv(t)
	for _, m := range []string{"PUT", "PATCH", "DELETE"} {
		for _, p := range []string{cockpitapi.RouteFleetNodes, cockpitapi.RouteFleetNodes + "/x"} {
			w := e.do(req{method: m, path: p, bearer: e.admin})
			if w.Code != 405 {
				t.Errorf("%s %s: %d, want 405", m, p, w.Code)
			}
			errorBody(t, w)
		}
	}
	if w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes + "/x", body: "{}", bearer: e.admin}); w.Code != 405 {
		t.Errorf("POST on the item: %d, want 405", w.Code)
	}
}

// TestBindMachineOnThisRoute is the binding table of auth.BindMachine as
// this route applies it: what is stored and for whom.
func TestBindMachineOnThisRoute(t *testing.T) {
	e := newEnv(t)
	bound := e.issue("m-bound")
	other := e.issue("m-other")
	cases := []struct {
		name    string
		bearer  string
		body    string // inventory.machine_id
		status  int
		storeAs string // machine_id the row is stored under; "" when nothing may be stored
	}{
		{"bound, body omits: stamped", bound, "", 204, "m-bound"},
		{"bound, same id", bound, "m-bound", 204, "m-bound"},
		{"bound, another machine", bound, "m-other", 403, ""},
		{"bound, another machine by case", bound, "M-BOUND", 403, ""},
		{"bound, malformed id", bound, "bad id", 400, ""},
		{"bound, id with a slash", bound, "a/b", 400, ""},
		{"other bound token writes its own", other, "", 204, "m-other"},
		{"shared machine token, omits id", e.mach, "", 400, ""},
		{"shared machine token, names a machine", e.mach, "any-machine", 204, "any-machine"},
		{"shared machine token, malformed id", e.mach, "no spaces", 400, ""},
		{"admin, omits id", e.admin, "", 400, ""},
		{"admin, names a machine", e.admin, "admin-named", 204, "admin-named"},
		{"admin, malformed id", e.admin, "..", 400, ""},
		{"read token", e.read, "m-bound", 403, ""},
		{"read token, omits id", e.read, "", 403, ""},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := e.rows()
			doc := pushDoc(c.body)
			doc.Label = "label-" + itoa(i)
			w := e.push(c.bearer, doc)
			if w.Code != c.status {
				t.Fatalf("status %d, want %d: %s", w.Code, c.status, w.Body.String())
			}
			if c.storeAs == "" {
				errorBody(t, w)
				if e.rows() != before {
					t.Fatalf("a refused push stored a row")
				}
				return
			}
			n, code := e.getNode(c.storeAs)
			if code != 200 || n.MachineID != c.storeAs || n.Inventory == nil || n.Inventory.MachineID != c.storeAs || n.Label != doc.Label {
				t.Fatalf("stored node %+v (%d)", n, code)
			}
		})
	}
	// The bound machine never wrote another machine's row.
	if n, _ := e.getNode("m-other"); n.Label != "label-6" {
		t.Errorf("m-other's row was written by another token: %+v", n)
	}
}

// TestRefusals: every content refusal, with the field it names and that
// nothing was stored, then the controls: the valid document and each bound
// met exactly are accepted.
func TestRefusals(t *testing.T) {
	e := newEnv(t)
	bound := e.issue("refused") // stamps the machine id, so each case reaches the content checks
	big := func(n int) string { return strings.Repeat("a", n) }
	mutate := func(f func(*cockpitapi.NodePushRequest)) func() string {
		return func() string {
			d := pushDoc("refused")
			f(&d)
			return mustJSON(t, d)
		}
	}
	valid := mutate(func(*cockpitapi.NodePushRequest) {})
	cases := []struct {
		name  string
		body  func() string
		field string // the message names this
	}{
		{"not JSON", func() string { return "{" }, ""},
		{"empty body", func() string { return "" }, ""},
		{"a JSON array", func() string { return "[]" }, ""},
		{"a JSON string", func() string { return `"x"` }, ""},
		{"JSON null", func() string { return "null" }, "inventory.version"},
		{"empty object: no inventory", func() string { return "{}" }, "inventory.version"},
		{"inventory null", func() string { return `{"inventory":null}` }, "inventory.version"},
		{"inventory a string", func() string { return `{"inventory":"x"}` }, ""},
		{"label of the wrong type", func() string { return `{"label":7,"inventory":{}}` }, ""},
		{"trailing value", func() string { return valid() + " {}" }, ""},
		{"trailing garbage", func() string { return valid() + " x" }, ""},
		{"label with a space", mutate(func(d *cockpitapi.NodePushRequest) { d.Label = "my label" }), "label"},
		{"label with a slash", mutate(func(d *cockpitapi.NodePushRequest) { d.Label = "a/b" }), "label"},
		{"label over 40", mutate(func(d *cockpitapi.NodePushRequest) { d.Label = big(41) }), "label"},
		{"inventory version 2", mutate(func(d *cockpitapi.NodePushRequest) { d.Inventory.Version = 2 }), "inventory.version"},
		{"os missing", mutate(func(d *cockpitapi.NodePushRequest) { d.Inventory.OS = "" }), "inventory.os"},
		{"arch missing", mutate(func(d *cockpitapi.NodePushRequest) { d.Inventory.Arch = "" }), "inventory.arch"},
		{"collected_at missing", mutate(func(d *cockpitapi.NodePushRequest) { d.Inventory.CollectedAt = "" }), "inventory.collected_at"},
		{"collected_at not RFC 3339", mutate(func(d *cockpitapi.NodePushRequest) { d.Inventory.CollectedAt = "yesterday" }), "inventory.collected_at"},
		{"update check time bad", mutate(func(d *cockpitapi.NodePushRequest) { d.Inventory.UpdateCheck.CheckedAt = "2026-13-45" }), "checked_at"},
		{"repo updated_at bad", mutate(func(d *cockpitapi.NodePushRequest) { d.Inventory.Repos[0].UpdatedAt = "x" }), "repos[0].updated_at"},
		{"release URL is a file URL", mutate(func(d *cockpitapi.NodePushRequest) { d.Inventory.UpdateCheck.ReleaseURL = "file:///srv/data/x" }), "release_url"},
		{"release URL has credentials", mutate(func(d *cockpitapi.NodePushRequest) {
			d.Inventory.UpdateCheck.ReleaseURL = "https://user:pw@releases.example.com/x"
		}), "release_url"},
		{"release URL over its bound", mutate(func(d *cockpitapi.NodePushRequest) {
			d.Inventory.UpdateCheck.ReleaseURL = "https://github.com/" + big(maxURLBytes)
		}), "release_url"},
		{"repo slug is a unix path", mutate(func(d *cockpitapi.NodePushRequest) { d.Inventory.Repos[1].Slug = "/srv/work/repo" }), "repos[1].slug"},
		{"repo slug is a windows path", mutate(func(d *cockpitapi.NodePushRequest) { d.Inventory.Repos[1].Slug = `C:\work\repo` }), "repos[1].slug"},
		{"repo slug has a control character", mutate(func(d *cockpitapi.NodePushRequest) { d.Inventory.Repos[0].Slug = "a\tb" }), "repos[0].slug"},
		{"repo slug empty", mutate(func(d *cockpitapi.NodePushRequest) { d.Inventory.Repos[0].Slug = "" }), "repos[0].slug"},
		{"repo slug over its bound", mutate(func(d *cockpitapi.NodePushRequest) { d.Inventory.Repos[0].Slug = big(maxNameRunes + 1) }), "repos[0].slug"},
		{"overlay name is a path", mutate(func(d *cockpitapi.NodePushRequest) { d.Inventory.Overlays[0].Name = "../x" }), "overlays[0].name"},
		{"version string over its bound", mutate(func(d *cockpitapi.NodePushRequest) { d.Inventory.OpskitVersion = big(65) }), "opskit_version"},
		{"doctor schema 2", mutate(func(d *cockpitapi.NodePushRequest) { d.Doctor.SchemaVersion = 2 }), "doctor.schema_version"},
		{"doctor generated_at missing", mutate(func(d *cockpitapi.NodePushRequest) { d.Doctor.GeneratedAt = "" }), "doctor.generated_at"},
		{"doctor count negative", mutate(func(d *cockpitapi.NodePushRequest) { d.Doctor.Summary.Fail = -1 }), "doctor.summary.fail"},
		{"doctor count over bound", mutate(func(d *cockpitapi.NodePushRequest) { d.Doctor.Summary.Total = maxChecks + 1 }), "doctor.summary.total"},
		{"doctor check id missing", mutate(func(d *cockpitapi.NodePushRequest) { d.Doctor.Checks[0].ID = "" }), "checks[0].id"},
		{"doctor check status missing", mutate(func(d *cockpitapi.NodePushRequest) { d.Doctor.Checks[1].Status = "" }), "checks[1].status"},
		{"too many doctor checks", mutate(func(d *cockpitapi.NodePushRequest) {
			d.Doctor.Checks = nil
			for i := 0; i <= maxChecks; i++ {
				d.Doctor.Checks = append(d.Doctor.Checks, cockpitapi.DoctorCheck{ID: "c" + itoa(i), Status: "pass"})
			}
		}), "doctor.checks"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: c.body(), bearer: bound})
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status %d, want 400: %s", w.Code, w.Body.String())
			}
			b := errorBody(t, w)
			if c.field != "" && !strings.Contains(b.Error, c.field) {
				t.Errorf("message %q does not name %q", b.Error, c.field)
			}
			for _, leak := range []string{"/srv/work", `C:\`, "user:pw", "a\tb"} {
				if strings.Contains(w.Body.String(), leak) {
					t.Errorf("the error echoes the value %q: %s", leak, w.Body.String())
				}
			}
			if e.rows() != 0 {
				t.Fatalf("a refused push stored a row")
			}
		})
	}
	t.Run("control: the valid document", func(t *testing.T) {
		if w := e.push(e.admin, pushDoc("refused")); w.Code != 204 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	})
}

func TestBodySizeLimit(t *testing.T) {
	e := newEnv(t)
	pad := strings.Repeat("a", cockpitapi.NodePushMaxBodyBytes) // a well-formed object, over the limit
	oversize := `{"label":"x","inventory":{"version":1,"zzz":"` + pad + `"}}`
	for _, c := range []struct {
		name    string
		chunked bool
	}{{"declared length", false}, {"no declared length", true}} {
		t.Run(c.name, func(t *testing.T) {
			w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: oversize, bearer: e.admin, chunked: c.chunked})
			if w.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("%d, want 413: %.200s", w.Code, w.Body.String())
			}
			errorBody(t, w)
		})
	}
	// Over the router's 1 MiB cap as well.
	huge := `{"x":"` + strings.Repeat("a", 2<<20) + `"}`
	if w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: huge, bearer: e.admin}); w.Code != 413 {
		t.Fatalf("2 MiB: %d", w.Code)
	}
	// Control: a body just under the limit, with ignored padding, is accepted.
	d := mustJSON(t, pushDoc("pad"))
	fill := cockpitapi.NodePushMaxBodyBytes - len(d) - len(`,"pad":""`) - 16
	ok := d[:len(d)-1] + `,"pad":"` + strings.Repeat("a", fill) + `"}`
	if len(ok) >= cockpitapi.NodePushMaxBodyBytes {
		t.Fatalf("control body %d bytes", len(ok))
	}
	for _, chunked := range []bool{false, true} {
		if w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: ok, bearer: e.admin, chunked: chunked}); w.Code != 204 {
			t.Fatalf("control (chunked %v): %d %s", chunked, w.Code, w.Body.String())
		}
	}
	if e.rows() != 1 {
		t.Fatalf("rows %d, want only the control's", e.rows())
	}
}

// TestPushBodyLimitIsTheContractsExactly: a push of exactly
// cockpitapi.NodePushMaxBodyBytes is accepted (every conforming server must
// accept it) and one byte more is 413 with the one body-too-large answer.
func TestPushBodyLimitIsTheContractsExactly(t *testing.T) {
	e := newEnv(t)
	d := mustJSON(t, pushDoc("exact"))
	pad := func(total int) string {
		fill := total - len(d) - len(`,"pad":""`)
		return d[:len(d)-1] + `,"pad":"` + strings.Repeat("a", fill) + `"}`
	}
	exact := pad(cockpitapi.NodePushMaxBodyBytes)
	if len(exact) != cockpitapi.NodePushMaxBodyBytes {
		t.Fatalf("test body is %d bytes", len(exact))
	}
	for _, chunked := range []bool{false, true} {
		if w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: exact, bearer: e.admin, chunked: chunked}); w.Code != 204 {
			t.Fatalf("exactly the limit (chunked %v): %d %s", chunked, w.Code, w.Body.String())
		}
		w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: pad(cockpitapi.NodePushMaxBodyBytes + 1), bearer: e.admin, chunked: chunked})
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("one byte over (chunked %v): %d %s", chunked, w.Code, w.Body.String())
		}
		if eb := errorBody(t, w); eb.Error != "request body too large" || !strings.Contains(eb.Hint, strconv.Itoa(cockpitapi.NodePushMaxBodyBytes)) {
			t.Fatalf("the 413 is not the shared answer: %+v", eb)
		}
	}
}

func TestUnknownFieldsAreIgnoredAndNeverStored(t *testing.T) {
	e := newEnv(t)
	var m map[string]any
	if err := json.Unmarshal([]byte(mustJSON(t, pushDoc("extras"))), &m); err != nil {
		t.Fatal(err)
	}
	// Every place the kit's local form has a path or free text, and some a
	// future contract might add.
	const rootPath, overlayPath, message, uc = "/srv/work/alpha", `D:\work\overlay`, "failed at /var/lib/opskit/x", "dial tcp: lookup /mnt/x"
	m["future_top_level"] = map[string]any{"path": rootPath}
	inv := m["inventory"].(map[string]any)
	inv["data_dir"] = rootPath
	inv["future"] = []any{1, 2}
	inv["repos"].([]any)[0].(map[string]any)["root"] = rootPath
	inv["overlays"].([]any)[0].(map[string]any)["path"] = overlayPath
	inv["update_check"].(map[string]any)["error"] = uc
	inv["update_check"].(map[string]any)["version"] = 9
	doc := m["doctor"].(map[string]any)
	doc["future"] = "x"
	ck := doc["checks"].([]any)[0].(map[string]any)
	ck["message"], ck["hint"], ck["name"], ck["details"] = message, message, message, map[string]any{"path": rootPath}
	body, _ := json.Marshal(m)
	if w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: string(body), bearer: e.admin}); w.Code != 204 {
		t.Fatalf("unknown fields: %d %s", w.Code, w.Body.String())
	}

	// Neither the stored columns nor either read answer carry any of it.
	var cols string
	if err := e.db.QueryRow("SELECT machine_id || label || inventory || coalesce(doctor, '') FROM nodes_inventory").Scan(&cols); err != nil {
		t.Fatal(err)
	}
	list := e.do(req{method: "GET", path: cockpitapi.RouteFleetNodes, bearer: e.read}).Body.String()
	one := e.do(req{method: "GET", path: cockpitapi.RouteFleetNodes + "/extras", bearer: e.read}).Body.String()
	for _, where := range []struct{ name, text string }{{"stored row", cols}, {"list", list}, {"one", one}} {
		for _, leak := range []string{rootPath, overlayPath, message, uc, "future", `"root"`, `"path"`, `"message"`, `"error"`, "data_dir", "/srv", "/var/lib", `C:\`, `D:\`, "/mnt"} {
			if strings.Contains(where.text, leak) {
				t.Errorf("%s holds %q: %s", where.name, leak, where.text)
			}
		}
	}
	// What the contract carries is all there.
	n, _ := e.getNode("extras")
	if n.Inventory == nil || len(n.Inventory.Repos) != 2 || n.Inventory.Repos[0].Slug != "alpha" ||
		n.Doctor == nil || len(n.Doctor.Checks) != 2 || n.Doctor.Checks[0].ID != "cockpit.contract" {
		t.Fatalf("stored node %+v", n)
	}
}

func TestLastWriterWinsAndIdenticalRePush(t *testing.T) {
	e := newEnv(t)
	first := pushDoc("m1")
	e.mustPush(first)
	n1, _ := e.getNode("m1")
	if n1.InventoryReceivedAt != "2026-03-04T05:06:07Z" {
		t.Fatalf("received_at %q: the server's time, not the machine's", n1.InventoryReceivedAt)
	}
	if n1.Inventory.CollectedAt != "2026-03-04T05:06:00Z" || n1.Label != "workstation-1" || n1.Doctor == nil {
		t.Fatalf("node %+v", n1)
	}

	// An identical re-push is accepted, refreshes the server's time, and
	// changes nothing else.
	e.clock.Advance(time.Hour)
	if w := e.push(e.admin, first); w.Code != 204 {
		t.Fatalf("identical re-push: %d", w.Code)
	}
	n2, _ := e.getNode("m1")
	if n2.InventoryReceivedAt != "2026-03-04T06:06:07Z" {
		t.Errorf("received_at after the re-push %q", n2.InventoryReceivedAt)
	}
	n2.InventoryReceivedAt, n2.LastSeen = n1.InventoryReceivedAt, n1.LastSeen
	if mustJSON(t, n2) != mustJSON(t, n1) {
		t.Errorf("an identical re-push changed the document:\n%s\n%s", mustJSON(t, n2), mustJSON(t, n1))
	}
	if e.rows() != 1 {
		t.Fatalf("rows %d", e.rows())
	}

	// A different document replaces the old one entirely: no merging.
	e.clock.Advance(time.Hour)
	second := pushDoc("m1")
	second.Label = ""
	second.Doctor = nil
	second.Inventory.Repos = second.Inventory.Repos[:1]
	second.Inventory.Overlays = nil
	second.Inventory.UpdateCheck = nil
	second.Inventory.OS = "windows"
	second.Inventory.CollectedAt = "2026-03-04T07:00:00Z"
	e.mustPush(second)
	n3, _ := e.getNode("m1")
	if n3.Label != "" || n3.Doctor != nil || len(n3.Inventory.Repos) != 1 || len(n3.Inventory.Overlays) != 0 ||
		n3.Inventory.UpdateCheck != nil || n3.Inventory.OS != "windows" || n3.InventoryReceivedAt != "2026-03-04T07:06:07Z" {
		t.Fatalf("not last-writer-wins: %s", mustJSON(t, n3))
	}
	// And back.
	e.mustPush(first)
	if n4, _ := e.getNode("m1"); n4.Label != "workstation-1" || n4.Doctor == nil || n4.Inventory.OS != "linux" {
		t.Fatalf("not last-writer-wins on the way back: %s", mustJSON(t, n4))
	}
	if e.rows() != 1 {
		t.Fatalf("rows %d", e.rows())
	}
}

// TestWakeEvent: a first push and every change publish the fleet-nodes type
// and the machine id, and nothing else; an identical re-push does not.
func TestWakeEvent(t *testing.T) {
	e := newEnv(t)
	want := func(label string, events [][2]string, n int) {
		t.Helper()
		if len(events) != n {
			t.Fatalf("%s: events %v, want %d", label, events, n)
		}
		for _, ev := range events {
			if ev != [2]string{cockpitapi.StreamEventFleetNodes, "wake-m"} {
				t.Fatalf("%s: event %v: only the type and the machine id", label, ev)
			}
		}
	}
	d := pushDoc("wake-m")
	e.mustPush(d)
	want("first push", e.pub.take(), 1)

	e.mustPush(d)
	want("identical re-push", e.pub.take(), 0)

	e.clock.Advance(time.Hour)
	e.mustPush(d)
	want("identical re-push an hour later", e.pub.take(), 0)

	d2 := d
	doc := *d.Doctor
	doc.Checks = append([]cockpitapi.DoctorCheck(nil), d.Doctor.Checks...)
	doc.Checks[1].Status = cockpitapi.DoctorStatusFail
	d2.Doctor = &doc
	e.mustPush(d2)
	want("doctor change", e.pub.take(), 1)

	d3 := d2
	d3.Label = "renamed"
	e.mustPush(d3)
	want("label change", e.pub.take(), 1)

	d4 := d3
	d4.Doctor = nil
	e.mustPush(d4)
	want("doctor removed", e.pub.take(), 1)

	d5 := d4
	d5.Inventory.CollectedAt = "2026-03-04T09:00:00Z"
	e.mustPush(d5)
	want("collected_at moved (a real heartbeat)", e.pub.take(), 1)

	// Refused pushes publish nothing.
	bad := d5
	bad.Label = "no good"
	e.push(e.admin, bad)
	e.push(e.read, d5)
	want("refused", e.pub.take(), 0)
}

func TestRowCap(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < maxNodes; i++ {
		d := pushDoc("fleet-" + itoa(i))
		d.Inventory.Repos, d.Doctor = d.Inventory.Repos[:1], nil
		e.mustPush(d)
	}
	if e.rows() != maxNodes {
		t.Fatalf("rows %d", e.rows())
	}
	e.pub.take()
	over := e.push(e.admin, pushDoc("one-too-many"))
	if over.Code != http.StatusConflict {
		t.Fatalf("the %dth machine: %d %s", maxNodes+1, over.Code, over.Body.String())
	}
	if b := errorBody(t, over); !strings.Contains(b.Hint, itoa(maxNodes)) {
		t.Errorf("hint %q does not state the cap", b.Hint)
	}
	if e.rows() != maxNodes || len(e.pub.take()) != 0 {
		t.Fatalf("the refused push wrote or published")
	}
	if _, code := e.getNode("one-too-many"); code != 404 {
		t.Fatalf("the refused machine is stored: %d", code)
	}
	// Control: a machine already stored still updates at the cap.
	upd := pushDoc("fleet-7")
	upd.Label = "still-works"
	if w := e.push(e.admin, upd); w.Code != 204 {
		t.Fatalf("update at the cap: %d %s", w.Code, w.Body.String())
	}
	if n, _ := e.getNode("fleet-7"); n.Label != "still-works" {
		t.Fatalf("update at the cap not stored")
	}
	// A per-machine token at the cap is refused the same way.
	if w := e.push(e.issue("fresh-bound"), pushDoc("")); w.Code != 409 {
		t.Fatalf("a bound machine at the cap: %d", w.Code)
	}
}

func TestReadsAreDeterministicAndTimesUTC(t *testing.T) {
	e := newEnv(t)
	for _, id := range []string{"mb", "ma", "Mc", "m.d", "m-e", "m_f"} {
		e.mustPush(pushDoc(id))
		e.clock.Advance(time.Minute)
	}
	var got []string
	for _, n := range e.list() {
		got = append(got, n.MachineID)
	}
	// Byte-wise order by machine_id.
	if want := "Mc,m-e,m.d,m_f,ma,mb"; strings.Join(got, ",") != want {
		t.Fatalf("order %v, want %s", got, want)
	}
	a := e.do(req{method: "GET", path: cockpitapi.RouteFleetNodes, bearer: e.read}).Body.String()
	b := e.do(req{method: "GET", path: cockpitapi.RouteFleetNodes, bearer: e.read}).Body.String()
	if a != b {
		t.Fatalf("two reads differ")
	}
	// An empty server lists an empty array, not null.
	e2 := newEnv(t)
	if body := strings.TrimSpace(e2.do(req{method: "GET", path: cockpitapi.RouteFleetNodes, bearer: e2.read}).Body.String()); body != `{"nodes":[]}` {
		t.Fatalf("empty list %s", body)
	}

	// Timestamps from a machine in another zone are stored and served in UTC.
	d := pushDoc("zone")
	d.Inventory.CollectedAt = "2026-03-04T07:06:00+02:00"
	d.Doctor.GeneratedAt = "2026-03-04T05:05:00.250-03:00"
	e.mustPush(d)
	n, _ := e.getNode("zone")
	if n.Inventory.CollectedAt != "2026-03-04T05:06:00Z" || n.Doctor.GeneratedAt != "2026-03-04T08:05:00.25Z" {
		t.Fatalf("not UTC: %s %s", n.Inventory.CollectedAt, n.Doctor.GeneratedAt)
	}
	for _, ts := range []string{n.LastSeen, n.InventoryReceivedAt} {
		if _, err := time.Parse(time.RFC3339, ts); err != nil || !strings.HasSuffix(ts, "Z") {
			t.Errorf("timestamp %q is not RFC 3339 UTC", ts)
		}
	}
}

func TestGetOneAndUnknownMachine(t *testing.T) {
	e := newEnv(t)
	e.mustPush(pushDoc("host:1@site+a~b"))
	// The machine id is path-escaped by the caller.
	n, code := e.getNode(url.PathEscape("host:1@site+a~b"))
	if code != 200 || n.MachineID != "host:1@site+a~b" {
		t.Fatalf("escaped id: %d %+v", code, n)
	}
	for _, id := range []string{"nobody", "host", "Host:1@site+a~b", "bad%20id", "%2e%2e", "a%2Fb"} {
		w := e.do(req{method: "GET", path: cockpitapi.RouteFleetNodes + "/" + id, bearer: e.read})
		if w.Code != 404 {
			t.Errorf("%s: %d, want 404", id, w.Code)
			continue
		}
		errorBody(t, w)
	}
}

// TestLastSeenCombinesContactAndPush: the later of the machine's latest
// contact and its latest accepted push; a machine that has made contact and
// never pushed is a node without an inventory.
func TestLastSeenCombinesContactAndPush(t *testing.T) {
	fc := &fakeContacts{}
	e := newEnv(t, withContacts(fc))
	pushedAt := e.clock.Now() // 2026-03-04T05:06:07Z
	e.mustPush(pushDoc("m1"))
	e.mustPush(pushDoc("m2"))

	// No contact is known: last_seen is the push.
	n, _ := e.getNode("m1")
	if n.LastSeen != "2026-03-04T05:06:07Z" || n.InventoryReceivedAt != n.LastSeen {
		t.Fatalf("no contact: %s", mustJSON(t, n))
	}
	// A contact later than the push wins; one earlier does not.
	fc.set("m1", pushedAt.Add(90*time.Minute))
	fc.set("m2", pushedAt.Add(-time.Hour))
	n1, _ := e.getNode("m1")
	n2, _ := e.getNode("m2")
	if n1.LastSeen != "2026-03-04T06:36:07Z" || n1.InventoryReceivedAt != "2026-03-04T05:06:07Z" {
		t.Errorf("later contact: %s", mustJSON(t, n1))
	}
	if n2.LastSeen != "2026-03-04T05:06:07Z" {
		t.Errorf("earlier contact: %s", mustJSON(t, n2))
	}
	// A later push wins over an older contact.
	e.clock.Advance(3 * time.Hour)
	e.mustPush(pushDoc("m1"))
	if n, _ := e.getNode("m1"); n.LastSeen != "2026-03-04T08:06:07Z" {
		t.Errorf("later push: %s", mustJSON(t, n))
	}
	// The list reports the same.
	for _, ln := range e.list() {
		one, _ := e.getNode(ln.MachineID)
		if ln.LastSeen != one.LastSeen {
			t.Errorf("%s: list %s, one %s", ln.MachineID, ln.LastSeen, one.LastSeen)
		}
	}
	// A machine that made contact and never pushed: a node with no inventory.
	fc.set("silent", pushedAt.Add(time.Minute))
	var ids []string
	for _, ln := range e.list() {
		ids = append(ids, ln.MachineID)
	}
	if strings.Join(ids, ",") != "m1,m2,silent" {
		t.Fatalf("list %v", ids)
	}
	s, code := e.getNode("silent")
	if code != 200 || s.LastSeen != "2026-03-04T05:07:07Z" || s.Inventory != nil || s.Doctor != nil || s.InventoryReceivedAt != "" || s.Label != "" {
		t.Fatalf("contact-only node: %d %s", code, mustJSON(t, s))
	}
	raw := e.do(req{method: "GET", path: cockpitapi.RouteFleetNodes + "/silent", bearer: e.read}).Body.String()
	for _, absent := range []string{"inventory", "doctor", "label"} {
		if strings.Contains(raw, absent) {
			t.Errorf("contact-only node carries %q: %s", absent, raw)
		}
	}
	// A contacts failure is a 500 (a 503 when the database was out of time),
	// never a node list with silently stale times.
	for _, c := range []struct {
		err  error
		want int
	}{{errors.New("contacts down"), 500}, {context.DeadlineExceeded, 503}} {
		fc.mu.Lock()
		fc.err = c.err
		fc.mu.Unlock()
		for _, p := range []string{cockpitapi.RouteFleetNodes, cockpitapi.RouteFleetNodes + "/m1"} {
			w := e.do(req{method: "GET", path: p, bearer: e.read})
			if w.Code != c.want {
				t.Errorf("contacts failure %v on %s: %d, want %d", c.err, p, w.Code, c.want)
			}
			errorBody(t, w)
		}
	}
}

// TestLastSeenFromTheSessionsLane is the real seam: a per-machine token's use
// is a contact (from memory, and from the database after a restart); the
// shared machine token, the admin token and a session name no machine.
func TestLastSeenFromTheSessionsLane(t *testing.T) {
	e := newEnv(t)
	tok := e.issue("seam-m")
	before := time.Now().Add(-time.Second)
	if w := e.push(tok, pushDoc("")); w.Code != 204 {
		t.Fatalf("push: %d", w.Code)
	}
	// The test clock stands in for the nodes lane only: move the push into
	// the past so the token's later use is the one last_seen shows.
	if _, err := e.db.Unguarded().Exec("UPDATE nodes_inventory SET received_at = ? WHERE machine_id = 'seam-m'", before.Add(-time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if w := e.do(req{method: "GET", path: cockpitapi.RouteFleetNodes, bearer: tok}); w.Code != 200 {
		t.Fatalf("get: %d", w.Code)
	}
	after := time.Now().Add(time.Second)
	n, _ := e.getNode("seam-m")
	got, err := time.Parse(time.RFC3339, n.LastSeen)
	if err != nil || got.Before(before.Truncate(time.Second)) || got.After(after) {
		t.Fatalf("last_seen %s is not the token's recent use (%s..%s)", n.LastSeen, before, after)
	}
	if n.LastSeen == n.InventoryReceivedAt {
		t.Fatalf("last_seen equals the older push: the token's use was not read: %s", mustJSON(t, n))
	}

	// Other credentials name no machine: a use of them makes no node.
	e.do(req{method: "GET", path: cockpitapi.RouteFleetNodes, bearer: e.admin})
	e.do(req{method: "GET", path: cockpitapi.RouteFleetNodes, bearer: e.mach})
	e.do(req{method: "GET", path: cockpitapi.RouteFleetNodes, cookie: e.signIn()})
	if l := e.list(); len(l) != 1 {
		t.Fatalf("static tokens and sessions created nodes: %v", mustJSON(t, l))
	}

	// After a restart the use is read from the database (the final flush).
	e.restart()
	n2, code := e.getNode("seam-m")
	if code != 200 || n2.LastSeen != n.LastSeen {
		t.Fatalf("after a restart last_seen %s (%d), want %s", n2.LastSeen, code, n.LastSeen)
	}
	// A revoked token's contact still happened.
	list, err := e.tokens.List(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatalf("tokens %v %v", list, err)
	}
	if _, err := e.tokens.Revoke(context.Background(), list[0].ID); err != nil {
		t.Fatal(err)
	}
	if n3, _ := e.getNode("seam-m"); n3.LastSeen != n.LastSeen {
		t.Fatalf("after revoke last_seen %s, want %s", n3.LastSeen, n.LastSeen)
	}
}

func TestNoContactsSeamIsNoContacts(t *testing.T) {
	e := newEnv(t, withContacts(nil))
	e.mustPush(pushDoc("m"))
	if n, code := e.getNode("m"); code != 200 || n.LastSeen != n.InventoryReceivedAt {
		t.Fatalf("%d %s", code, mustJSON(t, n))
	}
}

// TestHeldWriteLockAnswers503: a writer elsewhere holds the database; the
// push waits a short, bounded time, then 503 with Retry-After, in the error
// shape, writing nothing; reads still answer; the push succeeds once the lock
// is released.
func TestHeldWriteLockAnswers503(t *testing.T) {
	e := newEnv(t)
	e.mustPush(pushDoc("held"))
	e.pub.take()
	conn, err := e.db.Unguarded().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			_ = conn.Close()
		}
	}
	t.Cleanup(release)
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}

	changed := pushDoc("held")
	changed.Label = "while-locked"
	start := time.Now()
	w := e.push(e.admin, changed)
	took := time.Since(start)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("held lock: %d %s", w.Code, w.Body.String())
	}
	if took < store.WriteTimeout/2 || took > 5*time.Second {
		t.Errorf("the 503 took %s: want about %s, far under the store's 10 s busy timeout", took, store.WriteTimeout)
	}
	if w.Header().Get("Retry-After") != strconv.Itoa(httpapi.BusyRetryAfterSeconds) {
		t.Errorf("Retry-After %q", w.Header().Get("Retry-After"))
	}
	errorBody(t, w)
	if len(e.pub.take()) != 0 {
		t.Errorf("the 503 published")
	}
	// Reads are not blocked by a writer (WAL).
	if n, code := e.getNode("held"); code != 200 || n.Label != "workstation-1" {
		t.Fatalf("read during the lock: %d %s", code, mustJSON(t, n))
	}
	release()
	if w := e.push(e.admin, changed); w.Code != 204 {
		t.Fatalf("after the lock is released: %d %s", w.Code, w.Body.String())
	}
	if n, _ := e.getNode("held"); n.Label != "while-locked" {
		t.Fatalf("the retry was not stored")
	}
}

// TestPersistenceAndMigrationAppliedOnce: documents survive a restart, and
// the nodes migration is recorded once however many times the store opens.
func TestPersistenceAndMigrationAppliedOnce(t *testing.T) {
	e := newEnv(t)
	e.mustPush(pushDoc("keep"))
	before, _ := e.getNode("keep")
	e.restart()
	e.restart()
	after, code := e.getNode("keep")
	if code != 200 || mustJSON(t, after) != mustJSON(t, before) {
		t.Fatalf("after restarts: %d\n%s\n%s", code, mustJSON(t, after), mustJSON(t, before))
	}
	var n int
	if err := e.db.QueryRow("SELECT count(*) FROM schema_migrations WHERE owner = 'nodes'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("nodes migrations recorded %d times (%v)", n, err)
	}
	v, err := store.Versions(context.Background(), e.db)
	if err != nil || v["nodes"] != 1 {
		t.Fatalf("versions %v %v", v, err)
	}
}

func TestMigrationObjectsArePrefixedAndSelfContained(t *testing.T) {
	e := newEnv(t)
	rows, err := e.db.Query("SELECT name, coalesce(sql, '') FROM sqlite_master WHERE name LIKE '%nodes\\_%' ESCAPE '\\'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var name, ddl string
		if err := rows.Scan(&name, &ddl); err != nil {
			t.Fatal(err)
		}
		count++
		if !strings.HasPrefix(name, "nodes_") && !strings.HasPrefix(name, "sqlite_autoindex_nodes_") {
			t.Errorf("object %q is not prefixed nodes_", name)
		}
		for _, other := range []string{"session_", "bus_", "memory_", "stream_"} {
			if strings.Contains(ddl, other) {
				t.Errorf("%s references another lane's table (%s)", name, other)
			}
		}
	}
	if count == 0 {
		t.Fatal("no nodes_ objects found")
	}
}

func TestBindingErrorsAreNeverNotFoundOrUnauthorized(t *testing.T) {
	// The kit reads 401/403 as a refused credential and 404 as "not served":
	// a refusal of the document must be 400, never 404 or 401.
	for _, err := range []error{&auth.MachineIDError{}, &auth.MachineIDError{Claimed: "x y"}} {
		if auth.BindingStatus(err) != 400 {
			t.Fatalf("%v", err)
		}
	}
}

// TestContactOnlyNodesNeedAnActiveToken: a machine that has never
// pushed is listed only while it holds an unrevoked token; a revoked token's
// contact still feeds last_seen of a machine that has an inventory row.
func TestContactOnlyNodesNeedAnActiveToken(t *testing.T) {
	fc := &fakeContacts{}
	e := newEnv(t, withContacts(fc))
	base := e.clock.Now()
	fc.set("active-silent", base.Add(time.Minute))
	fc.setRevoked("revoked-silent", base.Add(2*time.Minute))
	e.mustPush(pushDoc("revoked-pushed"))
	fc.setRevoked("revoked-pushed", base.Add(3*time.Hour))

	var ids []string
	for _, n := range e.list() {
		ids = append(ids, n.MachineID)
	}
	if strings.Join(ids, ",") != "active-silent,revoked-pushed" {
		t.Fatalf("list %v: a machine with only revoked tokens and no inventory must not be listed", ids)
	}
	if w := e.do(req{method: "GET", path: cockpitapi.RouteFleetNodes + "/revoked-silent", bearer: e.read}); w.Code != 404 {
		t.Fatalf("revoked, never pushed: %d, want 404", w.Code)
	}
	if n, code := e.getNode("active-silent"); code != 200 || n.Inventory != nil {
		t.Fatalf("active, never pushed: %d %s", code, mustJSON(t, n))
	}
	// The pushed machine's last_seen still shows its (revoked) token's contact.
	if n, _ := e.getNode("revoked-pushed"); n.LastSeen != "2026-03-04T08:06:07Z" {
		t.Fatalf("last_seen %s: the revoked token's contact was dropped", n.LastSeen)
	}
}

// TestRevokingTheOnlyTokenRemovesAContactOnlyNode: the same rule through the
// real sessions lane.
func TestRevokingTheOnlyTokenRemovesAContactOnlyNode(t *testing.T) {
	e := newEnv(t)
	tok := e.issue("silent")
	if w := e.do(req{method: "GET", path: cockpitapi.RouteMeta, bearer: tok}); w.Code != 200 {
		t.Fatalf("meta %d", w.Code)
	}
	if _, code := e.getNode("silent"); code != 200 {
		t.Fatalf("a machine with a used active token is not listed: %d", code)
	}
	list, err := e.tokens.List(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatalf("%v %v", list, err)
	}
	if _, err := e.tokens.Revoke(context.Background(), list[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, code := e.getNode("silent"); code != 404 {
		t.Fatalf("after revoking its only token: %d, want 404", code)
	}
	if l := e.list(); len(l) != 0 {
		t.Fatalf("list %s", mustJSON(t, l))
	}
	// A new token makes it a node again (it has made contact before).
	tok2 := e.issue("silent")
	_ = tok2
	if _, code := e.getNode("silent"); code != 200 {
		t.Fatalf("after issuing a new token: %d, want 200", code)
	}
}

// TestForget: the operator's operation frees a machine slot; it touches only
// the named machine.
func TestForget(t *testing.T) {
	e := newEnv(t)
	e.mustPush(pushDoc("a"))
	e.mustPush(pushDoc("b"))
	ctx := context.Background()
	if ok, err := Forget(ctx, e.db, "nobody"); err != nil || ok {
		t.Fatalf("forgetting an unknown machine: %v %v", ok, err)
	}
	if e.rows() != 2 {
		t.Fatalf("rows %d", e.rows())
	}
	if ok, err := Forget(ctx, e.db, "a"); err != nil || !ok {
		t.Fatalf("forget a: %v %v", ok, err)
	}
	if _, code := e.getNode("a"); code != 404 {
		t.Fatalf("a is still served: %d", code)
	}
	if _, code := e.getNode("b"); code != 200 {
		t.Fatalf("b was forgotten too")
	}
	if ok, _ := Forget(ctx, e.db, "a"); ok {
		t.Fatalf("a was forgotten twice")
	}
	// Negative control: the machine reappears on its next push.
	e.mustPush(pushDoc("a"))
	if _, code := e.getNode("a"); code != 200 {
		t.Fatalf("a did not reappear: %d", code)
	}
}

// TestForgetFreesASlotAtTheCap: at the cap a new machine is refused; after the
// operator forgets one it is accepted.
func TestForgetFreesASlotAtTheCap(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < maxNodes; i++ {
		e.mustPush(pushDoc("fill-" + itoa(i)))
	}
	if w := e.push(e.admin, pushDoc("newcomer")); w.Code != 409 {
		t.Fatalf("at the cap: %d", w.Code)
	}
	if ok, err := Forget(context.Background(), e.db, "fill-3"); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if w := e.push(e.admin, pushDoc("newcomer")); w.Code != 204 {
		t.Fatalf("after forget: %d %s", w.Code, w.Body.String())
	}
	if w := e.push(e.admin, pushDoc("one-more")); w.Code != 409 {
		t.Fatalf("the freed slot was used; the cap holds: %d", w.Code)
	}
}

// TestContactOnlyNodeSize backs the comment on the budget: a machine that only
// made contact is a small node, up to 181 bytes of a list at the longest id.
func TestContactOnlyNodeSize(t *testing.T) {
	fc := &fakeContacts{}
	e := newEnv(t, withContacts(fc))
	id := strings.Repeat("m", 128)
	fc.set(id, e.clock.Now())
	w := e.do(req{method: "GET", path: cockpitapi.RouteFleetNodes, bearer: e.read})
	var l cockpitapi.NodeListResponse
	decode(t, w.Body.Bytes(), &l)
	one, _ := json.Marshal(l.Nodes[0])
	if len(l.Nodes) != 1 || len(one)+1 != 181 { // +1: the comma between nodes
		t.Fatalf("a contact-only node at the longest id is %d bytes in a list, the comment says 181: %s", len(one)+1, one)
	}
}

// TestAReadThatFindsTheDatabaseBusyIsTheSharedAnswer: a list or a single node
// whose read failed because the request's context ended (the server shutting
// down, the client gone), or because the database was out of time, is the one
// busy answer every lane gives (503 with Retry-After, ErrorBody); any other
// failure of the read is a 500.
func TestAReadThatFindsTheDatabaseBusyIsTheSharedAnswer(t *testing.T) {
	fc := &fakeContacts{}
	e := newEnv(t, withContacts(fc))
	e.mustPush(pushDoc("m-1"))
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"context ended": {context.Canceled, 503}, "budget spent": {store.ErrWriteBudget, 503}, "deadline": {context.DeadlineExceeded, 503},
		"other": {errors.New("disk"), 500},
	} {
		fc.err = tc.err
		for _, path := range []string{cockpitapi.RouteFleetNodes, cockpitapi.RouteFleetNodes + "/m-1"} {
			w := e.do(req{method: "GET", path: path, bearer: e.read})
			if w.Code != tc.want {
				t.Errorf("%s: GET %s answered %d, want %d (%s)", name, path, w.Code, tc.want, w.Body.String())
			}
			if tc.want == 503 && w.Header().Get("Retry-After") != strconv.Itoa(httpapi.BusyRetryAfterSeconds) {
				t.Errorf("%s: GET %s: Retry-After %q", name, path, w.Header().Get("Retry-After"))
			}
		}
	}
}
