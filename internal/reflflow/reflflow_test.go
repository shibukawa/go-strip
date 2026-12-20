package reflflow

import (
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

func TestProvenance(t *testing.T) {
	pkgs, err := packages.Load(&packages.Config{Mode: packages.LoadAllSyntax, Dir: "testdata/p"}, ".")
	if err != nil || packages.PrintErrors(pkgs) > 0 {
		t.Fatal(err)
	}
	prog, sp := ssautil.AllPackages(pkgs, ssa.InstantiateGenerics)
	prog.Build()
	a := New(prog)
	a.Run(nil)
	for fn, want := range map[string]string{"lookup": "main.A", "lookup2": "*main.C"} {
		recvs := LookupCalls(sp[0].Func(fn))
		if len(recvs) != 1 {
			t.Fatalf("%s: %d lookup calls", fn, len(recvs))
		}
		ts, precise := a.Provenance(recvs[0])
		var names []string
		for _, ty := range ts {
			names = append(names, TypeName(ty))
		}
		sort.Strings(names)
		if !precise || strings.Join(names, ",") != want {
			t.Errorf("%s: provenance %v (precise=%v), want %s", fn, names, precise, want)
		}
		// The forward analysis is an upper bound: it must contain them too.
		var fwd []string
		for _, ty := range a.ReceiverTypes(recvs[0]) {
			fwd = append(fwd, TypeName(ty))
		}
		if !strings.Contains(strings.Join(fwd, ","), want) {
			t.Errorf("%s: forward types %v lack %s", fn, fwd, want)
		}
	}
}
