package scripts_test

import (
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/testproc"
)

// The skip rule in scripts/browser-tests-needed.sh is sound only while no file
// it skips can reach the browser. These tests hold that: no file the rule
// matches is embedded in the server or goes into the UI's build, and the
// browser tests run no Go test. The rule is asked of the script itself
// (--matching), so the tests and the script cannot drift apart. Every name is
// found by reading directories in this process, so go test's cache sees a
// file added or removed.

// matching is the part of files (repository paths) the script's rule skips.
func matching(t *testing.T, root string, files []string) []string {
	t.Helper()
	out := decide(t, root, strings.Join(files, "\n")+"\n", nil, "--matching")
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// walk lists the files under dir (a repository path), as repository paths.
func walk(t *testing.T, root, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(dir)), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return rerr
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// embedded lists the files the server embeds (go:embed in its own packages).
func embedded(t *testing.T, root string) []string {
	t.Helper()
	list := exec.Command("go", "list", "-deps", "-f", `{{if and .Module .Module.Main}}{{.Dir}}|{{join .EmbedPatterns ","}}{{end}}`, "./cmd/ops-cockpit")
	list.Dir = root
	out, err := testproc.Output(t, list)
	if err != nil {
		t.Fatalf("listing the server's packages: %v", err)
	}
	var files []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		dir, patterns, ok := strings.Cut(strings.TrimSpace(line), "|")
		if !ok || patterns == "" {
			continue
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range strings.Split(patterns, ",") {
			p = strings.TrimPrefix(p, "all:")
			if strings.ContainsAny(p, "*?[") {
				p = path.Dir(p) // migrations/*.sql: the whole directory
			}
			files = append(files, walk(t, root, path.Join(filepath.ToSlash(rel), p))...)
		}
	}
	return files
}

// importRef is an import, a dynamic import, a CSS url() or an HTML src/href:
// what Vite follows into the build.
var importRef = regexp.MustCompile(`(?:\bfrom\s*|\bimport\s*\(?\s*|url\(\s*|\b(?:src|href)=)["']([^"']+)["']`)

func TestNoFileTheRuleSkipsReachesTheBrowser(t *testing.T) {
	needTools(t)
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	if got := matching(t, root, []string{"README.md", "web/src/a.ts", "internal/a_test.go"}); !slices.Equal(got, []string{"README.md", "internal/a_test.go"}) {
		t.Fatalf("the script's --matching answers %q: the check below would prove nothing", got)
	}

	server := embedded(t, root)
	ui := append(walk(t, root, "web/src"), walk(t, root, "web/public")...)
	ui = append(ui, "web/index.html")
	if len(server) == 0 || !slices.Contains(ui, "web/src/main.tsx") {
		t.Fatalf("found %d embedded files and %d UI files: the lists are not what this test expects", len(server), len(ui))
	}
	// What the UI's files import, resolved: a ?raw import of a document would put it in the bundle.
	var imported []string
	for _, f := range ui {
		if !regexp.MustCompile(`\.(ts|tsx|js|mjs|css|html)$`).MatchString(f) {
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range importRef.FindAllStringSubmatch(string(src), -1) {
			ref, _, _ := strings.Cut(m[1], "?")
			if strings.HasPrefix(ref, ".") {
				imported = append(imported, path.Join(path.Dir(f), ref))
			}
		}
	}
	if len(imported) == 0 {
		t.Fatal("no relative import found in the UI: the import pattern is broken")
	}
	for name, files := range map[string][]string{"embedded in the server": server, "in the UI's build": ui, "imported by the UI": imported} {
		if got := matching(t, root, files); len(got) > 0 {
			t.Errorf("files the browser-test skip rule skips are %s, so a change to them would skip tests that see them: %q (take them out of the rule)", name, got)
		}
	}
}

// goCall is a go command a browser test starts, with its subcommand: through
// execFileSync, spawn and the like, or a helper named go.
var goCall = regexp.MustCompile(`(?:\b(?:execFileSync|execFile|execSync|spawnSync|spawn)\(\s*["']go["']\s*,\s*\[|\bgo\(\s*\[)\s*["']([a-z]+)["']`)

func TestTheBrowserTestsRunNoGoTest(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	files := append(walk(t, root, "web/e2e"), "web/playwright.config.ts")
	seen := map[string]bool{}
	for _, f := range files {
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range goCall.FindAllStringSubmatch(string(src), -1) {
			seen[m[1]] = true
			if m[1] != "build" && m[1] != "list" && m[1] != "install" {
				t.Errorf("%s runs go %s: a browser test that runs Go tests depends on *_test.go files, which the skip rule skips", f, m[1])
			}
		}
		// A test binary is driven by its -test.* flags (its name, x.test, looks like a host name in .test).
		if regexp.MustCompile(`\bgo\s+test\b|["'\x60]-test\.\w+`).Match(src) {
			t.Errorf("%s runs go test or a test binary: *_test.go files would then reach the browser tests", f)
		}
	}
	if !seen["build"] || !seen["install"] {
		t.Fatalf("go commands found: %v; the server build and the kit's install were not: the pattern is broken", seen)
	}
}
