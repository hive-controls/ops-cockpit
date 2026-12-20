package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const regenerate = "run `npm ci --ignore-scripts` and `npm run build` in web/, then `go run ./internal/noticegen -o THIRD_PARTY_NOTICES`"

// TestNoticesAreCurrent fails when THIRD_PARTY_NOTICES lacks a Go module the
// release binary links or an npm package the UI bundle contains, lists one that
// is gone, or carries a licence text that differs from the module's or package's
// file. The npm licence texts are compared when web/node_modules exists (always
// with COCKPIT_REQUIRE_WEB_UI=1, as CI sets it); the list of packages always is.
func TestNoticesAreCurrent(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list for every release target")
	}
	root := filepath.Join("..", "..")
	raw, err := os.ReadFile(filepath.Join(root, "THIRD_PARTY_NOTICES"))
	if err != nil {
		t.Fatal(err)
	}
	have := normalise(string(raw))
	gos, err := goSections(root)
	if err != nil {
		t.Fatal(err)
	}
	pkgs, err := bundled(root)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, s := range gos {
		if !slices.Contains(want, s.title) {
			want = append(want, s.title)
		}
	}
	want = append(want, npmTitles(pkgs)...)
	if got := titlesOf(have); !slices.Equal(got, want) {
		t.Fatalf("THIRD_PARTY_NOTICES lists\n  %s\nwant\n  %s\n%s", strings.Join(got, "\n  "), strings.Join(want, "\n  "), regenerate)
	}
	if !strings.HasPrefix(have, strings.TrimSuffix(render(gos), "\n")) {
		t.Fatalf("THIRD_PARTY_NOTICES differs from the licence files of the linked Go modules; %s", regenerate)
	}
	if _, err := os.Stat(filepath.Join(root, "web", "node_modules")); err != nil && os.Getenv("COCKPIT_REQUIRE_WEB_UI") != "1" {
		t.Log("web/node_modules is absent: the npm licence texts are not compared")
		return
	}
	npms, err := npmSections(root, pkgs)
	if err != nil {
		t.Fatal(err)
	}
	if have != normalise(render(append(gos, npms...))) {
		t.Fatalf("THIRD_PARTY_NOTICES differs from the licence files of the bundled npm packages; %s", regenerate)
	}
}

// TestBundledPackagesMatchTheLockfile: every package the last UI build bundled is
// locked at the same version, so a dependency update that was not followed by a
// UI build and new notices fails here, with no Node.js needed.
func TestBundledPackagesMatchTheLockfile(t *testing.T) {
	root := filepath.Join("..", "..")
	pkgs, err := bundled(root)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "web", "package-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Packages map[string]struct{ Version string } `json:"packages"`
	}
	if err := json.Unmarshal(raw, &lock); err != nil {
		t.Fatal(err)
	}
	for _, p := range pkgs {
		if got := lock.Packages["node_modules/"+p.Name].Version; got != p.Version {
			t.Errorf("web/bundled-packages.json has %s %s, web/package-lock.json %q: the UI was not built after a dependency change; %s", p.Name, p.Version, got, regenerate)
		}
	}
}

// titlesOf lists the section titles of a notices file, each once, in order.
func titlesOf(s string) []string {
	var out []string
	lines := strings.Split(s, "\n")
	for i := 1; i+2 < len(lines); i++ {
		title := lines[i]
		if lines[i-1] == rule && (strings.HasPrefix(title, "Module: ") || strings.HasPrefix(title, "Package: ")) &&
			strings.HasPrefix(lines[i+1], "File: ") && lines[i+2] == rule && !slices.Contains(out, title) {
			out = append(out, title)
		}
	}
	return out
}
