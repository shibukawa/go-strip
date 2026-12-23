package tmplspec

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os/exec"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

func TestCollect(t *testing.T) {
	a := &analyzer{res: &Result{}, names: map[string]bool{}}
	src := `{{define "x"}}{{.A.B}}{{end}}{{range $i, $e := .Items}}{{$e.Name}}{{end}}{{with .C}}{{(.D).E}}{{template "x" .F}}{{end}}{{len .G | printf "%d"}}`
	if err := a.collect("t", src, "", ""); err != nil {
		t.Fatal(err)
	}
	var got []string
	for n := range a.names {
		got = append(got, n)
	}
	sort.Strings(got)
	if strings.Join(got, ",") != "A,B,C,D,E,F,G,Items,Name" {
		t.Fatalf("names = %v", got)
	}
	// Custom delimiters: default parsing sees no actions.
	a.names = map[string]bool{}
	if err := a.collect("t", "[[.X]]", "[[", "]]"); err != nil || !a.names["X"] {
		t.Fatalf("delims: %v %v", err, a.names)
	}
}

func TestOverlayAnchor(t *testing.T) {
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Skip(err)
	}
	ov, err := overlay(strings.TrimSpace(string(out)), []string{"Foo"})
	if err != nil {
		t.Fatal(err)
	}
	for p, b := range ov {
		if strings.HasSuffix(p, "gotreeshake_methods.go") && !strings.Contains(string(b), `v.MethodByName("Foo")`) {
			t.Fatalf("switch not generated:\n%s", b)
		}
	}
}

// TestParseFSDynamicPattern: ParseFS over an embed.FS with a pattern computed
// at run time (path.Join("templates", name), testdata/tmplfs) uses every
// embedded file as an upper bound and skips files that are not templates.
func TestParseFSDynamicPattern(t *testing.T) {
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Skip(err)
	}
	cfg := &packages.Config{Mode: packages.LoadAllSyntax, Dir: "../../testdata"}
	pkgs, err := packages.Load(cfg, "./tmplfs")
	if err != nil {
		t.Fatal(err)
	}
	res := Analyze(pkgs, nil, strings.TrimSpace(string(out)))
	if !res.Applicable {
		t.Fatalf("not applicable: %v", res.Reasons)
	}
	if got := strings.Join(res.Names, ","); got != "Image,Name" {
		t.Errorf("names = %s", got)
	}
	if len(res.Sources) != 3 {
		t.Errorf("sources = %v", res.Sources)
	}
	notes := strings.Join(res.Notes, "\n")
	if !strings.Contains(notes, `path.Join("templates", tmpl) is not constant`) || !strings.Contains(notes, "broken.txt: skipped") {
		t.Errorf("notes:\n%s", notes)
	}
}

func TestConstPrefix(t *testing.T) {
	src := "package p\n\nfunc f(x string) {\n\t_ = \"tpl/\" + x\n\t_ = \"a*b/\" + x + \".tmpl\"\n\t_ = x + \"tpl/\"\n}\n"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
	if _, err := (&types.Config{}).Check("p", fset, []*ast.File{f}, info); err != nil {
		t.Fatal(err)
	}
	p := &packages.Package{TypesInfo: info}
	var got []string
	ast.Inspect(f, func(n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok {
			got = append(got, constPrefix(p, as.Rhs[0]))
		}
		return true
	})
	if strings.Join(got, "|") != "tpl/|a|" {
		t.Fatalf("prefixes = %q", got)
	}
}

// TestReadFileParse: Parse(string(b)) where b comes from ReadFile of an
// embed.FS (testdata/tmplread), with a constant name and with a name chosen
// at run time.
func TestReadFileParse(t *testing.T) {
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Skip(err)
	}
	pkgs, err := packages.Load(&packages.Config{Mode: packages.LoadAllSyntax, Dir: "../../testdata"}, "./tmplread")
	if err != nil {
		t.Fatal(err)
	}
	res := Analyze(pkgs, nil, strings.TrimSpace(string(out)))
	if !res.Applicable {
		t.Fatalf("not applicable: %v", res.Reasons)
	}
	if got := strings.Join(res.Names, ","); got != "Title,Upper" {
		t.Errorf("names = %s", got)
	}
	if len(res.Sources) != 3 {
		t.Errorf("sources = %v", res.Sources)
	}
}
