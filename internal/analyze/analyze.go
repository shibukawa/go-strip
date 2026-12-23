// Package analyze drives the whole pipeline: build with the graph-dumping
// linker, find package variables kept alive only by init code, prove (with
// the effect analysis) that their initializers are unobservable, rewrite the
// sources through a build overlay, and iterate.
package analyze

import (
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/shibukawa/go-treeshake/internal/fmtspec"
	"github.com/shibukawa/go-treeshake/internal/graph"
	"github.com/shibukawa/go-treeshake/internal/purity"
	"github.com/shibukawa/go-treeshake/internal/reflecttrace"
	"github.com/shibukawa/go-treeshake/internal/reflflow"
	"github.com/shibukawa/go-treeshake/internal/rtprune"
	"github.com/shibukawa/go-treeshake/internal/tmplspec"
	"github.com/shibukawa/go-treeshake/internal/toolchain"
)

// Options configures a run.
type Options struct {
	Build     toolchain.Config
	Output    string // final binary
	WorkDir   string // where overlay files are written
	MaxRounds int
	Exclude   []string // package path prefixes never to touch
	Log       io.Writer
	Verbose   bool
	DryRun    bool // analyze only; do not produce the final binary
	// GraphOut, if set, receives the linker graph of the final binary
	// (go-treeshake bloat). With DryRun, the final binary is built into
	// the work directory for it.
	GraphOut string
	// SpecializeFmt rewrites simple fmt calls in the main module first.
	SpecializeFmt bool
	// FmtAuto applies the fmt rewrite only if it lets fmt drop out of the
	// program entirely (otherwise the helpers only add code).
	FmtAuto bool
	// SpecializeTemplate restricts text/template's reflective method
	// lookup to the names used by the program's (statically known)
	// templates.
	SpecializeTemplate bool
	// TemplateNameCosts measures, for each method name kept by the
	// template specialization, how many bytes keeping it costs (one extra
	// link per name). Used by `go-treeshake plan`.
	TemplateNameCosts bool
	// RuntimePrune removes runtime subsystems the program can never enable
	// (execution tracer, CPU profiler), proven by the linker graph.
	RuntimePrune bool
	// ICF folds identical functions in the final link.
	ICF bool
	// FIPSInits allows rewriting the FIPS 140 module's initializers (its
	// self-test registrations). Only correct for programs never run with
	// GODEBUG=fips140=on/only.
	FIPSInits bool
	// OptOut lists unit IDs (Decision.Unit) that must be kept even if
	// removable. Sources can also opt out with //go-treeshake:keep.
	OptOut map[string]bool
	// ReflectAllowFile is an explicit reflection allowlist for the final
	// link (see toolchain.Config.ReflectAllow).
	ReflectAllowFile string
	// Reflect computes a reflection allowlist automatically (type flow
	// analysis) when some code may call any exported method through
	// reflection. ReflectExtraTypes are added to it.
	Reflect           bool
	ReflectExtraTypes []string
	// Deps rewrites third-party modules of the module cache too, by
	// building them from copies (toolchain.ModCopy).
	Deps bool
	// DepsPackages are more package patterns whose dependencies must be
	// covered by the copies (packages whose tests are built).
	DepsPackages []string
}

// Decision records why a unit was or was not removed.
type Decision struct {
	Unit     string   `json:"unit"` // stable ID, e.g. "os: var ErrExist"
	File     string   `json:"file,omitempty"`
	Removed  bool     `json:"removed"`
	OptedOut bool     `json:"opted_out,omitempty"` // removable, but kept by configuration
	Reason   string   `json:"reason,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	// Deterministic: the initializer does not consult the environment
	// (env vars, args, files, clock), so if the original program got past
	// initialization once, a "may panic" warning cannot apply.
	Deterministic bool `json:"deterministic,omitempty"`
	Round         int  `json:"round"`
}

// Report summarizes a run.
type Report struct {
	Rounds       int        `json:"rounds"`
	SizeBefore   int64      `json:"size_before"`
	SizeAfter    int64      `json:"size_after"`
	DeadVars     int        `json:"dead_vars_initial"`
	Removed      []Decision `json:"removed"`
	Reverted     []Decision `json:"reverted"`
	Kept         []Decision `json:"kept"`
	OptedOut     []Decision `json:"opted_out"`
	OverlayFiles []string   `json:"overlay_files"`
	FmtRewritten int        `json:"fmt_calls_rewritten"`
	// KeptOriginal is set when the original build was smaller and shipped.
	KeptOriginal bool   `json:"kept_original,omitempty"`
	FmtSummary   string `json:"fmt_summary,omitempty"`
	// TemplateSummary describes the text/template specialization.
	TemplateSummary string `json:"template_summary,omitempty"`
	// TemplateNames are the names kept by the template specialization and
	// TemplateNameCosts their measured cost in bytes (if requested).
	TemplateNames     []string         `json:"template_names,omitempty"`
	TemplateNameCosts map[string]int64 `json:"template_name_costs,omitempty"`
	// ReflectMethodUsers lists functions in the final binary that call
	// reflect Method/MethodByName with a non-constant argument (each one
	// makes the linker keep all exported methods).
	ReflectMethodUsers []string `json:"reflect_method_users,omitempty"`
	// ReflectRoots are the root causes among ReflectMethodUsers; the
	// others are only present because of the keep-all-methods fallback.
	ReflectRoots []string `json:"reflect_roots,omitempty"`
	// ReflectKeepAllBytes estimates what reflection's keep-all-methods
	// fallback costs when it stays (bytes only it keeps, from the graph).
	ReflectKeepAllBytes int64 `json:"reflect_keep_all_bytes,omitempty"`

	// state for BuildTest / BuildVariant
	st *runState
	// ReflectTriggers is the per-root result of the type flow analysis.
	ReflectTriggers []reflflow.Trigger `json:"reflect_triggers,omitempty"`
	// RuntimePruned lists the runtime subsystems removed.
	RuntimePruned []string `json:"runtime_pruned,omitempty"`
	// ICFFunctions and ICFBytes: functions folded into an identical one,
	// and their code size.
	ICFFunctions int   `json:"icf_functions,omitempty"`
	ICFBytes     int64 `json:"icf_bytes,omitempty"`
	// ICFNotApplied is why identical code folding was not done (external
	// linking, build mode, architecture), if so.
	ICFNotApplied string `json:"icf_not_applied,omitempty"`
	// ReflectApplied is set when the final link used an allowlist.
	ReflectApplied bool `json:"reflect_applied,omitempty"`
	// ReflectSummary describes whether the allowlist was applied.
	ReflectSummary string `json:"reflect_summary,omitempty"`
}

// Run executes the pipeline.
func Run(opt Options) (*Report, error) {
	if err := toolchain.CheckToolchain(); err != nil {
		return nil, err
	}
	if opt.MaxRounds == 0 {
		opt.MaxRounds = 4
	}
	if opt.Log == nil {
		opt.Log = io.Discard
	}
	if err := os.MkdirAll(opt.WorkDir, 0o755); err != nil {
		return nil, err
	}
	if opt.Deps && opt.Build.ModCopy == nil {
		mc, err := toolchain.PrepareModCopy(opt.Build, opt.DepsPackages, opt.WorkDir, opt.Log)
		if err != nil {
			return nil, err
		}
		opt.Build.ModCopy = mc
	}
	// Never rewritten: the runtime and its low-level dependencies, and the
	// FIPS 140 module (crypto/internal/fips140/...), whose init functions
	// register self-tests and whose code is covered by an integrity check;
	// changing it would change the validated module.
	exclude := append([]string{"runtime", "internal/runtime/", "runtime/", "unsafe", "internal/abi", "internal/bytealg", "internal/cpu", "internal/goarch", "internal/goos", "sync/atomic"}, opt.Exclude...)
	if !opt.FIPSInits {
		exclude = append(exclude, "crypto/internal/fips140", "crypto/internal/fips140/")
	}

	rep := &Report{}
	removed := map[string]*unit{} // active removals, by unit key
	banned := map[string]bool{}   // units that must never be removed again
	logf := func(format string, args ...any) { fmt.Fprintf(opt.Log, format+"\n", args...) }

	// Baseline: the unmodified program.
	baseline := filepath.Join(opt.WorkDir, "baseline.exe")
	baseGraph := ""
	if opt.SpecializeTemplate {
		baseGraph = filepath.Join(opt.WorkDir, "baseline.graph")
	}
	if err := toolchain.Build(opt.Build, baseline, baseGraph); err != nil {
		return nil, err
	}
	rep.SizeBefore = fileSize(baseline)
	if opt.FIPSInits {
		if mode := defaultFIPSMode(baseline); mode != "" {
			return nil, fmt.Errorf("-fips-inits: the program is built to run in FIPS 140 mode by default (DefaultGODEBUG fips140=%s, from GOFIPS140, a godebug line in go.mod or a //go:debug directive); -fips-inits assumes FIPS mode is never enabled", mode)
		}
	}

	base := map[string][]byte{}
	if opt.SpecializeFmt || opt.FmtAuto || opt.SpecializeTemplate {
		cfg := loadConfig(opt, packages.NeedName|packages.NeedFiles|packages.NeedCompiledGoFiles|packages.NeedSyntax|packages.NeedTypes|packages.NeedTypesInfo|packages.NeedModule|packages.NeedImports|packages.NeedDeps, nil)
		pkgs, err := packages.Load(cfg, opt.Build.Packages...)
		if err != nil {
			return nil, err
		}
		if opt.SpecializeFmt || opt.FmtAuto {
			res, err := fmtspec.Specialize(pkgs)
			if err != nil {
				return nil, err
			}
			if !opt.SpecializeFmt && !res.DropsFmt() {
				why := "fmt would stay linked"
				switch {
				case res.Rewritten == 0:
					why = "no specializable fmt call"
				case len(res.ImportedElsewhere) > 0:
					why = fmt.Sprintf("fmt is also imported by %s", strings.Join(firstN(res.ImportedElsewhere, 3), ", "))
				case res.Uses != res.Rewritten:
					why = fmt.Sprintf("%d of %d fmt references in the main module cannot be rewritten", res.Uses-res.Rewritten, res.Uses)
				}
				res.Overlay = nil
				res.Rewritten = 0
				rep.FmtSummary = "fmt specialization: not applied (" + why + "; -fmt forces it)"
			} else {
				rep.FmtSummary = res.Describe()
			}
			for p, b := range res.Overlay {
				if filepath.Base(p) != fmtspec.HelperFile {
					if nb, err := blankUnusedImports(p, b); err == nil {
						b = nb
					}
				}
				base[p] = b
			}
			rep.FmtRewritten = res.Rewritten
			logf("%s", rep.FmtSummary)
		}
		if opt.SpecializeTemplate {
			bg, err := graph.Load(baseGraph)
			if err != nil {
				return nil, err
			}
			goroot, _ := toolchain.GoEnv("GOROOT")
			res := tmplspec.Analyze(pkgs, func(name string) bool { return bg.ByName[name] != nil }, goroot)
			for p, b := range res.Overlay {
				base[p] = b
			}
			if res.Applicable {
				rep.TemplateNames = res.Names
			}
			rep.TemplateSummary = res.Summary()
			logf("%s", rep.TemplateSummary)
			for _, n := range res.Notes {
				logf("  note: %s", n)
			}
		}
	}

	var files map[string]*srcFile
	var lastGraph *graph.Graph
	var lastDecisions map[string]Decision
	analysisRounds := 0
	verified := false
	for iter := 1; iter <= opt.MaxRounds*3 && !verified; iter++ {
		rep.Rounds = iter
		t0 := time.Now()
		var err error
		// Always regenerate the rewritten files from the pristine sources
		// so that reverting a removal is just dropping it from the set.
		var failed []*unit
		files, failed, err = regenerate(removed, base, logf)
		if err != nil {
			return nil, err
		}
		for _, u := range failed {
			banned[unitKey(u)] = true
			rep.Reverted = append(rep.Reverted, Decision{Unit: u.String(), Reason: "cannot rewrite: " + u.rewriteErr, Round: iter})
		}
		overlayPath, err := writeOverlay(opt.WorkDir, files)
		if err != nil {
			return nil, err
		}
		bcfg := opt.Build
		bcfg.Overlay = overlayPath
		exe := filepath.Join(opt.WorkDir, fmt.Sprintf("round%d.exe", iter))
		gpath := filepath.Join(opt.WorkDir, fmt.Sprintf("round%d.graph", iter))
		if err := toolchain.Build(bcfg, exe, gpath); err != nil {
			be, ok := err.(*toolchain.BuildError)
			if !ok || len(removed) == 0 {
				return nil, err
			}
			// A rewrite did not compile: drop every removal in the
			// files mentioned by the compiler.
			n := 0
			for k, u := range removed {
				if strings.Contains(be.Output, u.file) || strings.Contains(be.Output, filepath.Base(u.file)) {
					delete(removed, k)
					banned[k] = true
					rep.Reverted = append(rep.Reverted, Decision{Unit: u.String(), Reason: "rewritten source did not compile", Round: iter})
					n++
				}
			}
			if n == 0 {
				return nil, err
			}
			logf("round %d: %d rewrites did not compile; reverted", iter, n)
			continue
		}
		size := fileSize(exe)
		rep.SizeAfter = size
		g, err := graph.Load(gpath)
		if err != nil {
			return nil, err
		}
		rep.ReflectMethodUsers = rep.ReflectMethodUsers[:0]
		rep.ReflectRoots = rep.ReflectRoots[:0]
		for _, s := range g.ReflectMethodUsers() {
			rep.ReflectMethodUsers = append(rep.ReflectMethodUsers, s.Name)
		}
		roots, _ := g.ReflectTriggers()
		for _, s := range roots {
			rep.ReflectRoots = append(rep.ReflectRoots, s.Name)
		}
		lastGraph = g

		// Post-check (sound, linker-based): a variable whose initializer
		// was removed must have disappeared from the binary. If anything
		// still references it, it would observe the zero value.
		nrev := 0
		for k, u := range removed {
			for _, v := range u.checkVars {
				sym := g.ByName[v]
				if sym == nil || !graph.IsDataKind(sym.Kind) {
					continue
				}
				var by []string
				for _, e := range sym.In {
					by = append(by, e.From.Name)
				}
				sort.Strings(by)
				if len(by) > 3 {
					by = append(by[:3], "...")
				}
				delete(removed, k)
				banned[k] = true
				rep.Reverted = append(rep.Reverted, Decision{Unit: u.String(), Reason: fmt.Sprintf("%s still referenced by %s", v, strings.Join(by, ", ")), Round: iter})
				nrev++
				if opt.Verbose {
					logf("  revert %s: %s", u, rep.Reverted[len(rep.Reverted)-1].Reason)
				}
				break
			}
		}
		if nrev > 0 {
			logf("round %d: binary %d bytes; %d removals reverted by the post-check", iter, size, nrev)
			continue
		}
		if analysisRounds >= opt.MaxRounds {
			verified = true
			break
		}
		analysisRounds++

		dead := map[string]bool{}
		relevant := map[string]bool{}
		for _, dv := range g.DeadVars() {
			if hasPrefixAny(dv.Pkg, exclude) {
				continue
			}
			dead[dv.Sym.Name] = true
			relevant[dv.Pkg] = true
			for _, in := range dv.Inits {
				if !hasPrefixAny(in.Pkg, exclude) {
					relevant[in.Pkg] = true
				}
			}
		}
		// Packages with initialization code in the binary may also have
		// variables that do not appear in the binary at all (nothing reads
		// them) while their initializer code still does; those are found
		// after loading types (see analyzeRound).
		for _, sy := range g.Syms {
			if graph.IsInitFunc(sy) && sy.Pkg != "" && !hasPrefixAny(sy.Pkg, exclude) {
				relevant[sy.Pkg] = true
			}
		}
		if iter == 1 {
			rep.DeadVars = len(dead)
		}
		logf("round %d: binary %d bytes, %d init-only variables in %d packages (build+graph %v)", iter, size, len(dead), len(relevant), time.Since(t0).Round(time.Millisecond))

		skip := map[string]bool{}
		for k := range removed {
			skip[k] = true
		}
		for k := range banned {
			skip[k] = true
		}
		decisions, newRemoved, err := analyzeRound(opt, g, files, dead, relevant, exclude, skip, iter)
		if err != nil {
			return nil, err
		}
		for k, d := range decisions {
			if lastDecisions == nil {
				lastDecisions = map[string]Decision{}
			}
			lastDecisions[k] = d
		}
		if len(newRemoved) == 0 {
			logf("round %d: nothing more to remove", iter)
			verified = true
			break
		}
		logf("round %d: removing %d initializers", iter, len(newRemoved))
		for _, u := range newRemoved {
			removed[unitKey(u)] = u
		}
	}
	if !verified {
		return nil, fmt.Errorf("did not converge after %d rounds", rep.Rounds)
	}
	for k, u := range removed {
		rep.Removed = append(rep.Removed, Decision{Unit: u.String(), Removed: true, Round: lastDecisions[k].Round})
	}
	sort.Slice(rep.Removed, func(i, j int) bool { return rep.Removed[i].Unit < rep.Removed[j].Unit })
	rep.Removed = rep.Removed[:0]
	for k := range removed {
		rep.Removed = append(rep.Removed, lastDecisions[k])
	}
	sort.Slice(rep.Removed, func(i, j int) bool { return rep.Removed[i].Unit < rep.Removed[j].Unit })
	for k, d := range lastDecisions {
		if _, ok := removed[k]; ok || d.Removed {
			continue
		}
		if d.OptedOut {
			rep.OptedOut = append(rep.OptedOut, d)
		} else {
			rep.Kept = append(rep.Kept, d)
		}
	}
	sort.Slice(rep.OptedOut, func(i, j int) bool { return rep.OptedOut[i].Unit < rep.OptedOut[j].Unit })
	sort.Slice(rep.Kept, func(i, j int) bool { return rep.Kept[i].Unit < rep.Kept[j].Unit })

	overlayPath, err := writeOverlay(opt.WorkDir, files)
	if err != nil {
		return nil, err
	}
	if opt.TemplateNameCosts && len(rep.TemplateNames) > 0 {
		if err := measureTemplateNames(opt, files, rep, logf); err != nil {
			return nil, err
		}
	}
	if opt.RuntimePrune && lastGraph != nil {
		goroot, _ := toolchain.GoEnv("GOROOT")
		feats := rtprune.Plan(func(n string) bool { return lastGraph.ByName[n] != nil })
		ov, err := rtprune.Overlay(goroot, feats, func(p string) []byte {
			if f, ok := files[p]; ok {
				return f.src
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		for p, b := range ov {
			files[p] = &srcFile{path: p, src: b}
			base[p] = b // also for BuildVariant (start-up comparison)
		}
		for _, f := range feats {
			rep.RuntimePruned = append(rep.RuntimePruned, f.Name)
		}
		if len(feats) > 0 {
			logf("runtime: pruning %s", strings.Join(rep.RuntimePruned, ", "))
		}
		if overlayPath, err = writeOverlay(opt.WorkDir, files); err != nil {
			return nil, err
		}
	}
	if opt.Reflect && opt.ReflectAllowFile == "" && lastGraph != nil {
		allow, err := reflectAllowlist(opt, lastGraph, files, rep, logf)
		if err != nil {
			return nil, err
		}
		opt.ReflectAllowFile = allow
	}
	if opt.ReflectAllowFile != "" {
		// Make a call to a dropped method explain itself.
		goroot, _ := toolchain.GoEnv("GOROOT")
		ov, err := reflecttrace.RuntimeMessage(goroot)
		if err != nil {
			return nil, err
		}
		for p, b := range ov {
			files[p] = &srcFile{path: p, src: b}
		}
		if overlayPath, err = writeOverlay(opt.WorkDir, files); err != nil {
			return nil, err
		}
		rep.ReflectApplied = true
	}
	if !rep.ReflectApplied && len(rep.ReflectRoots) > 0 && lastGraph != nil {
		rep.ReflectKeepAllBytes = lastGraph.NewRetention().RetainedBy(func(s *graph.Sym) bool { return s.ReflectOnly })
	}
	for p := range files {
		rep.OverlayFiles = append(rep.OverlayFiles, p)
	}
	sort.Strings(rep.OverlayFiles)
	icfReport := ""
	if opt.ICF {
		icfReport = filepath.Join(opt.WorkDir, "icf.txt")
	}
	readICF := func() {
		if data, err := os.ReadFile(icfReport); err == nil {
			var why string
			fmt.Sscan(string(data), &rep.ICFFunctions, &rep.ICFBytes, &why)
			rep.ICFNotApplied = strings.ReplaceAll(why, "-", " ")
		}
	}
	if opt.DryRun && opt.GraphOut != "" {
		bcfg := opt.Build
		bcfg.Overlay = overlayPath
		bcfg.ReflectAllow = opt.ReflectAllowFile
		bcfg.ICFReport = icfReport
		final := filepath.Join(opt.WorkDir, "final"+toolchain.ExeSuffix())
		if err := toolchain.Build(bcfg, final, opt.GraphOut); err != nil {
			return nil, err
		}
		rep.SizeAfter = fileSize(final)
		readICF()
	}
	if !opt.DryRun && opt.Output != "" {
		bcfg := opt.Build
		bcfg.Overlay = overlayPath
		bcfg.ReflectAllow = opt.ReflectAllowFile
		bcfg.ICFReport = icfReport
		if err := toolchain.Build(bcfg, opt.Output, opt.GraphOut); err != nil {
			return nil, err
		}
		rep.SizeAfter = fileSize(opt.Output)
		readICF()
		if rep.SizeAfter > rep.SizeBefore {
			// Nothing gained (section alignment can make a few bytes of
			// removed data cost more): ship the original build.
			data, err := os.ReadFile(baseline)
			if err != nil {
				return nil, err
			}
			if err := os.WriteFile(opt.Output, data, 0o755); err != nil {
				return nil, err
			}
			logf("result was %d bytes larger than the original; keeping the original binary", rep.SizeAfter-rep.SizeBefore)
			rep.SizeAfter = rep.SizeBefore
			rep.KeptOriginal = true
			rep.ICFFunctions, rep.ICFBytes = 0, 0
			if opt.GraphOut != "" {
				// The graph must describe the binary written.
				if err := toolchain.Build(opt.Build, filepath.Join(opt.WorkDir, "original"+toolchain.ExeSuffix()), opt.GraphOut); err != nil {
					return nil, err
				}
			}
		}
	}
	rep.st = &runState{opt: opt, removed: removed, base: base}
	return rep, nil
}

// runState is what BuildTest needs from a finished Run.
type runState struct {
	opt     Options
	removed map[string]*unit
	base    map[string][]byte
}

// regenerate rewrites pristine sources for the given removals.
func regenerate(removed map[string]*unit, base map[string][]byte, logf func(string, ...any)) (map[string]*srcFile, []*unit, error) {
	aliasRequests = map[string]map[string]bool{}
	var failed []*unit
	byFile := map[string][]*unit{}
	for _, u := range removed {
		byFile[u.file] = append(byFile[u.file], u)
	}
	files := map[string]*srcFile{}
	for path, b := range base {
		files[path] = &srcFile{path: path, src: b}
	}
	for path, us := range byFile {
		src, err := readFile(path, base)
		if err != nil {
			return nil, nil, err
		}
		out, err := rewriteFile(path, src, us)
		if err != nil {
			// Find the units that cannot be rewritten; keep the rest.
			var good []*unit
			for _, u := range us {
				if _, err1 := rewriteFile(path, src, []*unit{u}); err1 != nil {
					logf("note: cannot rewrite %s: %v", u, err1)
					delete(removed, unitKey(u))
					u.rewriteErr = err1.Error()
					failed = append(failed, u)
				} else {
					good = append(good, u)
				}
			}
			if len(good) == 0 {
				continue
			}
			if out, err = rewriteFile(path, src, good); err != nil {
				return nil, nil, err
			}
		}
		files[path] = &srcFile{path: path, pkg: us[0].pkg, src: out}
	}
	// Exported aliases for unexported types named by rewritten files.
	for path, decls := range aliasRequests {
		var src []byte
		if f, ok := files[path]; ok {
			src = f.src
		} else {
			b, err := readFile(path, base)
			if err != nil {
				return nil, nil, err
			}
			src = b
		}
		var lines []string
		for d := range decls {
			lines = append(lines, d)
		}
		sort.Strings(lines)
		out := append(append([]byte(nil), src...), []byte("\n// Aliases added by go-treeshake.\n"+strings.Join(lines, "\n")+"\n")...)
		files[path] = &srcFile{path: path, src: out}
	}
	return files, failed, nil
}

func unitKey(u *unit) string {
	if u.kind == unitInit {
		return fmt.Sprintf("%s|init|%d", u.file, u.initIdx)
	}
	return fmt.Sprintf("%s|var|%s", u.file, strings.Join(u.names, ","))
}

func fileSize(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return st.Size()
}

func hasPrefixAny(s string, ps []string) bool {
	for _, p := range ps {
		if s == p || (strings.HasSuffix(p, "/") && strings.HasPrefix(s, p)) {
			return true
		}
	}
	return false
}

// writeOverlay writes rewritten files and returns the overlay JSON path.
func writeOverlay(dir string, files map[string]*srcFile) (string, error) {
	repl := map[string]string{}
	for path, f := range files {
		dst := filepath.Join(dir, "overlay", strings.ReplaceAll(strings.TrimPrefix(path, "/"), ":", "_"))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(dst, f.src, 0o644); err != nil {
			return "", err
		}
		repl[path] = dst
	}
	data, _ := json.MarshalIndent(map[string]any{"Replace": repl}, "", "  ")
	p := filepath.Join(dir, "overlay.json")
	return p, os.WriteFile(p, data, 0o644)
}

func loadConfig(opt Options, mode packages.LoadMode, overlay map[string][]byte) *packages.Config {
	var bflags []string
	for i := 0; i < len(opt.Build.BuildArgs); i++ {
		a := opt.Build.BuildArgs[i]
		if a == "-tags" && i+1 < len(opt.Build.BuildArgs) {
			bflags = append(bflags, a, opt.Build.BuildArgs[i+1])
			i++
		} else if strings.HasPrefix(a, "-tags=") {
			bflags = append(bflags, a)
		}
	}
	bflags = append(bflags, opt.Build.ModCopy.BuildFlags()...)
	return &packages.Config{
		Mode:       mode,
		Dir:        opt.Build.Dir,
		Env:        append(os.Environ(), opt.Build.Env...),
		BuildFlags: bflags,
		Overlay:    overlay,
	}
}

// analyzeRound decides which units to remove in this round.
// modCache is read when needed: RedirectModCache may change it at start.
func modCache() string { v, _ := toolchain.GoEnv("GOMODCACHE"); return v }

func analyzeRound(opt Options, g *graph.Graph, files map[string]*srcFile, dead, relevant map[string]bool, exclude []string, alreadyRemoved map[string]bool, round int) (map[string]Decision, []*unit, error) {
	// 1. List packages (cheap) to find the files of relevant packages.
	cfg := loadConfig(opt, packages.NeedName|packages.NeedFiles|packages.NeedCompiledGoFiles|packages.NeedImports|packages.NeedDeps, nil)
	roots, err := packages.Load(cfg, opt.Build.Packages...)
	if err != nil {
		return nil, nil, err
	}
	overlay := map[string][]byte{}
	for p, f := range files {
		overlay[p] = f.src
	}
	fset := token.NewFileSet()
	counter := 0
	mc := modCache()
	var allUnits []*unit
	synthByName := map[string]*unit{} // pkg|synth -> unit
	packages.Visit(roots, nil, func(p *packages.Package) {
		lp := linkerPkgPath(p)
		if !relevant[lp] || hasPrefixAny(lp, exclude) {
			return
		}
		compiled := map[string]bool{}
		for _, f := range p.CompiledGoFiles {
			compiled[f] = true
		}
		for _, path := range p.GoFiles {
			if !compiled[path] {
				continue // cgo-processed file: skip
			}
			if mc != "" && strings.HasPrefix(path, mc+string(filepath.Separator)) {
				// The go command refuses overlays of module cache files;
				// dependencies can be rewritten only when vendored.
				continue
			}
			src, err := readFile(path, overlay)
			if err != nil {
				continue
			}
			sf := &srcFile{path: path, pkg: lp, src: src}
			out, err := prepareSynthetic(fset, sf, &counter)
			if err != nil {
				fmt.Fprintf(opt.Log, "warning: %s: %v\n", path, err)
				continue
			}
			overlay[path] = out
			for _, u := range sf.units {
				allUnits = append(allUnits, u)
				if u.kind == unitVar {
					synthByName[lp+"|"+u.synth] = u
				}
			}
		}
	})

	// 2. Load with syntax and types, then build SSA.
	t0 := time.Now()
	cfg = loadConfig(opt, packages.LoadAllSyntax, overlay)
	pkgs, err := packages.Load(cfg, opt.Build.Packages...)
	if err != nil {
		return nil, nil, err
	}
	var loadErrs []string
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		for _, e := range p.Errors {
			loadErrs = append(loadErrs, e.Error())
		}
	})
	if len(loadErrs) > 0 {
		n := len(loadErrs)
		if n > 10 {
			loadErrs = loadErrs[:10]
		}
		return nil, nil, fmt.Errorf("loading packages (%d errors):\n%s", n, strings.Join(loadErrs, "\n"))
	}
	prog, _ := ssautil.AllPackages(pkgs, ssa.InstantiateGenerics)
	prog.Build()
	fmt.Fprintf(opt.Log, "round %d: loaded and built SSA in %v\n", round, time.Since(t0).Round(time.Millisecond))

	// Package variables that are not in the binary at all are unused too.
	//
	// Except variables named in a //go:linkname directive: their linker
	// symbol is the linkname target (syscall.cgo_libc_setegid for
	// purego's fakecgo._cgo_libc_setegid), so they are absent under their
	// Go name, and the code reading them (runtime, syscall, assembly, the
	// linker itself) is invisible to the analysis. They are always live.
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		lp := linkerPkgPath(p)
		if !relevant[lp] || p.Types == nil {
			return
		}
		linknamed := linknameLocals(p.Syntax)
		sc := p.Types.Scope()
		for _, n := range sc.Names() {
			if _, ok := sc.Lookup(n).(*types.Var); ok && n != "_" {
				if linknamed[n] {
					delete(dead, lp+"."+n)
					continue
				}
				if g.ByName[lp+"."+n] == nil {
					dead[lp+"."+n] = true
				}
			}
		}
	})

	// 3. Map units to SSA functions.
	k := purity.DefaultKnowledge()
	if opt.FIPSInits {
		k.AssumeFIPSDisabled()
	}
	an := purity.NewAnalyzer(prog, k)
	an.MayRun = mayRun(prog, g)
	type unitInfo struct {
		u      *unit
		fn     *ssa.Function
		sum    *purity.Summary
		writes map[string]bool // non-benign globals written
		reads  map[string]bool
		reason string
		// optedOut: removable, but configuration says keep.
		optedOut bool
	}
	var infos []*unitInfo
	initFuncs := map[string][]*ssa.Function{} // file -> init#N in order
	for _, sp := range prog.AllPackages() {
		lp := sp.Pkg.Path()
		if sp.Pkg.Name() == "main" {
			lp = "main"
		}
		if !relevant[lp] {
			continue
		}
		for _, m := range sp.Members {
			fn, ok := m.(*ssa.Function)
			if !ok {
				continue
			}
			if u := synthByName[lp+"|"+fn.Name()]; u != nil {
				infos = append(infos, &unitInfo{u: u, fn: fn})
			}
		}
		if initFn := sp.Func("init"); initFn != nil {
			for _, b := range initFn.Blocks {
				for _, instr := range b.Instrs {
					if c, ok := instr.(*ssa.Call); ok {
						if callee := c.Call.StaticCallee(); callee != nil && strings.HasPrefix(callee.Name(), "init#") && callee.Syntax() != nil {
							file := prog.Fset.Position(callee.Syntax().Pos()).Filename
							initFuncs[file] = append(initFuncs[file], callee)
						}
					}
				}
			}
		}
	}
	for _, u := range allUnits {
		if u.kind != unitInit {
			continue
		}
		fns := initFuncs[u.file]
		// init#N are called in source order, which matches file order
		// within a file.
		sort.Slice(fns, func(i, j int) bool { return fns[i].Pos() < fns[j].Pos() })
		if u.initIdx < len(fns) {
			infos = append(infos, &unitInfo{u: u, fn: fns[u.initIdx]})
		}
	}

	// 4. Summaries.
	for _, ui := range infos {
		ui.sum = an.Summarize(ui.fn)
		ui.writes = map[string]bool{}
		ui.reads = map[string]bool{}
		for g := range ui.sum.WritesGlobals {
			n := globalLinkerName(g)
			if !k.BenignName(n) {
				ui.writes[n] = true
			}
		}
		for g := range ui.sum.ReadsGlobals {
			ui.reads[globalLinkerName(g)] = true
		}
	}
	// 5. Candidates: pure except writes to dead variables.
	cand := map[*unitInfo]bool{}
	for _, ui := range infos {
		if alreadyRemoved[unitKey(ui.u)] {
			continue
		}
		switch {
		case ui.sum.Unknown != "":
			ui.reason = "effects not analyzable: " + ui.sum.Unknown
		default:
			var live []string
			for w := range ui.writes {
				if !dead[w] {
					live = append(live, w)
				}
			}
			sort.Strings(live)
			if len(live) > 0 {
				ui.reason = "writes live state: " + strings.Join(live, " ")
			} else if ui.u.kind == unitVar && !allDead(ui.u, dead) {
				ui.reason = "variable is live"
			} else if ui.u.keepNote {
				ui.optedOut, ui.reason = true, "opted out by "+KeepDirective
			} else if opt.OptOut[ui.u.String()] {
				ui.optedOut, ui.reason = true, "opted out by plan"
			} else {
				cand[ui] = true
			}
		}
	}
	// Reads performed inside opaque (knowledge-modeled) functions, and in
	// units whose analysis stopped early, are not complete in the summary.
	// Add every global statically referenced from the unit's code (static
	// call graph, including opaque callees' bodies).
	sr := newStaticRefs(an)
	for _, ui := range infos {
		for g := range sr.refs(ui.fn) {
			ui.reads[globalLinkerName(g)] = true
		}
	}
	// 6. Fixpoint: a removed unit's writes must not be read by kept units.
	for {
		readsKept := map[string]string{}
		for _, ui := range infos {
			if !cand[ui] && !alreadyRemoved[unitKey(ui.u)] {
				for r := range ui.reads {
					if by, ok := readsKept[r]; !ok || ui.u.String() < by {
						readsKept[r] = ui.u.String()
					}
				}
			}
		}
		changed := false
		for ui := range cand {
			// Sorted, so that the reason given is the same on every run.
			ws := make([]string, 0, len(ui.writes))
			for w := range ui.writes {
				ws = append(ws, w)
			}
			sort.Strings(ws)
			for _, w := range ws {
				if by, ok := readsKept[w]; ok {
					delete(cand, ui)
					ui.reason = fmt.Sprintf("%s is read by kept initializer (%s)", w, by)
					changed = true
					break
				}
			}
		}
		if !changed {
			break
		}
	}
	decisions := map[string]Decision{}
	var removed []*unit
	for _, ui := range infos {
		if alreadyRemoved[unitKey(ui.u)] {
			continue
		}
		if ui.u.kind == unitVar && !anyDead(ui.u, dead) {
			continue // not interesting (live variable)
		}
		if ui.u.kind == unitInit && !cand[ui] && !ui.optedOut && !touchesDead(ui.writes, dead) {
			if opt.Verbose {
				fmt.Fprintf(opt.Log, "  %-5v %s %s\n", false, ui.u, ui.reason)
			}
			continue // not interesting (does not touch init-only state)
		}
		d := Decision{Unit: ui.u.String(), File: fmt.Sprintf("%s:%d", ui.u.file, ui.u.line), Removed: cand[ui], OptedOut: ui.optedOut, Reason: ui.reason, Round: round}
		if cand[ui] || ui.optedOut {
			d.Warnings = panicWarnings(k, ui.fn)
			d.Deterministic = deterministic(ui.sum)
		}
		decisions[unitKey(ui.u)] = d
		if cand[ui] {
			// Every variable the unit writes (its own, and package state
			// elsewhere such as counters and registries) must be unused in
			// the binary it is removed from.
			seenCV := map[string]bool{}
			if ui.u.kind == unitVar {
				for _, n := range ui.u.names {
					if n != "_" {
						seenCV[ui.u.pkg+"."+n] = true
					}
				}
			}
			for w := range ui.writes {
				if dead[w] {
					seenCV[w] = true
				}
			}
			ui.u.checkVars = ui.u.checkVars[:0]
			for v := range seenCV {
				ui.u.checkVars = append(ui.u.checkVars, v)
			}
			sort.Strings(ui.u.checkVars)
			removed = append(removed, ui.u)
		}
		if opt.Verbose {
			fmt.Fprintf(opt.Log, "  %-5v %s %s\n", cand[ui], ui.u, ui.reason)
		}
	}
	// Remember the type-checked packages for the rewriter.
	typesByPath = map[string]*packages.Package{}
	packages.Visit(pkgs, nil, func(p *packages.Package) { typesByPath[linkerPkgPath(p)] = p })
	return decisions, removed, nil
}

// typesByPath is the type information of the most recent load, used by the
// rewriter to print variable types.
var typesByPath map[string]*packages.Package

func allDead(u *unit, dead map[string]bool) bool {
	for _, n := range u.names {
		if n != "_" && !dead[u.pkg+"."+n] {
			return false
		}
	}
	return true
}

func anyDead(u *unit, dead map[string]bool) bool {
	for _, n := range u.names {
		if dead[u.pkg+"."+n] {
			return true
		}
	}
	return false
}

func globalLinkerName(g *ssa.Global) string {
	if g.Pkg != nil && g.Pkg.Pkg.Name() == "main" {
		return "main." + g.Name()
	}
	return purity.GlobalName(g)
}

// staticRefs computes, for a function, all package variables referenced by
// it or by any function it may call statically (closures included).
type staticRefs struct {
	an    *purity.Analyzer
	cache map[*ssa.Function]map[*ssa.Global]bool
	facts map[*ssa.Function]*fnFacts
	// methods caches interface method resolution: concrete type ->
	// method -> implementation (nil: none).
	methods typeutil.Map
}

// fnFacts is what refs needs from one function, extracted once.
type fnFacts struct {
	globals []*ssa.Global
	ifaceTs []types.Type
	invokes []*ssa.CallCommon
	succ    []*ssa.Function // static callees, closures and invoked function arguments
}

func newStaticRefs(an *purity.Analyzer) *staticRefs {
	return &staticRefs{an: an, cache: map[*ssa.Function]map[*ssa.Global]bool{}, facts: map[*ssa.Function]*fnFacts{}}
}

func (sr *staticRefs) factsOf(fn *ssa.Function) *fnFacts {
	if f, ok := sr.facts[fn]; ok {
		return f
	}
	f := &fnFacts{}
	sr.facts[fn] = f
	seenG := map[*ssa.Global]bool{}
	var ops []*ssa.Value
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			ops = instr.Operands(ops[:0])
			for _, op := range ops {
				if op != nil && *op != nil {
					if g, ok := (*op).(*ssa.Global); ok && !seenG[g] {
						seenG[g] = true
						f.globals = append(f.globals, g)
					}
				}
			}
			if mi, ok := instr.(*ssa.MakeInterface); ok {
				f.ifaceTs = append(f.ifaceTs, mi.X.Type())
			}
			// Only code that may run during initialization matters:
			// follow calls and function values handed to callees
			// that invoke them, but not function values that are
			// merely stored (those run later, if at all, and are
			// then live in the linker graph).
			ci, ok := instr.(ssa.CallInstruction)
			if !ok {
				continue
			}
			c := ci.Common()
			push := func(v ssa.Value) {
				switch v := v.(type) {
				case *ssa.Function:
					f.succ = append(f.succ, v)
				case *ssa.MakeClosure:
					f.succ = append(f.succ, v.Fn.(*ssa.Function))
				}
			}
			if c.IsInvoke() {
				f.invokes = append(f.invokes, c)
			} else {
				push(c.Value)
			}
			var calls []bool
			if callee := c.StaticCallee(); callee != nil && sr.an != nil {
				if sum := sr.an.Summarize(callee); sum.Unknown == "" {
					calls = sum.CallsParam
				}
			}
			for i, a := range c.Args {
				if calls != nil && (i >= len(calls) || !calls[i]) {
					continue
				}
				push(a)
			}
		}
	}
	return f
}

// method resolves an interface method call on concrete type t (nil if t does
// not implement the interface or has no such method).
func (sr *staticRefs) method(t types.Type, c *ssa.CallCommon) *ssa.Function {
	var m map[*types.Func]*ssa.Function
	if v := sr.methods.At(t); v != nil {
		m = v.(map[*types.Func]*ssa.Function)
	} else {
		m = map[*types.Func]*ssa.Function{}
		sr.methods.Set(t, m)
	}
	if fn, ok := m[c.Method]; ok {
		return fn
	}
	var fn *ssa.Function
	if iface, ok := c.Value.Type().Underlying().(*types.Interface); ok && !types.IsInterface(t) && types.Implements(t, iface) {
		if sel := sr.an.Prog.MethodSets.MethodSet(t).Lookup(c.Method.Pkg(), c.Method.Name()); sel != nil {
			fn = sr.an.Prog.MethodValue(sel)
		}
	}
	m[c.Method] = fn
	return fn
}

// refs returns the globals statically referenced by code root may run:
// static calls, closures, function arguments the callee invokes, and
// interface calls resolved against the concrete types converted to
// interfaces in that code (a local rapid type analysis).
func (sr *staticRefs) refs(root *ssa.Function) map[*ssa.Global]bool {
	if r, ok := sr.cache[root]; ok {
		return r
	}
	out := map[*ssa.Global]bool{}
	seen := map[*ssa.Function]bool{}
	stack := []*ssa.Function{root}
	var ifaceTs []types.Type
	seenT := typeutil.Map{}
	var invokes []*ssa.CallCommon
	checked := 0 // invokes[:checked] were checked against every type in ifaceTs[:typesAt]
	typesAt := 0
	visit := func(fn *ssa.Function) {
		if fn != nil && !seen[fn] {
			stack = append(stack, fn)
		}
	}
	for {
		for len(stack) > 0 {
			fn := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[fn] {
				continue
			}
			seen[fn] = true
			f := sr.factsOf(fn)
			for _, g := range f.globals {
				out[g] = true
			}
			for _, t := range f.ifaceTs {
				if seenT.At(t) == nil {
					seenT.Set(t, true)
					ifaceTs = append(ifaceTs, t)
				}
			}
			invokes = append(invokes, f.invokes...)
			for _, s := range f.succ {
				visit(s)
			}
		}
		// Resolve interface calls against the types seen: new calls
		// against all types, old calls against new types.
		for i, c := range invokes {
			from := 0
			if i < checked {
				from = typesAt
			}
			for _, t := range ifaceTs[from:] {
				visit(sr.method(t, c))
			}
		}
		checked, typesAt = len(invokes), len(ifaceTs)
		if len(stack) == 0 {
			break
		}
	}
	sr.cache[root] = out
	return out
}

// linkerFuncName converts an SSA function to the symbol name used by the
// linker, e.g. "sync.(*Once).Do".
func linkerFuncName(fn *ssa.Function) string {
	pkg := ""
	if fn.Pkg != nil {
		pkg = fn.Pkg.Pkg.Path()
		if fn.Pkg.Pkg.Name() == "main" {
			pkg = "main"
		}
	} else if o := fn.Object(); o != nil && o.Pkg() != nil {
		pkg = o.Pkg().Path()
	}
	if recv := fn.Signature.Recv(); recv != nil {
		t := recv.Type()
		ptr := false
		if p, ok := t.(*types.Pointer); ok {
			t, ptr = p.Elem(), true
		}
		tn := ""
		if n, ok := t.(*types.Named); ok {
			tn = n.Obj().Name()
		}
		if ptr {
			return fmt.Sprintf("%s.(*%s).%s", pkg, tn, fn.Name())
		}
		return fmt.Sprintf("%s.%s.%s", pkg, tn, fn.Name())
	}
	return pkg + "." + fn.Name()
}

func touchesDead(writes, dead map[string]bool) bool {
	for w := range writes {
		if dead[w] {
			return true
		}
	}
	return false
}

// panicWarnings flags initializers that deliberately validate something at
// start-up: a panic directly in the initializer, or a call to a Must-style
// helper (template.Must, regexp.MustCompile, ...). Removing those changes
// behavior when the validated input is invalid. Incidental panics deep in
// library code (index out of range, negative counts) are not reported.
// defaultFIPSMode returns the fips140 setting of the binary's default
// GODEBUG ("on", "only", ...), or "" if it has none or it is "off".
func defaultFIPSMode(exe string) string {
	bi, err := buildinfo.ReadFile(exe)
	if err != nil {
		return ""
	}
	for _, s := range bi.Settings {
		if s.Key != "DefaultGODEBUG" {
			continue
		}
		for _, kv := range strings.Split(s.Value, ",") {
			if v, ok := strings.CutPrefix(kv, "fips140="); ok && v != "off" {
				return v
			}
		}
	}
	return ""
}

func panicWarnings(k *purity.Knowledge, fn *ssa.Function) []string {
	var out []string
	add := func(s string) {
		for _, o := range out {
			if o == s {
				return
			}
		}
		out = append(out, s)
	}
	fns := append([]*ssa.Function{fn}, fn.AnonFuncs...)
	for _, f := range fns {
		reach := k.Reachable(f)
		for _, b := range f.Blocks {
			if reach != nil && !reach[b] {
				continue // only runs in a mode the user ruled out
			}
			for _, instr := range b.Instrs {
				switch in := instr.(type) {
				case *ssa.Panic:
					add("may panic: explicit panic in initializer")
				case ssa.CallInstruction:
					callee := in.Common().StaticCallee()
					if callee == nil {
						continue
					}
					n := callee.Name()
					if strings.HasPrefix(n, "Must") || strings.HasPrefix(n, "must") {
						add("may panic: calls " + callee.String())
					}
				}
			}
		}
	}
	return out
}

// reflectAllowlist runs the type flow analysis for every root reflection
// trigger of the final program and writes the allowlist file. It returns ""
// when there is nothing to do or the analysis cannot cover every trigger.
func reflectAllowlist(opt Options, g *graph.Graph, files map[string]*srcFile, rep *Report, logf func(string, ...any)) (string, error) {
	roots, _ := g.ReflectTriggers()
	if len(roots) == 0 {
		rep.ReflectSummary = "reflection allowlist: not needed (no reflective method lookup reachable)"
		return "", nil
	}
	t0 := time.Now()
	overlay := map[string][]byte{}
	for p, f := range files {
		overlay[p] = f.src
	}
	pkgs, err := packages.Load(loadConfig(opt, packages.LoadAllSyntax, overlay), opt.Build.Packages...)
	if err != nil {
		return "", err
	}
	prog, _ := ssautil.AllPackages(pkgs, ssa.InstantiateGenerics)
	prog.Build()
	byName := map[string]*ssa.Function{}
	for fn := range ssautil.AllFunctions(prog) {
		if fn.Parent() == nil {
			byName[linkerFuncName(fn)] = fn
		}
	}
	// Methods kept only by the keep-all-methods fallback are not in the
	// final binary unless their receiver is allowlisted, so they are left
	// out of the analysis; allowlisted receivers' methods are added back
	// and the analysis repeated until the allowlist is stable.
	extra := map[string]bool{}
	for _, t := range opt.ReflectExtraTypes {
		extra[t] = true
	}
	var allow map[string]bool
	var ok bool
	facts := 0
	for iter := 0; iter < 4; iter++ {
		keepRecv := map[string]bool{}
		for t := range allow {
			keepRecv[t] = true
		}
		for t := range extra {
			keepRecv[t] = true
		}
		a := reflflow.New(prog)
		a.Run(func(fn *ssa.Function) bool {
			s := g.ByName[linkerFuncName(fn)]
			if s == nil {
				return false
			}
			if s.ReflectOnly {
				recv := fn.Signature.Recv()
				return recv != nil && keepRecv[reflflow.TypeName(recv.Type())]
			}
			return true
		})
		if a.Exceeded() && os.Getenv("GOTREESHAKE_REFLFLOW_STATS") != "" {
			a.Stats()
		}
		if a.Exceeded() {
			rep.ReflectSummary = fmt.Sprintf("reflection allowlist: not applied (the type flow analysis exceeded its budget of %d facts after %v; GOTREESHAKE_REFLFLOW_BUDGET raises it, at about 2 bits of memory per fact and proportionally more time)", reflflow.DefaultBudget, time.Since(t0).Round(time.Second))
			logf("%s", rep.ReflectSummary)
			return "", nil
		}
		facts = a.Facts()
		var next map[string]bool
		next, ok = attributeTriggers(a, prog, roots, byName, rep)
		if sameSet(next, allow) {
			break
		}
		allow = next
	}
	if allow == nil {
		allow = map[string]bool{}
	}
	for _, t := range opt.ReflectExtraTypes {
		allow[t] = true
	}
	nroots := len(roots)
	if !ok {
		rep.ReflectSummary = "reflection allowlist: not applied (some reflective lookups could not be analyzed; see reflect_triggers)"
		logf("%s", rep.ReflectSummary)
		return "", nil
	}
	var names []string
	known := 0
	for n := range allow {
		names = append(names, n)
		if g.ByName["type:"+n] != nil {
			known++
		}
	}
	sort.Strings(names)
	path := filepath.Join(opt.WorkDir, "reflect-allow.txt")
	if err := os.WriteFile(path, []byte(strings.Join(names, "\n")+"\n"), 0o644); err != nil {
		return "", err
	}
	rep.ReflectSummary = fmt.Sprintf("reflection allowlist: %d receiver types for %d lookup site(s) (%d present as type descriptors; analysis %v, %d facts)", len(names), nroots, known, time.Since(t0).Round(time.Millisecond), facts)
	logf("%s", rep.ReflectSummary)
	return path, nil
}

func sameSet(a, b map[string]bool) bool {
	if len(a) != len(b) || (a == nil) != (b == nil) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// attributeTriggers computes the receiver types of every root trigger.
func attributeTriggers(a *reflflow.Analyzer, prog *ssa.Program, roots []*graph.Sym, byName map[string]*ssa.Function, rep *Report) (map[string]bool, bool) {
	rep.ReflectTriggers = nil
	allow := map[string]bool{}
	ok := true
	var iterRecvs []ssa.Value
	for _, r := range roots {
		tr := reflflow.Trigger{Func: r.Name}
		fn := byName[r.Name]
		var recvs []ssa.Value
		switch {
		case strings.HasPrefix(r.Name, "reflect.(*rtype).Methods") || strings.HasPrefix(r.Name, "reflect.Value.Methods"):
			// The Methods iterators enumerate their receiver's methods:
			// attribute them to the receivers at the iterator call sites.
			if iterRecvs == nil {
				iterRecvs = reflflow.MethodsIteratorCalls(prog)
			}
			recvs = append([]ssa.Value{}, iterRecvs...)
		case fn == nil:
			tr.Error = "function not found in the SSA program"
		case fn.Pkg != nil && fn.Pkg.Pkg.Path() == "reflect":
			tr.Error = "lookup inside package reflect cannot be attributed to receivers"
		default:
			recvs = reflflow.LookupCalls(fn)
			if len(recvs) == 0 {
				tr.Error = "no reflective method lookup found in the function body"
			}
		}
		set := map[string]bool{}
		tr.Precise = true
		upper := map[string]bool{}
		for _, rv := range recvs {
			if e := os.Getenv("GOTREESHAKE_REFLFLOW_EXPLAIN"); e != "" {
				a.Explain(rv, e)
			}
			for _, t := range a.ReceiverTypes(rv) {
				upper[reflflow.TypeName(t)] = true
			}
			ts, precise := a.Provenance(rv)
			tr.Precise = tr.Precise && precise
			for _, t := range ts {
				set[reflflow.TypeName(t)] = true
				if p, isPtr := t.(*types.Pointer); isPtr {
					set[reflflow.TypeName(p.Elem())] = true
				} else {
					set[reflflow.TypeName(types.NewPointer(t))] = true
				}
			}
		}
		tr.Upper = len(upper)
		for n := range set {
			tr.Types = append(tr.Types, n)
			allow[n] = true
		}
		sort.Strings(tr.Types)
		if tr.Error != "" {
			ok = false
		}
		rep.ReflectTriggers = append(rep.ReflectTriggers, tr)
	}
	return allow, ok
}

// measureTemplateNames links the program once per template method name with
// that name removed from the lookup switch; the size difference is what
// keeping the name costs (methods with that name on every type that may be
// stored in an interface).
func measureTemplateNames(opt Options, files map[string]*srcFile, rep *Report, logf func(string, ...any)) error {
	goroot, err := toolchain.GoEnv("GOROOT")
	if err != nil {
		return err
	}
	dir := filepath.Join(opt.WorkDir, "template-costs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	build := func(names []string, out string) (int64, error) {
		ov, err := tmplspec.OverlayFor(goroot, names)
		if err != nil {
			return 0, err
		}
		fs := map[string]*srcFile{}
		for p, f := range files {
			fs[p] = f
		}
		for p, b := range ov {
			fs[p] = &srcFile{path: p, src: b}
		}
		ovPath, err := writeOverlay(dir, fs)
		if err != nil {
			return 0, err
		}
		cfg := opt.Build
		cfg.Overlay = ovPath
		if err := toolchain.Build(cfg, out, ""); err != nil {
			return 0, err
		}
		return fileSize(out), nil
	}
	names := rep.TemplateNames
	if len(names) > 40 {
		logf("template name costs: measuring the first 40 of %d names", len(names))
		names = names[:40]
	}
	ref, err := build(rep.TemplateNames, filepath.Join(dir, "all.exe"))
	if err != nil {
		return err
	}
	rep.TemplateNameCosts = map[string]int64{}
	for _, n := range names {
		var rest []string
		for _, m := range rep.TemplateNames {
			if m != n {
				rest = append(rest, m)
			}
		}
		sz, err := build(rest, filepath.Join(dir, "without.exe"))
		if err != nil {
			return err
		}
		rep.TemplateNameCosts[n] = ref - sz
	}
	logf("template name costs measured for %d names", len(names))
	return nil
}

var nondeterministicPrefixes = []string{
	"os.", "(*os.", "syscall.", "internal/syscall", "time.Now", "time.now", "time.runtimeNano",
	"math/rand", "crypto/rand", "internal/godebug", "(*internal/godebug",
}

// deterministic reports whether an initializer's result depends only on
// the program text (heuristic: no environment, file, clock or randomness
// access, directly or through modeled functions).
func deterministic(s *purity.Summary) bool {
	if s.Unknown != "" {
		return false
	}
	for fn := range s.OpaqueCalls {
		if hasPrefixAnyStr(purity.FuncName(fn), nondeterministicPrefixes) {
			return false
		}
	}
	for g := range s.ReadsGlobals {
		switch purity.GlobalName(g) {
		case "os.Args", "syscall.envs", "syscall.env", "os.Stdin":
			return false
		}
	}
	return true
}

func hasPrefixAnyStr(s string, ps []string) bool {
	for _, p := range ps {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func firstN(xs []string, n int) []string {
	if len(xs) > n {
		return append(append([]string(nil), xs[:n]...), "...")
	}
	return xs
}

// mayRun over-approximates the functions that can run in the binary g was
// built from: functions in the binary, generic and synthetic functions (whose
// symbol names are not matched reliably), and everything they reference
// (static callees, closures, function values), which covers inlined code.
func mayRun(prog *ssa.Program, g *graph.Graph) func(*ssa.Function) bool {
	all := ssautil.AllFunctions(prog)
	live := map[*ssa.Function]bool{}
	var queue []*ssa.Function
	mark := func(fn *ssa.Function) {
		if fn != nil && !live[fn] {
			live[fn] = true
			queue = append(queue, fn)
		}
	}
	for fn := range all {
		if fn.Synthetic != "" || fn.TypeParams().Len() > 0 || len(fn.TypeArgs()) > 0 || fn.Pkg == nil || g.ByName[linkerFuncName(fn)] != nil {
			mark(fn)
		}
	}
	var ops []*ssa.Value
	for len(queue) > 0 {
		fn := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, anon := range fn.AnonFuncs {
			mark(anon)
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				ops = instr.Operands(ops[:0])
				for _, op := range ops {
					if op == nil {
						continue
					}
					if f, ok := (*op).(*ssa.Function); ok {
						mark(f)
					}
				}
			}
		}
	}
	return func(fn *ssa.Function) bool { return live[fn] }
}

// linknameLocals returns the local names given in //go:linkname directives
// of the files (push, pull and same-name forms alike).
func linknameLocals(files []*ast.File) map[string]bool {
	out := map[string]bool{}
	for _, f := range files {
		for _, cg := range f.Comments {
			for _, c := range cg.List {
				rest, ok := strings.CutPrefix(c.Text, "//go:linkname ")
				if !ok {
					continue
				}
				if fs := strings.Fields(rest); len(fs) > 0 {
					out[fs[0]] = true
				}
			}
		}
	}
	return out
}
