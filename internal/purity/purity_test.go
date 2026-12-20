package purity

import (
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

func TestSummaries(t *testing.T) {
	cfg := &packages.Config{Mode: packages.LoadAllSyntax, Dir: "testdata/p"}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil || packages.PrintErrors(pkgs) > 0 {
		t.Fatal(err)
	}
	prog, sp := ssautil.AllPackages(pkgs, ssa.InstantiateGenerics)
	prog.Build()
	an := NewAnalyzer(prog, DefaultKnowledge())
	k := an.K
	check := func(fn string, wantUnknown bool, wantWrites ...string) {
		t.Helper()
		f := sp[0].Func(fn)
		s := an.Summarize(f)
		if (s.Unknown != "") != wantUnknown {
			t.Errorf("%s: unknown=%q, want unknown=%v", fn, s.Unknown, wantUnknown)
			return
		}
		if wantUnknown {
			return
		}
		var ws []string
		for g := range s.WritesGlobals {
			if !k.Benign(g) {
				ws = append(ws, strings.TrimPrefix(GlobalName(g), "example.com/p."))
			}
		}
		sort.Strings(ws)
		if strings.Join(ws, ",") != strings.Join(wantWrites, ",") {
			t.Errorf("%s: writes %v, want %v", fn, ws, wantWrites)
		}
	}
	check("pureCtor", false)
	check("writesGlobal", false, "registry")
	check("callsRegister", false, "registry")
	check("errNew", false)
	check("replacer", false)
	check("freshViaParam", false)
	check("globalViaParam", false, "globalT")
	// once.Do on a package-level Once is lazy initialization: benign.
	check("lazy", false)
	check("writesFile", true)
	check("optionsPure", false)
	check("optionsWrite", false, "registry")
	check("fieldCall", false)
	check("iterSum", false)
	check("goroutineLocal", false)
	check("sendGlobal", false, "events")
	check("parseQ", false)
	// flag.String registers into flag.CommandLine: a live-state write.
	f := an.Summarize(sp[0].Func("usesFlag"))
	found := false
	for g := range f.WritesGlobals {
		if GlobalName(g) == "flag.CommandLine" {
			found = true
		}
	}
	if f.Unknown == "" && !found {
		t.Errorf("usesFlag: expected write to flag.CommandLine or unknown, got %s", f)
	}
}
