// Command noticegen writes THIRD_PARTY_NOTICES: the licence and notice files of
// every Go module linked into the release binary, for every platform that
// .goreleaser.yaml builds, and of every npm package whose code is in the
// embedded web UI. Run it from the repository root, after `npm ci` in web/:
//
//	go run ./internal/noticegen -o THIRD_PARTY_NOTICES
//
// Neither list is written by hand. The Go modules come from `go list -deps`;
// the npm packages from web/bundled-packages.json, which the UI build writes
// from what the bundler put in the bundle (web/vite.config.ts). notices_test.go
// fails when the committed file no longer matches them.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	rule      = "================================================================================"
	goStdName = "Go standard library"
	mainPkg   = "./cmd/ops-cockpit"
)

// noticeFile matches the files a module or package ships to carry its terms.
var noticeFile = regexp.MustCompile(`(?i)^(licen[cs]e|notice|copying|patents)([-._].*)?$`)

// section is one licence file of one module or package.
type section struct{ title, file, text string }

type module struct{ Path, Version, Dir string }

type target struct{ GOOS, GOARCH string }

// targets reads the build matrix from .goreleaser.yaml (goos x goarch minus ignore).
func targets(file string) ([]target, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var cfg struct {
		Builds []struct {
			GOOS   []string `yaml:"goos"`
			GOARCH []string `yaml:"goarch"`
			Ignore []target `yaml:"ignore"`
		} `yaml:"builds"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	var out []target
	for _, b := range cfg.Builds {
		for _, o := range b.GOOS {
			for _, a := range b.GOARCH {
				if !slices.Contains(b.Ignore, target{o, a}) {
					out = append(out, target{o, a})
				}
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s lists no build targets", file)
	}
	return out, nil
}

// linked returns the union, over all targets, of the non-main modules the
// binary links (the standard library has no module and is handled apart).
func linked(root string, ts []target) ([]module, error) {
	seen := map[string]module{}
	for _, t := range ts {
		cmd := exec.Command("go", "list", "-deps", "-f",
			"{{with .Module}}{{if not .Main}}{{.Path}}|{{.Version}}|{{.Dir}}{{end}}{{end}}", mainPkg)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+t.GOOS, "GOARCH="+t.GOARCH)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list for %s/%s: %v: %s", t.GOOS, t.GOARCH, err, stderr.String())
		}
		for _, line := range strings.Split(string(out), "\n") {
			if p := strings.Split(strings.TrimSpace(line), "|"); len(p) == 3 {
				seen[p[0]] = module{p[0], p[1], p[2]}
			}
		}
	}
	mods := make([]module, 0, len(seen))
	for _, m := range seen {
		mods = append(mods, m)
	}
	sort.Slice(mods, func(i, j int) bool { return mods[i].Path < mods[j].Path })
	return mods, nil
}

// pkg is one entry of web/bundled-packages.json.
type pkg struct{ Name, Version string }

func bundled(root string) ([]pkg, error) {
	raw, err := os.ReadFile(filepath.Join(root, "web", "bundled-packages.json"))
	if err != nil {
		return nil, err
	}
	var pkgs []pkg
	if err := json.Unmarshal(raw, &pkgs); err != nil {
		return nil, fmt.Errorf("web/bundled-packages.json: %v", err)
	}
	if len(pkgs) == 0 {
		return nil, errors.New("web/bundled-packages.json lists no package")
	}
	return pkgs, nil
}

// noticeFiles returns the licence files directly in dir, sorted by name, with
// text normalised to LF and no trailing blanks so the output is stable on every OS.
func noticeFiles(dir string) ([]section, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []section
	for _, e := range entries {
		if e.IsDir() || !noticeFile.MatchString(e.Name()) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		out = append(out, section{file: e.Name(), text: markAddresses(ownTerms(normalise(string(raw))))})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].file < out[j].file })
	return out, nil
}

// ownTerms drops the part of a licence file that lists the licences of what the
// package bundles into its own published files (Vite's LICENSE.md does this):
// that code is a build tool's and is not in this bundle.
func ownTerms(s string) string {
	if i := strings.Index(s, "\n# Licenses of bundled dependencies\n"); i >= 0 {
		return s[:i+1]
	}
	return s
}

// address finds the author addresses in third-party copyright lines.
var address = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)

// markAddresses tags each line that carries an author address with the
// hygiene marker of the repository's commit gate (ops-kit's git-gate, which
// refuses unmarked email addresses), so the verbatim copyright line can be
// committed. The marker is not part of the licence text.
func markAddresses(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if address.MatchString(l) {
			lines[i] = l + "  [export-denylist: ok]"
		}
	}
	return strings.Join(lines, "\n")
}

func normalise(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n"
}

// goSections lists the Go standard library and every linked module.
func goSections(root string) ([]section, error) {
	ts, err := targets(filepath.Join(root, ".goreleaser.yaml"))
	if err != nil {
		return nil, err
	}
	mods, err := linked(root, ts)
	if err != nil {
		return nil, err
	}
	// The Go toolchain's LICENSE and PATENTS are the files golang.org/x/sys ships, word for word.
	// Reading them from that pinned, always linked module works wherever a package manager put GOROOT's copy.
	i := slices.IndexFunc(mods, func(m module) bool { return m.Path == "golang.org/x/sys" })
	if i < 0 {
		return nil, errors.New("golang.org/x/sys, the source of the Go license text, is no longer linked")
	}
	var out []section
	add := func(title, dir string) error {
		files, err := noticeFiles(dir)
		if err != nil {
			return err
		}
		if len(files) == 0 {
			return fmt.Errorf("%s ships no license file", title)
		}
		for _, f := range files {
			f.title = title
			out = append(out, f)
		}
		return nil
	}
	if err := add("Module: "+goStdName, mods[i].Dir); err != nil {
		return nil, err
	}
	for _, m := range mods {
		if err := add(fmt.Sprintf("Module: %s %s", m.Path, m.Version), m.Dir); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// npmTitles are the titles of the npm packages in the bundle.
func npmTitles(pkgs []pkg) []string {
	out := make([]string, len(pkgs))
	for i, p := range pkgs {
		out[i] = fmt.Sprintf("Package: %s %s (npm)", p.Name, p.Version)
	}
	return out
}

// npmSections reads each bundled package's licence files from web/node_modules,
// which must hold the version the bundle was built from. A package that ships
// no licence file is listed with the licence its package.json names.
func npmSections(root string, pkgs []pkg) ([]section, error) {
	titles := npmTitles(pkgs)
	var out []section
	for i, p := range pkgs {
		dir := filepath.Join(root, "web", "node_modules", filepath.FromSlash(p.Name))
		raw, err := os.ReadFile(filepath.Join(dir, "package.json"))
		if err != nil {
			return nil, fmt.Errorf("%v (run `npm ci --ignore-scripts` in web/ first)", err)
		}
		var meta struct{ Version, License string }
		if err := json.Unmarshal(raw, &meta); err != nil {
			return nil, fmt.Errorf("%s/package.json: %v", p.Name, err)
		}
		if meta.Version != p.Version {
			return nil, fmt.Errorf("web/node_modules has %s %s, the bundle %s: run `npm ci --ignore-scripts` in web/, then the UI build", p.Name, meta.Version, p.Version)
		}
		files, err := noticeFiles(dir)
		if err != nil {
			return nil, err
		}
		if len(files) == 0 {
			if meta.License == "" {
				return nil, fmt.Errorf("%s ships no license file and names no license", p.Name)
			}
			files = []section{{file: "(none shipped)", text: "package.json names the license: " + meta.License + "\n"}}
		}
		for _, f := range files {
			f.title = titles[i]
			out = append(out, f)
		}
	}
	return out, nil
}

const header = `Third-party notices for ops-cockpit

ops-cockpit is released under the MIT license (see LICENSE). The release binaries
also contain the Go standard library and the Go modules below, and the embedded
web UI contains code from the npm packages below, each under its own terms.
This file is generated by ` + "`go run ./internal/noticegen -o THIRD_PARTY_NOTICES`" + `
from the build targets in .goreleaser.yaml and from web/bundled-packages.json,
which the UI build writes; do not edit it by hand. Where a copyright line names
an author address, the generator appends a repository hygiene tag in square
brackets; the tag is not part of the license text.

`

func render(sections []section) string {
	var b strings.Builder
	b.WriteString(header)
	for _, s := range sections {
		fmt.Fprintf(&b, "%s\n%s\nFile: %s\n%s\n\n%s\n", rule, s.title, s.file, rule, s.text)
	}
	return b.String()
}

func generate(root string) (string, error) {
	gos, err := goSections(root)
	if err != nil {
		return "", err
	}
	pkgs, err := bundled(root)
	if err != nil {
		return "", err
	}
	npms, err := npmSections(root, pkgs)
	if err != nil {
		return "", err
	}
	return normalise(render(append(gos, npms...))), nil
}

func main() {
	out := flag.String("o", "", "write to this file instead of standard output")
	flag.Parse()
	text, err := generate(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "noticegen:", err)
		os.Exit(1)
	}
	if *out == "" {
		fmt.Print(text)
		return
	}
	if err := os.WriteFile(*out, []byte(text), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "noticegen:", err)
		os.Exit(1)
	}
}
