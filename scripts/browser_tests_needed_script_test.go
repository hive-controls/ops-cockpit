package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests run scripts/browser-tests-needed.sh, the script CI asks whether a
// pull request runs the browser tests. It may say "skip" only when every
// changed file is documentation or a Go test file; anything else, any event
// that is not a pull request, and a list it cannot work out say "run".

// needTools skips without a POSIX shell or git on a developer's machine, and
// fails on CI, where a skip would hide that the script went untested.
func needTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"sh", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			if os.Getenv("CI") != "" {
				t.Fatalf("%s is not available on CI: the script needs a POSIX shell and git", tool)
			}
			t.Skipf("%s is not available: the script needs a POSIX shell and git", tool)
		}
	}
}

// script is the script's path. The test reads the file itself, so that Go's
// test cache sees it as an input: the shell that runs it is another process.
func script(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs("browser-tests-needed.sh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(p); err != nil {
		t.Fatal(err)
	}
	return p
}

// decide runs the script in dir with env added, and returns what it printed
// on standard output.
func decide(t *testing.T, dir, stdin string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("sh", append([]string{script(t)}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = strings.NewReader(stdin)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the script failed: %v\n%s", err, stderr.String())
	}
	t.Logf("why: %s", strings.TrimSpace(stderr.String()))
	return strings.TrimSpace(string(out))
}

func TestBrowserTestsNeededForAList(t *testing.T) {
	needTools(t)
	for _, c := range []struct {
		name, files, want string
	}{
		{"documentation only", "README.md\ndocs/reference.md\nweb/README.md\nLICENSE\n", "false"},
		{"a Go test file only", "internal/webpush/sender_test.go\n", "false"},
		{"documentation and Go tests", "docs/deploy.md\nscripts/conformance_script_test.go\nSECURITY.md\n", "false"},
		{"one web file among documentation", "docs/reference.md\nweb/src/push/NotificationsPanel.tsx\nREADME.md\n", "true"},
		{"a Go file that is not a test", "internal/webpush/sender.go\n", "true"},
		{"go.mod", "go.mod\n", "true"},
		{"go.sum", "go.sum\n", "true"},
		{"a workflow", ".github/workflows/ci.yml\n", "true"},
		{"the Makefile", "Makefile\n", "true"},
		{"a script", "scripts/browser-tests-needed.sh\n", "true"},
		{"a licence below the top", "web/LICENSE\n", "true"},
		{"a docs folder below the top", "web/docs/x.ts\n", "true"},
		{"a name without a newline at the end", "docs/a.md\nweb/index.html", "true"},
		{"an empty list", "", "true"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := decide(t, ".", c.files, nil, "--stdin"); got != c.want {
				t.Fatalf("%q: got %q, want %q", c.files, got, c.want)
			}
		})
	}
}

// TestBrowserTestsNeededFromGit runs the script as CI does, against a small
// repository of its own: a base commit and one branch commit per case.
func TestBrowserTestsNeededFromGit(t *testing.T) {
	needTools(t)
	dir := t.TempDir()
	// The repository's git runs without the user's or the system's settings.
	empty := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	gitEnv := []string{"GIT_CONFIG_GLOBAL=" + empty, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com"}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), gitEnv...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	write("web/src/a.ts", "export const a = 1;\n")
	write("docs/guide.md", "# Guide\n")
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	base := git("rev-parse", "HEAD")

	branch := func(name string, change func()) string {
		t.Helper()
		git("checkout", "-q", "-b", name, base)
		change()
		git("add", "-A")
		git("commit", "-q", "-m", name)
		return git("rev-parse", "HEAD")
	}
	docs := branch("docs", func() { write("docs/guide.md", "# Guide\n\nMore.\n") })
	moved := branch("moved", func() { git("mv", "web/src/a.ts", "docs/a.md") })
	web := branch("web", func() { write("web/src/a.ts", "export const a = 2;\n") })

	for _, c := range []struct {
		name, event, base, head, want string
	}{
		{"a pull request changing documentation only", "pull_request", base, docs, "false"},
		{"a pull request moving a web file into docs/ (both names count)", "pull_request", base, moved, "true"},
		{"a pull request changing a web file", "pull_request", base, web, "true"},
		{"a push to main, whatever changed", "push", base, docs, "true"},
		{"a run started by hand", "workflow_dispatch", base, docs, "true"},
		{"a base that is not in the repository", "pull_request", strings.Repeat("0", 40), docs, "true"},
		{"no base or head given", "pull_request", "", "", "true"},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := append([]string{"EVENT=" + c.event, "BASE=" + c.base, "HEAD=" + c.head}, gitEnv...)
			if got := decide(t, dir, "", env); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}
