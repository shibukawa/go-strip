package graph

import (
	"os"
	"path/filepath"
	"testing"
)

// A tiny program: main.main reads a.Live; a.init writes a.Live and a.Dead,
// and a.Dead's value references a big table only reachable through init.
const dump = `O	1
O	2
S	1	_rt0	STEXT	10	
S	2	go:main.inittasks	SNOPTRDATA	8	
S	3	main.main	STEXT	10	main
S	4	a..inittask	SNOPTRDATA	16	a
S	5	a.init	STEXT	50	a
S	6	a.Live	SBSS	8	a
S	7	a.Dead	SBSS	8	a
S	8	a.table	SRODATA	4096	a
S	9	a.init.0	STEXT	5	a
R	1	3	R_CALL
R	2	4	R_ADDR
R	4	5	R_ADDR
R	4	9	R_ADDR
R	3	6	R_PCREL
R	5	6	R_PCREL
R	5	7	R_PCREL
R	5	8	R_PCREL
`

func TestDeadVars(t *testing.T) {
	p := filepath.Join(t.TempDir(), "g")
	if err := os.WriteFile(p, []byte(dump), 0o644); err != nil {
		t.Fatal(err)
	}
	g, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !g.Live[g.ByName["a.Live"]] || g.Live[g.ByName["a.Dead"]] || g.Live[g.ByName["a.table"]] {
		t.Fatalf("unexpected liveness: %v", g.Live)
	}
	dv := g.DeadVars()
	if len(dv) != 1 || dv[0].Name != "Dead" || len(dv[0].Inits) != 1 || dv[0].Inits[0].Name != "a.init" {
		t.Fatalf("DeadVars = %+v", dv)
	}
	if total, _ := g.InitOnlySize(); total != 50+8+4096+5 {
		t.Fatalf("InitOnlySize = %d", total)
	}
}

func TestIsInitFunc(t *testing.T) {
	for name, want := range map[string]bool{
		"a.init": true, "a.init.0": true, "a.map.init.12": true,
		"a.initialize": false, "a.(*T).init": false, "a.init.func1": false,
	} {
		if got := IsInitFunc(&Sym{Name: name, Kind: "STEXT", Pkg: "a"}); got != want {
			t.Errorf("IsInitFunc(%q) = %v", name, got)
		}
	}
}

func TestUnescape(t *testing.T) {
	for in, want := range map[string]string{
		"gopkg.in/yaml%2ev3.structMap":     "gopkg.in/yaml.v3.structMap",
		"type:*gopkg.in/yaml%2ev3.encoder": "type:*gopkg.in/yaml.v3.encoder",
		"example.com/a%25b.(*T).M":         "example.com/a%b.(*T).M",
		"fmt.Println":                      "fmt.Println",
		"x%2":                              "x%2",
	} {
		if got := Unescape(in); got != want {
			t.Errorf("Unescape(%q) = %q, want %q", in, got, want)
		}
	}
}
