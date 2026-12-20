package nodes

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// refused pushes a mutated document and expects a 400 that names field, with
// nothing stored and none of the leaks in the answer.
func (e *env) refused(t *testing.T, bearer, body, field string, leaks ...string) {
	t.Helper()
	before := e.rows()
	w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: body, bearer: bearer})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400: %.300s", w.Code, w.Body.String())
	}
	b := errorBody(t, w)
	if field != "" && !strings.Contains(b.Error, field) {
		t.Errorf("message %q does not name %q", b.Error, field)
	}
	for _, leak := range leaks {
		if strings.Contains(w.Body.String(), leak) {
			t.Errorf("the answer echoes %q: %s", leak, w.Body.String())
		}
	}
	if e.rows() != before {
		t.Fatalf("a refused push stored a row")
	}
}

// TestPathsAndFreeTextAreRefusedInEveryStringField is the privacy boundary
// (ADR-0007 Decision 6): the server holds it whatever a client sends. Each
// case is a value that was stored before the table existed.
func TestPathsAndFreeTextAreRefusedInEveryStringField(t *testing.T) {
	e := newEnv(t)
	bound := e.issue("priv")
	doc := func(f func(*cockpitapi.NodePushRequest)) string {
		d := pushDoc("priv")
		f(&d)
		return mustJSON(t, d)
	}
	cases := []struct {
		field string
		bad   string
		set   func(d *cockpitapi.NodePushRequest, v string)
	}{
		{"inventory.os", "/home/user/.config", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.OS = v }},
		{"inventory.os", "Linux", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.OS = v }},
		{"inventory.arch", `\\server\share\user`, func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.Arch = v }},
		{"inventory.commit", `C:\Users\user\repo`, func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.Commit = v }},
		{"inventory.commit", "a commit message user wrote", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.Commit = v }},
		{"inventory.opskit_version", "/opt/user/opskit", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.OpskitVersion = v }},
		{"inventory.update_check.latest_version", "/srv/user/x", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.UpdateCheck.LatestVersion = v }},
		{"inventory.update_check.current_version", `D:\user`, func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.UpdateCheck.CurrentVersion = v }},
		{"inventory.update_check.release_url", "ftp://h/x", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.UpdateCheck.ReleaseURL = v }},
		{"inventory.update_check.release_url", "javascript:alert(1)", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.UpdateCheck.ReleaseURL = v }},
		{"inventory.update_check.release_url", "http://h/x", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.UpdateCheck.ReleaseURL = v }},
		{"inventory.update_check.release_url", "file:///home/user/x", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.UpdateCheck.ReleaseURL = v }},
		{"inventory.update_check.release_url", "https://user:pw@h/x", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.UpdateCheck.ReleaseURL = v }},
		{"inventory.update_check.release_url", "https:///x", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.UpdateCheck.ReleaseURL = v }},
		{"inventory.overlays[0].head_commit", "/home/user/overlay", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.Overlays[0].HeadCommit = v }},
		{"inventory.overlays[0].head_commit", "ABCDEF1", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.Overlays[0].HeadCommit = v }},
		{"inventory.repos[0].projection", "~/src/user-secret", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.Repos[0].Projection = v }},
		{"doctor.checks[0].id", `C:\Users\user\AppData\x`, func(d *cockpitapi.NodePushRequest, v string) { d.Doctor.Checks[0].ID = v }},
		{"doctor.checks[0].id", "Cockpit.Contract", func(d *cockpitapi.NodePushRequest, v string) { d.Doctor.Checks[0].ID = v }},
		{"doctor.checks[1].status", "fail: cannot read /home/user/.ssh/id", func(d *cockpitapi.NodePushRequest, v string) { d.Doctor.Checks[1].Status = v }},
		{"doctor.checks[1].status", "FAIL", func(d *cockpitapi.NodePushRequest, v string) { d.Doctor.Checks[1].Status = v }},
		{"doctor.checks[1].mechanism", "user user at /Users/user", func(d *cockpitapi.NodePushRequest, v string) { d.Doctor.Checks[1].Mechanism = v }},
		{"inventory.collected_at", "2026-03-04T05:06:00Z at /home/user", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.CollectedAt = v }},
		{"doctor.generated_at", "now, from /home/user", func(d *cockpitapi.NodePushRequest, v string) { d.Doctor.GeneratedAt = v }},
		{"label", "user's laptop", func(d *cockpitapi.NodePushRequest, v string) { d.Label = v }},
	}
	for _, c := range cases {
		t.Run(c.field+" "+c.bad, func(t *testing.T) {
			e.refused(t, bound, doc(func(d *cockpitapi.NodePushRequest) { c.set(d, c.bad) }), c.field, "user", "/home", `C:\`, "ftp:", "javascript")
		})
	}
	// Controls: the same fields hold real values, and the push is accepted.
	t.Run("control: the document with real values", func(t *testing.T) {
		if w := e.push(bound, pushDoc("priv")); w.Code != 204 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	})
}

// TestRealKitValuesPass: what the shipped kit really sends is accepted, so the
// closed shapes do not lock out a real machine.
func TestRealKitValuesPass(t *testing.T) {
	e := newEnv(t)
	bound := e.issue("kit-machine")
	versions := []string{"dev", "v0.1.0", "0.1.0", "v0.1.0-rc1", "v0.1.0-rc1-4-g283bfbd", "v0.1.0-rc1-4-g283bfbd-dirty", "1.2.3+build.5", "283bfbd"}
	commits := []string{"none", "283bfbd", "0123456789abcdef0123456789abcdef01234567", "abcd"}
	platforms := [][2]string{{"linux", "amd64"}, {"linux", "arm64"}, {"darwin", "arm64"}, {"windows", "amd64"}, {"freebsd", "riscv64"}, {"linux", "ppc64le"}, {"linux", "386"}, {"linux", "s390x"}}
	// Every check id the kit's doctor emits (ops-kit internal/doctor and
	// internal/cockpit), with every status and mechanism it has.
	ids := []string{"budget.mcp_tools", "budget.packs", "budget.rules", "canary.secrets", "cockpit.handshake", "cockpit.node_push",
		"cockpit.secrets", "daemon.legacy_relay", "daemon.service", "daemon.spool", "denylist.repo", "docs.lint", "git.symlinks",
		"gitgate.hooks", "harness.claude", "harness.codex", "hooks.wiring", "rules.reachability", "rules.refs", "rules.size",
		"stray.harness_files", "sync.drift"}
	statuses := []string{cockpitapi.DoctorStatusPass, cockpitapi.DoctorStatusWarn, cockpitapi.DoctorStatusFail, cockpitapi.DoctorStatusSkip}
	mechanisms := []string{"", cockpitapi.MechanismAbsent, cockpitapi.MechanismPresentInert, cockpitapi.MechanismArmed, cockpitapi.MechanismLive}
	push := func(t *testing.T, d cockpitapi.NodePushRequest) {
		t.Helper()
		if w := e.push(bound, d); w.Code != 204 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	for _, v := range versions {
		for _, c := range commits {
			d := pushDoc("")
			d.Inventory.OpskitVersion, d.Inventory.Commit = v, c
			d.Inventory.UpdateCheck.CurrentVersion, d.Inventory.UpdateCheck.LatestVersion = v, v
			push(t, d)
		}
	}
	for _, p := range platforms {
		d := pushDoc("")
		d.Inventory.OS, d.Inventory.Arch = p[0], p[1]
		push(t, d)
	}
	d := pushDoc("")
	d.Doctor.Checks = nil
	for i, id := range ids {
		d.Doctor.Checks = append(d.Doctor.Checks, cockpitapi.DoctorCheck{ID: id, Status: statuses[i%len(statuses)], Mechanism: mechanisms[i%len(mechanisms)]})
	}
	for _, s := range statuses {
		for _, m := range mechanisms {
			d.Doctor.Checks = append(d.Doctor.Checks, cockpitapi.DoctorCheck{ID: "cockpit.contract", Status: s, Mechanism: m})
		}
	}
	d.Doctor.Summary.Total = len(d.Doctor.Checks)
	push(t, d)
	for _, slug := range []string{"example-repo", "repo_1.x", "café-repo", "日本語", "a b", "CamelCase", "می\u200cخواهم", "family\u200d\U0001F468\u200d\U0001F469", "a\u200cb"} { // the kit allows any name without a separator
		d := pushDoc("")
		d.Inventory.Repos[0].Slug = slug
		d.Inventory.Overlays[0].Name = slug
		push(t, d)
	}
	for _, proj := range []string{"", "local", "committed", "claude"} {
		d := pushDoc("")
		d.Inventory.Repos[0].Projection = proj
		push(t, d)
	}
	for _, hc := range []string{"", "abc1234", "0123456789abcdef0123456789abcdef01234567"} {
		d := pushDoc("")
		d.Inventory.Overlays[0].HeadCommit = hc
		push(t, d)
	}
}

// TestKitGoldenBodiesAreAccepted pushes the kit's own golden request bodies
// (cockpitapi/testdata/types.golden, copied byte for byte) unchanged.
func TestKitGoldenBodiesAreAccepted(t *testing.T) {
	raw, err := os.ReadFile("testdata/kit-golden-push.txt")
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	bound := e.issue("m1")
	n := 0
	for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		name, body, ok := strings.Cut(line, "\t")
		if !ok {
			t.Fatalf("bad golden line %q", line)
		}
		n++
		t.Run(name, func(t *testing.T) {
			w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: body, bearer: bound})
			if w.Code != http.StatusNoContent {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
			got, code := e.getNode("m1")
			if code != 200 || got.Inventory == nil {
				t.Fatalf("not stored: %d", code)
			}
			if name == "NodePushRequestFull" && (got.Label != "workstation-a" || got.Doctor == nil || len(got.Doctor.Checks) != 2 ||
				got.Inventory.Repos[0].Slug != "example-repo" || got.Inventory.Overlays[0].HeadCommit != "abc1234") {
				t.Fatalf("stored node %s", mustJSON(t, got))
			}
		})
	}
	if n != 2 {
		t.Fatalf("%d golden bodies, want 2", n)
	}
}

// TestKitGoldenCopyMatchesTheModule keeps the copy honest: with the go tool
// on PATH it compares the copy with the pinned module's file.
func TestKitGoldenCopyMatchesTheModule(t *testing.T) {
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool on PATH (a cross-compiled test binary); the copy is checked wherever go is")
	}
	out, err := exec.Command(goTool, "list", "-m", "-f", "{{.Dir}}", "github.com/hive-controls/ops-kit").Output()
	if err != nil {
		t.Skipf("module directory not available: %v", err)
	}
	golden, err := os.ReadFile(strings.TrimSpace(string(out)) + "/cockpitapi/testdata/types.golden")
	if err != nil {
		t.Skipf("golden file not available: %v", err)
	}
	copyRaw, _ := os.ReadFile("testdata/kit-golden-push.txt")
	have := map[string]bool{}
	for _, l := range strings.Split(string(golden), "\n") {
		have[strings.TrimRight(l, "\r")] = true
	}
	for _, l := range strings.Split(strings.TrimRight(string(copyRaw), "\n"), "\n") {
		if !have[l] {
			t.Fatalf("the copied golden line is not in the module's types.golden any more: %.80s", l)
		}
	}
}

// TestEveryContractStringFieldHasARule walks the contract's push types and
// fails when a string field has no shape in the table, so a field added to
// the contract cannot be stored unchecked; and when the table names a field
// the contract does not have.
func TestEveryContractStringFieldHasARule(t *testing.T) {
	paths := stringFieldPaths(reflect.TypeOf(cockpitapi.NodePushRequest{}), func(path string, k reflect.Kind) {
		t.Errorf("contract field %q has kind %s, which the shape coverage walk does not handle: give it a rule and a case", path, k)
	})
	sort.Strings(paths)
	seen := map[string]bool{}
	for _, p := range paths {
		seen[p] = true
		if p == "inventory.machine_id" {
			continue // decided by the token's binding: auth.BindMachine
		}
		if _, ok := shape[p]; !ok {
			t.Errorf("contract string field %q has no rule in the shape table", p)
		}
	}
	for p := range shape {
		if !seen[p] {
			t.Errorf("the shape table names %q, which is not a string field of the contract", p)
		}
	}
	if len(paths) < 15 {
		t.Fatalf("walked %d string fields: %v", len(paths), paths)
	}
}

// stringFieldPaths lists the JSON path of every string in ty ("[]" for a
// slice element). A field of a kind that could carry text the walk cannot see
// (a map, an array, an interface, anything unknown) is reported to unhandled.
func stringFieldPaths(ty reflect.Type, unhandled func(path string, k reflect.Kind)) []string {
	var paths []string
	var walk func(prefix string, ty reflect.Type)
	walk = func(prefix string, ty reflect.Type) {
		switch ty.Kind() {
		case reflect.Pointer:
			walk(prefix, ty.Elem())
		case reflect.Slice:
			walk(prefix+"[]", ty.Elem())
		case reflect.String:
			paths = append(paths, prefix)
		case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
			// numbers and booleans carry no text; the version and count checks cover their range
		case reflect.Struct:
			for i := 0; i < ty.NumField(); i++ {
				f := ty.Field(i)
				name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
				if name == "" || name == "-" {
					unhandled(prefix+"."+f.Name, reflect.Invalid)
					continue
				}
				p := name
				if prefix != "" {
					p = prefix + "." + name
				}
				walk(p, f.Type)
			}
		default:
			unhandled(prefix, ty.Kind())
		}
	}
	walk("", ty)
	return paths
}

// TestShapeWalkReportsKindsItCannotSee is the negative control of the
// coverage walk: a map, an array or an interface in a future contract type is
// reported, not skipped.
func TestShapeWalkReportsKindsItCannotSee(t *testing.T) {
	type future struct {
		Name  string            `json:"name"`
		Extra map[string]string `json:"extra"`
		Pair  [2]string         `json:"pair"`
		Any   any               `json:"any"`
		Ok    []string          `json:"ok"`
		N     int               `json:"n"`
	}
	got := map[string]reflect.Kind{}
	paths := stringFieldPaths(reflect.TypeOf(future{}), func(path string, k reflect.Kind) { got[path] = k })
	if len(got) != 3 || got["extra"] != reflect.Map || got["pair"] != reflect.Array || got["any"] != reflect.Interface {
		t.Fatalf("unhandled kinds %v", got)
	}
	if strings.Join(paths, ",") != "name,ok[]" {
		t.Fatalf("paths %v", paths)
	}
}

// TestHiddenTextAndDotNamesAreRefused: format characters, the replacement
// character, invalid UTF-8 and "." or ".." are refused wherever a name is.
func TestHiddenTextAndDotNamesAreRefused(t *testing.T) {
	e := newEnv(t)
	bound := e.issue("hid")
	doc := func(slug string) string {
		d := pushDoc("hid")
		d.Inventory.Repos[0].Slug = slug
		return mustJSON(t, d)
	}
	for name, slug := range map[string]string{
		"right-to-left override U+202E": "repo\u202etxt.exe", "isolate U+2066": "\u2066repo", "zero width space U+200B": "re\u200bpo",
		"byte order mark U+FEFF": "\ufeffrepo", "soft hyphen U+00AD": "re\u00adpo", "tab": "re\tpo", "newline": "re\npo", "DEL": "re\x7fpo",
		"dot": ".", "dot dot": "..", "replacement character": "re\ufffdpo", "slash": "a/b",
	} {
		t.Run(name, func(t *testing.T) { e.refused(t, bound, doc(slug), "inventory.repos[0].slug") })
	}
	// The same rule on an overlay name.
	d := pushDoc("hid")
	d.Inventory.Overlays[0].Name = ".."
	e.refused(t, bound, mustJSON(t, d), "inventory.overlays[0].name")

	// Invalid UTF-8 is refused, not stored with a replacement character.
	valid := doc("alpha")
	for name, body := range map[string]string{
		"a raw byte 0xff in a name":   strings.Replace(valid, "alpha", "al\xffpha", 1),
		"an overlong encoding":        strings.Replace(valid, "alpha", "al\xc0\xafpha", 1),
		"a lone surrogate escape":     strings.Replace(valid, "alpha", `al\ud800pha`, 1),
		"a truncated multi-byte rune": strings.Replace(valid, "alpha", "al\xe2\x82pha", 1),
	} {
		t.Run(name, func(t *testing.T) { e.refused(t, bound, body, "") })
	}
	t.Run("invalid UTF-8 in a value the decoder would skip", func(t *testing.T) {
		e.refused(t, bound, strings.Replace(valid, `"label":"workstation-1"`, "\"label\":\"workstation-1\",\"ignored\":\"\xff\"", 1), "")
	})
	// Controls: ordinary non-ASCII letters are fine, and so is the same body.
	for _, slug := range []string{"alpha", "café", "リポジトリ", "a.b", "a..b", "-x", "a b"} {
		if w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: doc(slug), bearer: bound}); w.Code != 204 {
			t.Errorf("slug %q: %d %s", slug, w.Code, w.Body.String())
		}
	}
	if n, _ := e.getNode("hid"); n.Inventory.Repos[0].Slug != "a b" {
		t.Errorf("the last accepted push was not stored: %s", mustJSON(t, n))
	}
}

// TestBindingRefusalsRepeatNoIdentifier: the refusal of the binding rule is a
// fixed message naming the rule, not the machine ids or the token's id.
func TestBindingRefusalsRepeatNoIdentifier(t *testing.T) {
	e := newEnv(t)
	bound := e.issue("secret-machine-name")
	list, err := e.tokens.List(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("%v %v", list, err)
	}
	cases := []struct {
		name, bearer, machine string
		status                int
	}{
		{"another machine", bound, "other-machine-name", 403},
		{"read token", e.read, "other-machine-name", 403},
		{"malformed id", bound, "bad id here", 400},
		{"admin without an id", e.admin, "", 400},
		{"admin with a malformed id", e.admin, "bad id here", 400},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := e.push(c.bearer, pushDoc(c.machine))
			if w.Code != c.status {
				t.Fatalf("%d, want %d: %s", w.Code, c.status, w.Body.String())
			}
			errorBody(t, w)
			for _, leak := range []string{"secret-machine-name", "other-machine-name", "bad id here", list[0].ID, "does not match"} {
				if strings.Contains(w.Body.String(), leak) {
					t.Errorf("the refusal repeats %q: %s", leak, w.Body.String())
				}
			}
		})
	}
}

// TestVersionHintSpeaksToTheOperator: the refusal of an unknown version says
// what to do, not what a developer would.
func TestVersionHintSpeaksToTheOperator(t *testing.T) {
	e := newEnv(t)
	bound := e.issue("v")
	d := pushDoc("")
	d.Inventory.Version = 2
	w := e.push(bound, d)
	b := errorBody(t, w)
	if w.Code != 400 || !strings.Contains(b.Hint, "does not understand inventory version 2") || !strings.Contains(b.Hint, "upgrade the Cockpit server") {
		t.Fatalf("%d %+v", w.Code, b)
	}
	d = pushDoc("")
	d.Doctor.SchemaVersion = 9
	b = errorBody(t, e.push(bound, d))
	if !strings.Contains(b.Hint, "doctor schema 9") || !strings.Contains(b.Hint, "upgrade") {
		t.Fatalf("%+v", b)
	}
}

// TestReleaseURLShape: the host is one of the kit's release hosts, and the
// rest is token segments; every other URL is refused.
func TestReleaseURLShape(t *testing.T) {
	e := newEnv(t)
	bound := e.issue("url")
	push := func(url string) *httptest.ResponseRecorder {
		d := pushDoc("")
		d.Inventory.UpdateCheck.ReleaseURL = url
		return e.push(bound, d)
	}
	for _, bad := range []string{
		"https://192.0.2.23/home/user",                 // an IP literal and a home path
		"https://github.com/x?q=/home/user/my%20notes", // a query with a home path
		"https://[::1]/a/b", "https://203.0.113.5/a/b", // IP literals
		"https://github.com:8443/a/b",                                           // a port
		"https://github.com/a/b#/home/user",                                     // a fragment
		"https://github.com/a/b?",                                               // an empty query
		"https://user:pw@example.com/a/b", "https://github.com@example.com/a/b", // credentials, and a host that only looks listed
		"https://github.com.evil.example/a/b",                  // another host that starts like one
		"https://evilgithub.com/a/b", "https://GitHub.com/a/b", // not exactly a listed host
		"https://raw.githubusercontent.com/a/b",
		"https://github.com", "https://github.com/", "https://github.com//b", "https://github.com/a/b/", // no path, or an empty segment
		"https://github.com/a/../b", "https://github.com/./b", // dot segments
		"https://github.com/a%2Fb", "https://github.com/a%20b", "https://github.com/a b", // escapes and spaces
		"https://github.com/a/b;c", "https://github.com/a/b:c", "https://github.com/a/b@c", "https://github.com/a\\b",
		"github.com/a/b", "HTTPS://github.com/a/b", "https:github.com/a/b", "https:/github.com/a/b", // no scheme, or not exactly https://
		"http://github.com/a/b", "ftp://github.com/a/b", "javascript:alert(1)", "file:///home/user/x", "//github.com/a/b",
		"https://github.com/" + strings.Repeat("a", maxURLBytes),
	} {
		t.Run(bad, func(t *testing.T) {
			w := push(bad)
			if w.Code != 400 || !strings.Contains(errorBody(t, w).Error, "release_url") {
				t.Fatalf("%q: %d %s", bad, w.Code, w.Body.String())
			}
			for _, leak := range []string{"user", "192.0.2"} {
				if strings.Contains(w.Body.String(), leak) {
					t.Errorf("the refusal echoes %q", leak)
				}
			}
		})
	}
	for _, good := range []string{
		"https://github.com/hive-controls/ops-kit/releases/tag/v0.2.0", // the kit's real shape
		"https://github.com/hive-controls/ops-kit/releases/tag/v0.2.0-rc.1",
		"https://github.com/hive-controls/ops-kit/releases/tag/v1.0.0+build.5",
		"https://api.github.com/repos/hive-controls/ops-kit/releases/1", "https://github.com/a",
		"",
	} {
		if w := push(good); w.Code != 204 {
			t.Errorf("%q: %d %s", good, w.Code, w.Body.String())
		}
	}
}

// TestTokenRuledFieldsRefuseHostileInteriorCharacters: every field with a
// token rule refuses a path separator, a drive colon, a space or another
// character inside a value that begins like a real one (a rule that only
// checked the first character would pass all of these).
func TestTokenRuledFieldsRefuseHostileInteriorCharacters(t *testing.T) {
	e := newEnv(t)
	bound := e.issue("interior")
	fields := []struct {
		name, ok string
		set      func(d *cockpitapi.NodePushRequest, v string)
	}{
		{"inventory.opskit_version", "v0.1.0", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.OpskitVersion = v }},
		{"inventory.update_check.current_version", "v0.1.0", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.UpdateCheck.CurrentVersion = v }},
		{"inventory.update_check.latest_version", "v0.2.0", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.UpdateCheck.LatestVersion = v }},
		{"inventory.commit", "283bfbd", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.Commit = v }},
		{"inventory.os", "linux", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.OS = v }},
		{"inventory.arch", "amd64", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.Arch = v }},
		{"inventory.repos[0].projection", "local", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.Repos[0].Projection = v }},
		{"inventory.overlays[0].head_commit", "abc1234", func(d *cockpitapi.NodePushRequest, v string) { d.Inventory.Overlays[0].HeadCommit = v }},
		{"doctor.checks[0].id", "cockpit.contract", func(d *cockpitapi.NodePushRequest, v string) { d.Doctor.Checks[0].ID = v }},
		{"doctor.checks[0].status", "pass", func(d *cockpitapi.NodePushRequest, v string) { d.Doctor.Checks[0].Status = v }},
		{"doctor.checks[0].mechanism", "live", func(d *cockpitapi.NodePushRequest, v string) { d.Doctor.Checks[0].Mechanism = v }},
		{"label", "workstation", func(d *cockpitapi.NodePushRequest, v string) { d.Label = v }},
	}
	hostile := []string{"/", `\`, ":", " ", "@", "?", "#", "%", "*", ";", "|", `"`, "'", "<", ">", "=", "&", "\u202e", "\u200b", "\x00", "\n"}
	for _, f := range fields {
		// Control: the real value is accepted.
		d := pushDoc("")
		f.set(&d, f.ok)
		if w := e.push(bound, d); w.Code != 204 {
			t.Fatalf("%s %q: %d %s", f.name, f.ok, w.Code, w.Body.String())
		}
		for _, h := range hostile {
			value := f.ok[:2] + h + f.ok[2:] // in the middle, after a real start
			d := pushDoc("")
			f.set(&d, value)
			t.Run(f.name+" "+fmt.Sprintf("%q", value), func(t *testing.T) {
				e.refused(t, bound, mustJSON(t, d), f.name)
			})
		}
	}
	// The same, for the two rules that look at more than one character.
	for _, v := range []string{"user/src", "a:b", "none/x", "no ne", "abc/def"} {
		d := pushDoc("")
		d.Inventory.Commit = v
		e.refused(t, bound, mustJSON(t, d), "inventory.commit")
	}
	for _, v := range []string{"user/src", "v1/2", "a:b", "1.0/../x"} {
		d := pushDoc("")
		d.Inventory.OpskitVersion = v
		e.refused(t, bound, mustJSON(t, d), "inventory.opskit_version")
	}
}

// TestCommitIsTheKitsClosedSet: what the kit sends is "none" (its default) or
// git's short or full hash in lower case; nothing else is a commit.
func TestCommitIsTheKitsClosedSet(t *testing.T) {
	e := newEnv(t)
	bound := e.issue("commit")
	for _, ok := range []string{"", "none", "283bfbd", "abcd", strings.Repeat("a", 40), strings.Repeat("0", 64)} {
		d := pushDoc("")
		d.Inventory.Commit = ok
		if w := e.push(bound, d); w.Code != 204 {
			t.Errorf("%q: %d %s", ok, w.Code, w.Body.String())
		}
	}
	for _, bad := range []string{"unknown", "dev", "None", "NONE", "283BFBD", "abc", strings.Repeat("a", 65), "283bfbd-dirty", "g283bfbd", "v0.1.0"} {
		d := pushDoc("")
		d.Inventory.Commit = bad
		e.refused(t, bound, mustJSON(t, d), "inventory.commit")
	}
}

// TestNamesAcceptJoinersAndLabelsRefuseDots: ZWNJ and ZWJ are ordinary in
// names (Persian spelling, emoji); every other format character stays
// refused; "." and ".." are not labels.
func TestNamesAcceptJoinersAndLabelsRefuseDots(t *testing.T) {
	e := newEnv(t)
	bound := e.issue("joiner")
	slug := func(s string) string {
		d := pushDoc("")
		d.Inventory.Repos[0].Slug = s
		return mustJSON(t, d)
	}
	for name, s := range map[string]string{
		"Persian with ZWNJ":      "می\u200cخواهم",
		"ZWNJ alone in a name":   "a\u200cb",
		"emoji family with ZWJ":  "family-\U0001F468\u200d\U0001F469\u200d\U0001F467",
		"ZWJ between letters":    "a\u200db",
		"Devanagari with joiner": "क्\u200dष",
	} {
		if w := e.do(req{method: "POST", path: cockpitapi.RouteFleetNodes, body: slug(s), bearer: bound}); w.Code != 204 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		} else if n, _ := e.getNode("joiner"); n.Inventory.Repos[0].Slug != s {
			t.Errorf("%s: stored as %q, sent as %q", name, n.Inventory.Repos[0].Slug, s)
		}
	}
	for name, s := range map[string]string{
		"zero width space U+200B": "a\u200bb", "word joiner U+2060": "a\u2060b", "byte order mark U+FEFF": "a\ufeffb",
		"soft hyphen U+00AD": "a\u00adb", "left-to-right mark U+200E": "a\u200eb", "right-to-left mark U+200F": "a\u200fb",
		"RLO U+202E": "a\u202eb", "LRI U+2066": "a\u2066b", "FSI U+2068": "a\u2068b", "PDI U+2069": "a\u2069b",
		"tag character U+E0041": "a\U000E0041b", "tag cancel U+E007F": "a\U000E007Fb", "ZWNJ next to a bidi control": "a\u200c\u202eb",
		"invisible separator U+2063": "a\u2063b", "interlinear annotation U+FFF9": "a\ufff9b",
	} {
		t.Run(name, func(t *testing.T) { e.refused(t, bound, slug(s), "inventory.repos[0].slug") })
	}
	for _, l := range []string{".", ".."} {
		d := pushDoc("")
		d.Label = l
		e.refused(t, bound, mustJSON(t, d), "label")
	}
	for _, l := range []string{"a.b", "a..b", ".a", "a.", "...", "-", "_"} {
		d := pushDoc("")
		d.Label = l
		if w := e.push(bound, d); w.Code != 204 {
			t.Errorf("label %q: %d %s", l, w.Code, w.Body.String())
		}
	}
}
