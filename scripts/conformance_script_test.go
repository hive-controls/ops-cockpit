package scripts_test

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/testproc"
)

// These tests run scripts/conformance.sh itself, the script CI runs, against
// small stand-ins for the ops-kit source (a module with an
// internal/cockpit/conformance_test.go), and against the real pinned kit. They
// prove what the script promises: it fails, and does not skip, when the kit has
// no suite, when the suite ran no cases, when the environment did not reach
// the suite, or when a case fails; and it never prints a token, on success or
// on failure.

const goMod = "module github.com/hive-controls/ops-kit\n\ngo 1.22\n"

// fakeSuite is the body of a stand-in internal/cockpit/conformance_test.go.
// root reads the URL variable (name is the variable the stand-in looks at), reaches
// the server's /healthz, writes every token it was given to $FAKE_TOKEN_DUMP
// (so the test can look for them in the script's output), and prints them too,
// deliberately, so that only the script's redaction keeps them out of its output.
// Its approvals family runs three cases when the script requires the
// approvals capability (OPSKIT_CONFORMANCE_REQUIRE), as the real suite does
// when the server advertises it, and is skipped otherwise; with
// FAKE_SKIP_APPROVALS_CASE set it skips one of the three.
func fakeSuite(urlVar string, cases int, failAt int) string {
	return fmt.Sprintf(`package cockpit_test

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestCockpitConformance(t *testing.T) {
	url := os.Getenv(%q)
	if url == "" {
		t.Skip("the URL variable is not set")
	}
	resp, err := http.Get(url + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var all []string
	for _, k := range []string{"READ_TOKEN", "MACHINE_TOKEN", "ADMIN_TOKEN", "LOGIN_SECRET"} {
		all = append(all, os.Getenv("OPSKIT_CONFORMANCE_"+k))
	}
	_ = os.WriteFile(os.Getenv("FAKE_TOKEN_DUMP"), []byte(strings.Join(all, "\n")), 0o600)
	fmt.Println("the suite was given:", strings.Join(all, " "))
	for f := 0; f < 2; f++ {
		t.Run(fmt.Sprintf("family%%d", f), func(t *testing.T) {
			for i := 0; i < %d; i++ {
				i := i
				t.Run(fmt.Sprintf("case%%d", i), func(t *testing.T) {
					if i == %d {
						t.Fatalf("case failed, holding %%s", strings.Join(all, " "))
					}
				})
			}
		})
	}
	if strings.Contains(os.Getenv("OPSKIT_CONFORMANCE_REQUIRE"), "approvals") {
		t.Run("approvals", func(t *testing.T) {
			for i := 0; i < 3; i++ {
				i := i
				t.Run(fmt.Sprintf("case%%d", i), func(t *testing.T) {
					if i == 1 && os.Getenv("FAKE_SKIP_APPROVALS_CASE") != "" {
						t.Skip("skipped")
					}
				})
			}
		})
	} else {
		t.Run("approvals", func(t *testing.T) { t.Skip("needs approvals") })
	}
}
`, urlVar, cases, failAt)
}

type runner struct {
	t    *testing.T
	root string
	bin  string
	port string
}

func newRunner(t *testing.T) *runner {
	t.Helper()
	if testing.Short() {
		t.Skip("builds the server and runs scripts/conformance.sh against it: not in -short")
	}
	for _, tool := range []string{"sh", "od", "curl", "mktemp", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not available: the script needs a POSIX shell with od, curl and mktemp", tool)
		}
	}
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	readInputs(t, root)
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	bin := filepath.Join(t.TempDir(), "ops-cockpit"+exe)
	build := exec.Command("go", "build", "-o", bin, "./cmd/ops-cockpit")
	build.Dir = root
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := testproc.CombinedOutput(t, build); err != nil {
		t.Fatalf("building the server: %v\n%s", err, out)
	}
	return &runner{t: t, root: root, bin: bin}
}

// readInputs reads every file of this repository that these tests depend on
// through a child process: the script, go.mod and go.sum (the pinned kit),
// and the Go and embedded files the server is built from. go test caches a
// result against the files the test itself opens, and does not see what
// sh or go build read, so without this a cached pass would outlive a change
// to the script or to the server.
func readInputs(t *testing.T, root string) {
	t.Helper()
	files := []string{
		filepath.Join(root, "scripts", "conformance.sh"),
		filepath.Join(root, "go.mod"),
		filepath.Join(root, "go.sum"),
	}
	list := exec.Command("go", "list", "-deps", "-f",
		`{{if and .Module .Module.Main}}{{.Dir}}|{{join .GoFiles ","}},{{join .IgnoredGoFiles ","}},{{join .EmbedFiles ","}}{{end}}`,
		"./cmd/ops-cockpit")
	list.Dir = root
	out, err := testproc.Output(t, list)
	if err != nil {
		t.Fatalf("listing the server's files: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		dir, names, ok := strings.Cut(strings.TrimSpace(line), "|")
		if !ok {
			continue
		}
		for _, n := range strings.Split(names, ",") {
			if n != "" {
				files = append(files, filepath.Join(dir, filepath.FromSlash(n)))
			}
		}
	}
	for _, f := range files {
		if _, err := os.ReadFile(f); err != nil {
			t.Fatalf("reading %s: %v", f, err)
		}
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return port
}

// run runs the script with a fake kit whose suite file is suite ("" for no
// suite file), and returns its combined output, the tokens the suite saw, and
// whether it succeeded.
func (r *runner) run(suite string, extraEnv ...string) (out string, tokens []string, ok bool) {
	r.t.Helper()
	kit := r.t.TempDir()
	dir := filepath.Join(kit, "internal", "cockpit")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kit, "go.mod"), []byte(goMod), 0o644); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "doc.go"), []byte("package cockpit\n"), 0o644); err != nil {
		r.t.Fatal(err)
	}
	if suite != "" {
		if err := os.WriteFile(filepath.Join(dir, "conformance_test.go"), []byte(suite), 0o644); err != nil {
			r.t.Fatal(err)
		}
	}
	dump := filepath.Join(r.t.TempDir(), "tokens")
	return r.script(kit, dump, extraEnv...)
}

func (r *runner) script(kit, dump string, extraEnv ...string) (string, []string, bool) {
	r.t.Helper()
	cmd := exec.Command("sh", "scripts/conformance.sh")
	cmd.Dir = r.root
	cmd.Env = append(os.Environ(),
		"COCKPIT_BIN="+r.bin,
		"COCKPIT_CONFORMANCE_RACE=0",
		"COCKPIT_CONFORMANCE_PORT="+freePort(r.t),
		"FAKE_TOKEN_DUMP="+dump,
		"GOPROXY=off", "GOTOOLCHAIN=local",
	)
	if kit != "" {
		cmd.Env = append(cmd.Env, "COCKPIT_CONFORMANCE_KIT_DIR="+kit)
	}
	cmd.Env = append(cmd.Env, extraEnv...)
	b, err := testproc.CombinedOutput(r.t, cmd)
	var toks []string
	if raw, rerr := os.ReadFile(dump); rerr == nil {
		toks = strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
	return string(b), toks, err == nil
}

func (r *runner) requireNoTokens(out string, tokens []string) {
	r.t.Helper()
	if len(tokens) != 4 {
		r.t.Fatalf("the suite saw %d token variables, want 4", len(tokens))
	}
	for i, tok := range tokens {
		if len(tok) < 32 {
			r.t.Fatalf("token %d is %q: the script gave the suite no secret", i, tok)
		}
		if strings.Contains(out, tok) {
			r.t.Errorf("the script's output contains token %d in the clear", i)
		}
	}
	if !strings.Contains(out, "***") {
		r.t.Errorf("the output has no redaction mark: the suite printed the tokens and the script did not hide them")
	}
}

func TestScriptPassesAGoodSuiteAndPrintsNoToken(t *testing.T) {
	r := newRunner(t)
	out, tokens, ok := r.run(fakeSuite("OPSKIT_CONFORMANCE_URL", 60, -1))
	if !ok {
		t.Fatalf("a passing suite failed the script:\n%s", out)
	}
	if !strings.Contains(out, "conformance: PASS") || !strings.Contains(out, "123 cases passed") ||
		!strings.Contains(out, "3 approvals cases passed, none skipped") {
		t.Errorf("no pass line with the case count and the approvals count:\n%s", out)
	}
	r.requireNoTokens(out, tokens)
}

// TestScriptWithApprovalsOff: with COCKPIT_CONFORMANCE_APPROVALS=0 the server
// runs without --approvals, the suite is not told to require the capability,
// and the script passes only when the approvals family was skipped.
func TestScriptWithApprovalsOff(t *testing.T) {
	r := newRunner(t)
	out, _, ok := r.run(fakeSuite("OPSKIT_CONFORMANCE_URL", 60, -1), "COCKPIT_CONFORMANCE_APPROVALS=0")
	if !ok {
		t.Fatalf("a passing suite failed the script with approvals off:\n%s", out)
	}
	if !strings.Contains(out, "120 cases passed") || !strings.Contains(out, "the approvals family was skipped") {
		t.Errorf("no pass line with the case count and the skipped family:\n%s", out)
	}
}

// TestScriptFailsWhenAnApprovalsCaseIsSkipped: with approvals on, one skipped
// approvals case fails the run, even though every other case passed.
func TestScriptFailsWhenAnApprovalsCaseIsSkipped(t *testing.T) {
	r := newRunner(t)
	out, _, ok := r.run(fakeSuite("OPSKIT_CONFORMANCE_URL", 60, -1), "FAKE_SKIP_APPROVALS_CASE=1")
	if ok {
		t.Fatalf("a run with a skipped approvals case passed the script:\n%s", out)
	}
	if !strings.Contains(out, "an approvals case was skipped") {
		t.Errorf("the failure does not name the skipped approvals case:\n%s", out)
	}
}

func TestScriptFailsWhenACaseFailsAndPrintsNoToken(t *testing.T) {
	r := newRunner(t)
	out, tokens, ok := r.run(fakeSuite("OPSKIT_CONFORMANCE_URL", 60, 7))
	if ok {
		t.Fatalf("a failing suite passed the script:\n%s", out)
	}
	if !strings.Contains(out, "---- server log") {
		t.Errorf("a failure does not print the server log:\n%s", out)
	}
	r.requireNoTokens(out, tokens)
}

func TestScriptFailsWhenTheSuiteRanZeroCases(t *testing.T) {
	r := newRunner(t)
	// Approvals off, so the stand-in's approvals family adds no case either.
	out, _, ok := r.run(fakeSuite("OPSKIT_CONFORMANCE_URL", 0, -1), "COCKPIT_CONFORMANCE_APPROVALS=0")
	if ok {
		t.Fatalf("a suite that ran no cases passed:\n%s", out)
	}
	if !strings.Contains(out, "only 0 cases passed") {
		t.Errorf("not refused for its case count:\n%s", out)
	}
}

func TestScriptFailsWhenTheURLNeverReachedTheSuite(t *testing.T) {
	r := newRunner(t)
	// The stand-in reads another variable, as a kit that renamed it would.
	out, _, ok := r.run(fakeSuite("OPSKIT_CONFORMANCE_SERVER", 60, -1))
	if ok {
		t.Fatalf("a suite that skipped itself passed:\n%s", out)
	}
	if !strings.Contains(out, "skipped") && !strings.Contains(out, "no pass line") {
		t.Errorf("not refused for skipping:\n%s", out)
	}
}

// TestScriptFailsWhenThePortIsTaken: when something already answers on the
// port, the script stops at once. Without that check it would run the suite
// against whatever holds the port (here a stand-in that answers 200 to every
// request), and a server left behind by an earlier run would pass for this one.
func TestScriptFailsWhenThePortIsTaken(t *testing.T) {
	r := newRunner(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	other := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})}
	go func() { _ = other.Serve(ln) }()
	t.Cleanup(func() { _ = other.Close() })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	out, _, ok := r.run(fakeSuite("OPSKIT_CONFORMANCE_URL", 60, -1), "COCKPIT_CONFORMANCE_PORT="+port)
	if ok {
		t.Fatalf("the script passed against a port another server holds:\n%s", out)
	}
	if !strings.Contains(out, "is already in use") || strings.Contains(out, "serving on") {
		t.Errorf("not refused at once for the taken port:\n%s", out)
	}
}

func TestScriptFailsWhenTheKitHasNoSuite(t *testing.T) {
	r := newRunner(t)
	out, _, ok := r.run("")
	if ok {
		t.Fatalf("a kit with no suite passed:\n%s", out)
	}
	if !strings.Contains(out, "has no conformance suite") {
		t.Errorf("not refused for the missing suite:\n%s", out)
	}
}

// TestScriptFailsOnThePinnedKitWhenItHasNoSuite is the old-pin proof: with no
// kit directory given, the script reads the ops-kit commit go.mod pins, and
// fails, naming the pin, for as long as that kit has no conformance suite. It
// stops being a failure on its own when the pin moves to a kit that has one,
// and then the test checks the other way round (the script finds the suite).
func TestScriptFailsOnThePinnedKitWhenItHasNoSuite(t *testing.T) {
	r := newRunner(t)
	dir, err := testproc.Output(t, exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/hive-controls/ops-kit"))
	if err != nil {
		t.Skipf("the pinned ops-kit module is not in the module cache: %v", err)
	}
	has, _ := filepath.Glob(filepath.Join(strings.TrimSpace(string(dir)), "internal", "cockpit", "conformance*_test.go"))
	out, _, ok := r.script("", filepath.Join(t.TempDir(), "tokens"))
	if len(has) == 0 {
		if ok || !strings.Contains(out, "has no conformance suite") || !strings.Contains(out, "bump the go.mod pin") {
			t.Fatalf("the pinned kit has no suite, but the script did not refuse it for that (ok=%v):\n%s", ok, out)
		}
		return
	}
	if strings.Contains(out, "has no conformance suite") {
		t.Fatalf("the pinned kit has a suite and the script did not find it:\n%s", out)
	}
}
