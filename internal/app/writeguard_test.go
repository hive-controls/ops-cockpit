package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// What the compiler now holds, and so is not tested here: a lane has a
// *store.DB, which has no Exec and no BeginTx, so a write that skips the write
// gate cannot be written without naming Unguarded. What is left for a test is
// what the types cannot say.

// laneDirs are the packages that serve routes and so may write to the
// database: each is held to the one write gate (store.Writes).
var laneDirs = []string{"bus", "memory", "nodes", "rooms", "session", "stream", "webpush"}

// unguardedUses are the only places that may call (*store.DB).Unguarded, with
// the reason: each runs outside a request of the running server (an operator
// command, a process of its own where SQLite's own lock and the store's
// busy_timeout are the right wait) or is a start-up check (the pepper, the
// login secret), which runs inside the server before it serves, one writer
// before any request exists. A new entry needs the same reason. The key is
// "dir/file.go:Func".
var unguardedUses = map[string]string{
	"session/tokens.go:Issue":                     "ops-cockpit token issue",
	"session/tokens.go:Revoke":                    "ops-cockpit token revoke",
	"session/tokens.go:RevokeAll":                 "ops-cockpit token revoke --all",
	"session/secrets.go:checkPepper":              "start-up, before the server serves",
	"session/sessions.go:endOtherSecretsSessions": "start-up, before the server serves",
	"nodes/store.go:Forget":                       "ops-cockpit nodes forget",
	"webpush/store.go:Forget":                     "ops-cockpit web-push forget",
}

// openers are the only places that may open the database file: the server opens
// it once (and the operator commands, through the same function), so there is
// one handle and one gate. "dir/file.go:Func".
var openers = map[string]string{
	"app/app.go:openStore": "the one place the server and its commands open the store",
}

var ownTimeout = regexp.MustCompile(`(?i)(write|busy)_?timeout`)

// writingSQL starts a statement that is not a read.
var writingSQL = regexp.MustCompile(`(?i)^\s*(insert|update|delete|replace|create|drop|alter|vacuum|reindex)\b`)

type parsed struct {
	fset *token.FileSet
	file *ast.File
	key  string // "dir/file.go"
	dir  string
}

// productionFiles parses every non-test Go file under internal/, outside the
// store package itself (which is where the gate and the handle live).
func productionFiles(t *testing.T) []parsed {
	t.Helper()
	var out []parsed
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel("..", path)
		rel = filepath.ToSlash(rel)
		dir, _, _ := strings.Cut(rel, "/")
		if dir == "store" || dir == "tsgen" || dir == "web" {
			return nil
		}
		fset := token.NewFileSet()
		af, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		out = append(out, parsed{fset, af, rel, dir})
		return nil
	})
	if err != nil || len(out) == 0 {
		t.Fatalf("reading the source: %v", err)
	}
	return out
}

// funcs calls f for every function declaration of the file, with its name.
func (p parsed) funcs(f func(name string, fn *ast.FuncDecl)) {
	for _, d := range p.file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok {
			f(fn.Name.Name, fn)
		}
	}
}

// selector returns "x.Sel" for a call of the form x.Sel(...) with x an
// identifier, else "".
func selector(c *ast.CallExpr) (x, sel string) {
	s, ok := c.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", ""
	}
	if id, ok := s.X.(*ast.Ident); ok {
		return id.Name, s.Sel.Name
	}
	return "", s.Sel.Name
}

// TestNoLaneHasItsOwnWriteTimeout: a write of a lane is a request of the
// database's one write gate and draws on the one budget store.WriteTimeout.
// The package of a lane may therefore not declare a write or busy timeout of
// its own (a const, var, field or parameter named like one, or a
// "busy_timeout" pragma).
func TestNoLaneHasItsOwnWriteTimeout(t *testing.T) {
	lane := map[string]bool{}
	for _, d := range laneDirs {
		lane[d] = true
	}
	for _, p := range productionFiles(t) {
		if !lane[p.dir] {
			continue
		}
		declared := func(ids ...*ast.Ident) {
			for _, id := range ids {
				if ownTimeout.MatchString(id.Name) {
					t.Errorf("%s declares %q: a lane has no write or busy timeout of its own; use store.WriteTimeout through store.Writes.Do", p.fset.Position(id.Pos()), id.Name)
				}
			}
		}
		ast.Inspect(p.file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				declared(n.Names...)
			case *ast.Field:
				declared(n.Names...)
			case *ast.FuncDecl:
				declared(n.Name)
			case *ast.AssignStmt:
				if n.Tok == token.DEFINE {
					for _, l := range n.Lhs {
						if id, ok := l.(*ast.Ident); ok {
							declared(id)
						}
					}
				}
			case *ast.BasicLit:
				if n.Kind == token.STRING {
					if s, err := strconv.Unquote(n.Value); err == nil && strings.Contains(s, "busy_timeout") {
						t.Errorf("%s sets a busy_timeout: the store owns it", p.fset.Position(n.Pos()))
					}
				}
			}
			return true
		})
	}
}

// TestUnguardedIsUsedOnlyByOperatorPaths: the one way round the write gate,
// (*store.DB).Unguarded, is called only from the listed operator and start-up
// paths, and every listed path still calls it (a stale entry is a hole left
// open).
func TestUnguardedIsUsedOnlyByOperatorPaths(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range productionFiles(t) {
		p.funcs(func(name string, fn *ast.FuncDecl) {
			ast.Inspect(fn, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					if _, sel := selector(c); sel == "Unguarded" {
						key := p.key + ":" + name
						seen[key] = true
						if _, ok := unguardedUses[key]; !ok {
							t.Errorf("%s: %s calls Unguarded, which skips the write gate: a write goes through db.Writes().Do (or, for an operator command, is listed in unguardedUses with its reason)",
								p.fset.Position(c.Pos()), key)
						}
					}
				}
				return true
			})
		})
	}
	for key := range unguardedUses {
		if !seen[key] {
			t.Errorf("unguardedUses lists %s, which no longer calls Unguarded: remove it", key)
		}
	}
}

// TestTheDatabaseIsOpenedOnceAndNotWrittenThroughAQuery: one handle is one
// gate, so the file is opened in one place (store.Open and store.OpenExisting
// are called only where openers lists, sql.Open nowhere outside the store), no
// production code installs the test hooks, and a statement that is not a read
// is not passed to a Query. The last is best effort: it sees a string literal
// given to the call, not a constant or a variable.
func TestTheDatabaseIsOpenedOnceAndNotWrittenThroughAQuery(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range productionFiles(t) {
		p.funcs(func(name string, fn *ast.FuncDecl) {
			ast.Inspect(fn, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				x, sel := selector(c)
				switch {
				case x == "store" && (sel == "Open" || sel == "OpenExisting"), x == "sql" && sel == "Open":
					key := p.key + ":" + name
					seen[key] = true
					if _, ok := openers[key]; !ok || x == "sql" {
						t.Errorf("%s: %s opens the database (%s.%s): the server has one handle, and one gate, opened in openStore", p.fset.Position(c.Pos()), key, x, sel)
					}
				case sel == "SetHooks":
					t.Errorf("%s: SetHooks is for tests", p.fset.Position(c.Pos()))
				case sel == "QueryContext" || sel == "QueryRowContext" || sel == "Query" || sel == "QueryRow":
					for _, a := range c.Args {
						if lit, ok := a.(*ast.BasicLit); ok && lit.Kind == token.STRING {
							if s, err := strconv.Unquote(lit.Value); err == nil && writingSQL.MatchString(s) {
								t.Errorf("%s: a statement that writes is passed to %s, which skips the write gate: use db.Writes().Do", p.fset.Position(c.Pos()), sel)
							}
						}
					}
				}
				return true
			})
		})
	}
	for key := range openers {
		if !seen[key] {
			t.Errorf("openers lists %s, which no longer opens the store: remove it", key)
		}
	}
}
