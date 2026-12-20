package tmplspec

import (
	"os/exec"
	"sort"
	"strings"
	"testing"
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
