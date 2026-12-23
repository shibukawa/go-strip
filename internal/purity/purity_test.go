package purity

import (
	"os"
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
	check("runStates", false)
	check("runStatesWrite", false, "registry")
	check("useSeq2", false)
	check("useSeqW2", false, "registry")
	check("scanInt", false)
	check("forwardArgs", false)
	check("cwd", false)
	check("shallowCaller", false)
	check("shallowTwiceCaller", false)
	check("deepCaller", false, "gNode")
	check("deepTwiceCaller", false, "gNode")
	check("valueCaller", false, "gNode")
	check("ptrPtrCaller", false, "gNode")
	check("sliceCaller", false, "gNode")
	check("ifaceCaller", false, "gNode")
	check("tupleParts", false)
	check("tupleChain", false)
	check("tupleGlobal", false, "gNode")
	check("retParamWrite", false, "gNode")
	check("gated", true)
	check("gatedPositive", true)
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

// TestAssumeFalse: branches taken only when an AssumeFalse variable is true
// (the FIPS 140 self-tests with -fips-inits) are not analyzed.
func TestAssumeFalse(t *testing.T) {
	cfg := &packages.Config{Mode: packages.LoadAllSyntax, Dir: "testdata/p"}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil || packages.PrintErrors(pkgs) > 0 {
		t.Fatal(err)
	}
	prog, sp := ssautil.AllPackages(pkgs, ssa.InstantiateGenerics)
	prog.Build()
	k := DefaultKnowledge()
	k.AssumeFalse["example.com/p.enabled"] = "test"
	an := NewAnalyzer(prog, k)
	if s := an.Summarize(sp[0].Func("gated")); s.Unknown != "" {
		t.Errorf("gated: unknown %q, want pure", s.Unknown)
	}
	s := an.Summarize(sp[0].Func("gatedPositive"))
	if s.Unknown != "" {
		t.Fatalf("gatedPositive: unknown %q", s.Unknown)
	}
	found := false
	for g := range s.WritesGlobals {
		found = found || GlobalName(g) == "example.com/p.registry"
	}
	if !found {
		t.Errorf("gatedPositive: the write after the branch was lost: %s", s)
	}
}

// TestXSys: golang.org/x/sys is ordinary Go code except for its functions
// without a Go body, which are the ways into the OS.
func TestXSys(t *testing.T) {
	cfg := &packages.Config{Mode: packages.LoadAllSyntax, Env: append(os.Environ(), "GOOS=linux", "GOARCH=amd64")}
	pkgs, err := packages.Load(cfg, "vendor/golang.org/x/sys/cpu")
	if err != nil || packages.PrintErrors(pkgs) > 0 {
		t.Fatal(err)
	}
	prog, sp := ssautil.AllPackages(pkgs, ssa.InstantiateGenerics)
	prog.Build()
	an := NewAnalyzer(prog, DefaultKnowledge())
	cpu := sp[0]
	// init() { getAuxvFn = runtime_getAuxv } only stores a function value.
	found := false
	for _, m := range cpu.Members {
		fn, ok := m.(*ssa.Function)
		if !ok || !strings.HasPrefix(fn.Name(), "init#") {
			continue
		}
		if !strings.HasSuffix(prog.Fset.Position(fn.Pos()).Filename, "runtime_auxv_go121.go") {
			continue
		}
		found = true
		if s := an.Summarize(fn); s.Unknown != "" {
			t.Errorf("%s: unknown %q, want analyzable", fn, s.Unknown)
		}
	}
	if !found {
		t.Fatal("init in runtime_auxv_go121.go not found")
	}
	// cpuid is assembly: unknown.
	if s := an.Summarize(cpu.Func("cpuid")); s.Unknown == "" {
		t.Errorf("cpuid: want unknown, got %s", s)
	}
}
