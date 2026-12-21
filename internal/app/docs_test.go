package app

import (
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// TestLanePackageDocsAreIntact: a lane's package comment is its spec, and a
// stray blank line inside it detaches the top part, so that the package doc
// (what go doc shows: the comment adjacent to the package clause) silently
// becomes a fragment. The doc of each lane must begin with "Package <name>"
// and still reach the last section the comment ends with.
func TestLanePackageDocsAreIntact(t *testing.T) {
	for _, c := range []struct{ name, last string }{
		{"approvals", "# Logging"},
		{"bus", "# Retention"},
		{"memory", "# Retention"},
		{"nodes", "# Known gaps"},
		{"rooms", "# Write rules"},
		{"session", "# Server secrets"},
		{"stream", ""},
		{"webpush", "# Logging"},
	} {
		t.Run(c.name, func(t *testing.T) {
			files, err := filepath.Glob(filepath.Join("..", c.name, "*.go"))
			if err != nil || len(files) == 0 {
				t.Fatalf("no files for %s: %v", c.name, err)
			}
			fset := token.NewFileSet()
			pkg := &ast.Package{Name: c.name, Files: map[string]*ast.File{}}
			for _, f := range files {
				if strings.HasSuffix(f, "_test.go") {
					continue
				}
				af, err := parser.ParseFile(fset, f, nil, parser.ParseComments)
				if err != nil {
					t.Fatal(err)
				}
				pkg.Files[f] = af
			}
			got := doc.New(pkg, c.name, doc.AllDecls).Doc
			if !strings.HasPrefix(got, "Package "+c.name+" ") {
				n := min(len(got), 80)
				t.Fatalf("the package doc of %s begins %q, want \"Package %s ...\": a blank line inside the package comment detaches its top", c.name, got[:n], c.name)
			}
			if c.last != "" && !strings.Contains(got, c.last) {
				t.Fatalf("the package doc of %s does not reach %q", c.name, c.last)
			}
		})
	}
}
