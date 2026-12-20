package tsgen

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// outputRel is where the committed declarations live, relative to the
// repository root.
const outputRel = "web/src/generated/cockpitapi.ts"

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestCommittedOutputMatchesContract is the drift check: it fails when the
// committed TypeScript differs from what the pinned contract generates.
func TestCommittedOutputMatchesContract(t *testing.T) {
	want, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(repoRoot(t), filepath.FromSlash(outputRel)))
	if err != nil {
		t.Fatalf("read committed output: %v (run `make types`)", err)
	}
	if !sameSource(got, want) {
		t.Fatalf("%s differs from what the pinned cockpitapi contract generates; run `make types` and commit the result", outputRel)
	}
}

func TestGenerateShape(t *testing.T) {
	out, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{
		"export interface Meta {",
		"  server_version?: string;",
		"  capabilities?: string[];",
		"export interface Node {",
		"  inventory?: NodeInventory;",
		"  doctor?: DoctorSummary;",
		"  nodes: Node[] | null;",
		"export interface DoctorCheck {",
		"  mechanism?: string;",
		"export const InventoryMaxPushInterval = 3600000; // ms",
		"export const StreamPingInterval = 25000; // ms",
		"export const StreamEventFleetNodes = \"fleet-nodes\";",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("generated output lacks %q", want)
		}
	}
}

// TestGenerateIsDeterministic guards against map-order or reflection-order
// drift that would make the committed file flap.
func TestGenerateIsDeterministic(t *testing.T) {
	a, _ := Generate()
	for i := 0; i < 5; i++ {
		b, _ := Generate()
		if !bytes.Equal(a, b) {
			t.Fatal("Generate is not deterministic")
		}
	}
}

func sameSource(a, b []byte) bool {
	norm := func(b []byte) []byte { return bytes.TrimSpace(bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))) }
	return bytes.Equal(norm(a), norm(b))
}

// TestDriftIsDetected is the negative control for the drift check: a changed
// field, a missing type and a changed constant must each compare unequal.
func TestDriftIsDetected(t *testing.T) {
	want, _ := Generate()
	for name, mutate := range map[string]func(string) string{
		"field renamed":    func(s string) string { return strings.Replace(s, "last_seen: string", "lastSeen: string", 1) },
		"optional dropped": func(s string) string { return strings.Replace(s, "label?: string", "label: string", 1) },
		"constant changed": func(s string) string {
			return strings.Replace(s, "StreamPingInterval = 25000", "StreamPingInterval = 30000", 1)
		},
	} {
		m := mutate(string(want))
		if m == string(want) {
			t.Fatalf("%s: mutation did not apply", name)
		}
		if sameSource([]byte(m), want) {
			t.Errorf("%s: drift not detected", name)
		}
	}
	if !sameSource(append([]byte("\r\n"), bytes.ReplaceAll(want, []byte("\n"), []byte("\r\n"))...), want) {
		t.Error("line-ending differences must not count as drift")
	}
}

// contractDir finds the pinned contract's source directory.
func contractDir(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "list", "-f", "{{.Dir}}", contractPkg).Output()
	if err != nil {
		t.Fatalf("go list %s: %v", contractPkg, err)
	}
	return strings.TrimSpace(string(out))
}

// TestEveryContractConstantIsGenerated parses the contract's source with
// go/ast, independently of the generator, and fails if any exported constant
// is missing from the generated output: a constant added by a contract bump
// cannot be silently left out.
func TestEveryContractConstantIsGenerated(t *testing.T) {
	out, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, contractDir(t), func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, pkg := range pkgs {
		for _, f := range pkg.Files {
			for _, d := range f.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || gd.Tok != token.CONST {
					continue
				}
				for _, sp := range gd.Specs {
					for _, name := range sp.(*ast.ValueSpec).Names {
						if !name.IsExported() {
							continue
						}
						n++
						if !strings.Contains(string(out), "export const "+name.Name+" = ") {
							t.Errorf("contract constant %s is not in the generated output", name.Name)
						}
					}
				}
			}
		}
	}
	if n < 30 {
		t.Fatalf("only %d exported constants found in the contract: the enumeration is broken", n)
	}
}

type okShape struct {
	A string            `json:"a"`
	M map[string]string `json:"m"`
	N map[string]string `json:"n,omitempty"`
	P *okInner          `json:"p"`
}
type okInner struct {
	X []int `json:"x,omitempty"`
}

func TestMapsAndPointersMatchGoNilEncoding(t *testing.T) {
	src, _, err := structSource(reflect.TypeFor[okShape]())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"m: Record<string, string> | null;", "n?: Record<string, string>;", "p: okInner | null;"} {
		if !strings.Contains(src, want) {
			t.Errorf("missing %q in\n%s", want, src)
		}
	}
	// The claim is real: a nil map and a nil pointer encode as null.
	b, _ := json.Marshal(okShape{})
	if !strings.Contains(string(b), `"m":null`) || !strings.Contains(string(b), `"p":null`) {
		t.Fatalf("Go no longer encodes nil as null: %s", b)
	}
}

type withTime struct {
	T time.Time `json:"t"`
}
type withBytes struct {
	B []byte `json:"b"`
}
type withRaw struct {
	R json.RawMessage `json:"r"`
}
type withOmitzero struct {
	Z string `json:"z,omitzero"`
}
type withString struct {
	I int `json:"i,string"`
}
type withArray struct {
	A [2]int `json:"a"`
}
type withAny struct {
	V any `json:"v"`
}
type embedded struct{ E string }
type withEmbedded struct {
	embedded
	Pub struct{ E string } `json:"pub"`
}
type Embedded struct {
	E string `json:"e"`
}
type withEmbeddedExported struct {
	Embedded
	F string `json:"f,omitempty"`
}
type withEmbeddedPointer struct {
	*Embedded
}
type withEmbeddedShadow struct {
	Embedded
	E2 string `json:"e"`
}

// TestUnsupportedShapesAreHardErrors: a type the generator cannot map
// faithfully must stop the generator, not yield a plausible wrong type.
func TestUnsupportedShapesAreHardErrors(t *testing.T) {
	for name, typ := range map[string]reflect.Type{
		"time.Time":        reflect.TypeFor[withTime](),
		"[]byte":           reflect.TypeFor[withBytes](),
		"json.RawMessage":  reflect.TypeFor[withRaw](),
		"omitzero":         reflect.TypeFor[withOmitzero](),
		",string":          reflect.TypeFor[withString](),
		"array":            reflect.TypeFor[withArray](),
		"any":              reflect.TypeFor[withAny](),
		"embedded pointer": reflect.TypeFor[withEmbeddedPointer](),
		"shadowed field":   reflect.TypeFor[withEmbeddedShadow](),
	} {
		if src, _, err := structSource(typ); err == nil {
			t.Errorf("%s: no error; generated\n%s", name, src)
		}
	}
}

// TestEmbeddedStructExtends: an embedded struct's fields are flattened on the
// wire, so the interface extends the embedded one, which is emitted too.
func TestEmbeddedStructExtends(t *testing.T) {
	src, deps, err := structSource(reflect.TypeFor[withEmbeddedExported]())
	if err != nil {
		t.Fatal(err)
	}
	want := "export interface withEmbeddedExported extends Embedded {\n  f?: string;\n}\n"
	if !strings.HasSuffix(src, want) {
		t.Errorf("generated\n%s\nwant it to end with\n%s", src, want)
	}
	if len(deps) != 1 || deps[0] != reflect.TypeFor[Embedded]() {
		t.Errorf("deps %v, want the embedded type", deps)
	}
}
