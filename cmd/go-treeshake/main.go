// Command go-treeshake removes package initializers whose results are never used
// by the program, so that the linker can drop the code and data they
// reference.
//
// Usage:
//
//	go-treeshake build [-o out] [-work dir] [-v] [build flags] [packages]
//	go-treeshake analyze [flags] [packages]      (like build, but no output)
//	go-treeshake bloat [-why sym|pkg] [packages] (what keeps the bytes)
//	go-treeshake inspect binary                  (ELF, PE, Mach-O, wasm)
//	go-treeshake diff old new                    (symbol size diff)
//	go-treeshake patch -disable pkg.init.0 -o out binary
//	go-treeshake inittrace binary [args...]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/pprof"
	"sort"
	"strings"
	"time"

	"github.com/shibukawa/go-treeshake/internal/analyze"
	"github.com/shibukawa/go-treeshake/internal/binfmt"
	"github.com/shibukawa/go-treeshake/internal/inittrace"
	"github.com/shibukawa/go-treeshake/internal/plan"
	"github.com/shibukawa/go-treeshake/internal/reflecttrace"
	"github.com/shibukawa/go-treeshake/internal/testrun"
	"github.com/shibukawa/go-treeshake/internal/toolchain"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	if p := os.Getenv("GOTREESHAKE_CPUPROFILE"); p != "" && os.Args[1] != "toolexec" {
		// Profiling go-treeshake itself (development).
		if f, err := os.Create(p); err == nil {
			pprof.StartCPUProfile(f)
			defer pprof.StopCPUProfile()
		}
	}
	if os.Args[1] != "toolexec" {
		if err := toolchain.RedirectModCache(); err != nil {
			fmt.Fprintln(os.Stderr, "go-treeshake:", err)
			os.Exit(1)
		}
	}
	switch os.Args[1] {
	case "toolexec":
		err = toolchain.Toolexec(os.Args[2:])
		if ee, ok := err.(interface{ ExitCode() int }); ok {
			os.Exit(ee.ExitCode())
		}
	case "build", "analyze", "plan":
		err = runBuild(os.Args[1], os.Args[2:])
	case "inspect":
		err = runInspect(os.Args[2:])
	case "diff":
		err = runDiff(os.Args[2:])
	case "patch":
		err = runPatch(os.Args[2:])
	case "inittrace":
		err = runInittrace(os.Args[2:])
	case "reflect-trace":
		err = runReflectTrace(os.Args[2:])
	case "test":
		err = runTest(os.Args[2:])
	case "bloat":
		err = runBloat(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "go-treeshake:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  go-treeshake build   [-o out] [-work dir] [-rounds n] [-v] [-json report.json] [-exclude p1,p2]
                   [-no-fmt] [-no-template] [-no-reflect] [-no-runtime] [-no-deps] [-fips-inits] [go build flags] [packages]
                   a drop-in replacement for go build: other flags (-ldflags, -tags, -trimpath, ...) go to go build
                   fmt/template/reflect/runtime are on by default (fmt only when it drops fmt; -fmt forces it)
  go-treeshake analyze [same flags]            report only, no output binary
  go-treeshake plan    [-plan go-treeshake.yaml] [same flags]   write/update the plan file (no output binary)
                   build -plan go-treeshake.yaml follows it; set "action: keep" to opt out
  go-treeshake bloat   [-top n] [-why sym|pkg] [-shaken] [-graph file] [go-treeshake flags] [go build flags] [packages]
                   what keeps the bytes in the binary: retained sizes from the dominator tree of the
                   linker graph, per symbol and per package, and why a symbol or package is kept;
                   -shaken analyzes the result of go-treeshake (runs the analysis first)
  go-treeshake inspect binary                  list init tasks and init-only data (ELF/PE/Mach-O/wasm)
  go-treeshake diff old new                    compare symbol sizes per package
  go-treeshake patch -disable sym[,sym] -o out binary   skip init functions at run time (ELF/PE/Mach-O)
  go-treeshake inittrace binary [args...]      run with GODEBUG=inittrace=1 and summarize
  go-treeshake test [-main .] [-plan go-treeshake.yaml] [-run regexp] [-startup-args "..."] [go-treeshake flags] [packages (default ./...)]
                   validate the removals decided for -main with the packages' tests (stripped vs original
                   test binaries), trace reflective lookups, compare start-up system calls (strace)
  go-treeshake reflect-trace [-plan go-treeshake.yaml] [build flags] package [-- args...]
                   run an instrumented build and record the receiver types of reflective
                   method lookups; types missed by the static analysis are added to the plan

GOOS/GOARCH/CGO_ENABLED are taken from the environment.`)
	os.Exit(2)
}

func runBuild(mode string, args []string) error {
	fs := flag.NewFlagSet(mode, flag.ExitOnError)
	out := fs.String("o", "", "output binary")
	work := fs.String("work", "", "work directory (default: temporary)")
	rounds := fs.Int("rounds", 4, "maximum analysis rounds")
	verbose := fs.Bool("v", false, "print every decision")
	jsonOut := fs.String("json", "", "write JSON report")
	graphOut := fs.String("graph", "", "write the linker graph of the final binary (for go-treeshake bloat -graph)")
	sf := addSpecFlags(fs)
	reflectAllow := fs.String("reflect-allow", "", "file of receiver types (one per line) whose exported methods reflection may call; restricts the linker's keep-all-methods fallback")
	planFile := fs.String("plan", "", "plan file (YAML) listing removable initializers; entries with action: keep are not removed")
	exclude := fs.String("exclude", "", "comma separated package paths (prefix with / suffix) never to modify")
	ours, goArgs, err := splitArgs(fs, args)
	if err != nil {
		return err
	}
	fs.Parse(ours)
	if mode == "plan" && *planFile == "" {
		*planFile = "go-treeshake.yaml"
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	var pl *plan.Plan
	if *planFile != "" {
		var err error
		if pl, err = plan.Load(*planFile); err != nil {
			return err
		}
		if pl == nil {
			pl = &plan.Plan{}
		}
	}
	spec := sf.resolve(set, pl)
	buildArgs, pkgs := splitBuildArgs(goArgs)
	if *work == "" {
		d, err := os.MkdirTemp("", "go-treeshake-")
		if err != nil {
			return err
		}
		*work = d
	}
	if mode == "build" && *out == "" {
		*out = filepath.Base(mustAbs(pkgs[0]))
		if sfx := toolchain.ExeSuffix(); sfx != "" {
			*out += sfx // GOOS=windows, also when it is the host
		} else if os.Getenv("GOARCH") == "wasm" {
			*out += ".wasm"
		}
	}
	var excl []string
	if *exclude != "" {
		excl = strings.Split(*exclude, ",")
	}
	cwd, _ := os.Getwd()
	rep, err := analyze.Run(analyze.Options{
		Build:              toolchain.Config{Dir: cwd, Packages: pkgs, BuildArgs: buildArgs},
		Output:             *out,
		WorkDir:            *work,
		MaxRounds:          *rounds,
		Exclude:            excl,
		Log:                os.Stderr,
		Verbose:            *verbose,
		DryRun:             mode != "build",
		GraphOut:           *graphOut,
		OptOut:             pl.OptOut(),
		ReflectAllowFile:   *reflectAllow,
		Reflect:            spec.reflect,
		FIPSInits:          spec.fips,
		RuntimePrune:       spec.runtime,
		ICF:                spec.icf,
		Deps:               spec.deps,
		ReflectExtraTypes:  pl.ReflectExtras(),
		SpecializeFmt:      spec.fmtForce,
		FmtAuto:            spec.fmtAuto,
		SpecializeTemplate: spec.template,
		TemplateNameCosts:  mode == "plan" && spec.template,
	})
	if err != nil {
		return err
	}
	fmt.Printf("removed %d initializers in %d rounds\n", len(rep.Removed), rep.Rounds)
	for _, d := range rep.Removed {
		fmt.Printf("  - %s\n", d.Unit)
	}
	if rep.FmtSummary != "" {
		fmt.Println(rep.FmtSummary)
	}
	if rep.TemplateSummary != "" {
		fmt.Println(rep.TemplateSummary)
	}
	if len(rep.RuntimePruned) > 0 {
		fmt.Printf("runtime: removed %s (cannot be enabled by this program)\n", strings.Join(rep.RuntimePruned, ", "))
	}
	if rep.ICFFunctions > 0 {
		fmt.Printf("identical code folding: %d functions folded into identical ones (%d bytes of code)\n", rep.ICFFunctions, rep.ICFBytes)
	} else if rep.ICFNotApplied != "" {
		fmt.Printf("identical code folding: not applied (%s)\n", rep.ICFNotApplied)
	}
	if rep.ReflectSummary != "" {
		fmt.Println(rep.ReflectSummary)
		for _, t := range rep.ReflectTriggers {
			if t.Error != "" {
				fmt.Printf("    %s: %s\n", t.Func, t.Error)
			} else {
				how := "provenance"
				if !t.Precise {
					how = "provenance with flow-analysis fallback"
				}
				fmt.Printf("    %s: %d types (%s; flow-analysis upper bound %d)\n", t.Func, len(t.Types), how, t.Upper)
			}
		}
	}
	if len(rep.ReflectRoots) > 0 && rep.ReflectApplied {
		fmt.Printf("reflection: %d lookup site(s) restricted by the allowlist:\n", len(rep.ReflectRoots))
		for _, n := range rep.ReflectRoots {
			fmt.Println("    " + n)
		}
	} else if len(rep.ReflectRoots) > 0 {
		why := "the reflection allowlist is turned off by -no-reflect"
		if spec.reflect {
			why = "the reflection allowlist was not applied, see above"
		}
		cost := ""
		if rep.ReflectKeepAllBytes > 0 {
			cost = fmt.Sprintf("; about %d bytes are kept only for this", rep.ReflectKeepAllBytes)
		}
		fmt.Printf("note: reflection may call any exported method because of %d function(s); the linker keeps all exported methods of types used in interfaces (%s%s):\n", len(rep.ReflectRoots), why, cost)
		for _, n := range rep.ReflectRoots {
			if strings.HasPrefix(n, "text/template.") && rep.TemplateSummary != "" && len(rep.TemplateNames) == 0 {
				n += " (template lookups; removed by the template specialization when it applies, see above)"
			}
			fmt.Println("    " + n)
		}
		if n := len(rep.ReflectMethodUsers) - len(rep.ReflectRoots); n > 0 {
			fmt.Printf("    (+%d more only kept as a consequence of the above)\n", n)
		}
	}
	fmt.Printf("size: %d -> %d bytes (%+d, %.2f%%)\n", rep.SizeBefore, rep.SizeAfter, rep.SizeAfter-rep.SizeBefore,
		100*float64(rep.SizeAfter-rep.SizeBefore)/float64(rep.SizeBefore))
	fmt.Printf("work dir: %s\n", *work)
	if pl != nil {
		goos, _ := toolchain.GoEnv("GOOS")
		goarch, _ := toolchain.GoEnv("GOARCH")
		goroot, _ := toolchain.GoEnv("GOROOT")
		sf.record(set, pl)
		pl.Merge(rep, goos+"/"+goarch, goroot)
		if err := pl.Save(*planFile); err != nil {
			return err
		}
		keep := 0
		for _, e := range pl.Initializers {
			if e.Action == plan.Keep {
				keep++
			}
		}
		fmt.Printf("plan: %s (%d entries, %d opted out)\n", *planFile, len(pl.Initializers), keep)
	}
	if *jsonOut != "" {
		data, _ := json.MarshalIndent(rep, "", "  ")
		return os.WriteFile(*jsonOut, data, 0o644)
	}
	return nil
}

func mustAbs(p string) string {
	a, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return a
}

func runInspect(args []string) error {
	fs := flag.NewFlagSet("inspect", flag.ExitOnError)
	top := fs.Int("top", 15, "packages to list")
	fs.Parse(args)
	if fs.NArg() != 1 {
		usage()
	}
	b, err := binfmt.Open(fs.Arg(0))
	if err != nil {
		return err
	}
	return binfmt.Report(os.Stdout, b, *top)
}

func runDiff(args []string) error {
	if len(args) != 2 {
		usage()
	}
	a, err := binfmt.Open(args[0])
	if err != nil {
		return err
	}
	b, err := binfmt.Open(args[1])
	if err != nil {
		return err
	}
	return binfmt.Diff(os.Stdout, a, b)
}

func runPatch(args []string) error {
	fs := flag.NewFlagSet("patch", flag.ExitOnError)
	disable := fs.String("disable", "", "comma separated init function symbols to skip")
	out := fs.String("o", "", "output file")
	fs.Parse(args)
	if fs.NArg() != 1 || *disable == "" || *out == "" {
		usage()
	}
	return binfmt.PatchInit(fs.Arg(0), *out, strings.Split(*disable, ","), os.Stdout)
}

func runInittrace(args []string) error {
	if len(args) < 1 {
		usage()
	}
	return inittrace.Run(os.Stdout, args[0], args[1:])
}

func runReflectTrace(args []string) error {
	fs := flag.NewFlagSet("reflect-trace", flag.ExitOnError)
	planFile := fs.String("plan", "go-treeshake.yaml", "plan file to update (reflect_extra_types)")
	keep := fs.String("o", "", "keep the instrumented binary at this path")
	var progArgs []string
	for i, a := range args {
		if a == "--" {
			args, progArgs = args[:i], args[i+1:]
			break
		}
	}
	fs.Parse(args)
	rest := fs.Args()
	var buildArgs, pkgs []string
	for _, a := range rest {
		if strings.HasPrefix(a, "-") {
			buildArgs = append(buildArgs, a)
		} else {
			pkgs = append(pkgs, a)
		}
	}
	if len(pkgs) == 0 {
		pkgs = []string{"."}
	}
	goroot, err := toolchain.GoEnv("GOROOT")
	if err != nil {
		return err
	}
	ov, err := reflecttrace.Overlay(goroot)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "go-treeshake-trace-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	repl := map[string]string{}
	for p, b := range ov {
		dst := filepath.Join(dir, filepath.Base(p))
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return err
		}
		repl[p] = dst
	}
	ovData, _ := json.Marshal(map[string]any{"Replace": repl})
	ovPath := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(ovPath, ovData, 0o644); err != nil {
		return err
	}
	bin := *keep
	if bin == "" {
		bin = filepath.Join(dir, "traced"+toolchain.ExeSuffix())
	}
	cwd, _ := os.Getwd()
	if err := toolchain.Build(toolchain.Config{Dir: cwd, Packages: pkgs, BuildArgs: buildArgs, Overlay: ovPath}, bin, ""); err != nil {
		return err
	}
	cmd := exec.Command(bin, progArgs...)
	cmd.Stdin, cmd.Stdout = os.Stdin, os.Stdout
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	seen := reflecttrace.Parse(stderr, os.Stderr)
	runErr := cmd.Wait()
	fmt.Printf("reflect-trace: %d receiver types looked up at run time\n", len(seen))

	pl, err := plan.Load(*planFile)
	if err != nil {
		return err
	}
	static := map[string]bool{}
	if pl != nil {
		for _, t := range pl.ReflectTriggers {
			for _, ty := range t.Types {
				static[ty] = true
			}
		}
		for _, ty := range pl.ReflectExtraTypes {
			static[ty] = true
		}
	}
	var missed []string
	for _, t := range seen {
		mark := ""
		if pl != nil && !static[t] {
			mark = "   <- not in the plan (missed by the static analysis)"
			missed = append(missed, t)
		}
		fmt.Printf("    %s%s\n", t, mark)
	}
	if pl != nil && len(missed) > 0 {
		pl.ReflectExtraTypes = append(pl.ReflectExtraTypes, missed...)
		sort.Strings(pl.ReflectExtraTypes)
		if err := pl.Save(*planFile); err != nil {
			return err
		}
		fmt.Printf("added %d types to reflect_extra_types in %s\n", len(missed), *planFile)
	} else if pl == nil {
		fmt.Printf("(no plan file %s: run go-treeshake plan -reflect first to compare)\n", *planFile)
	}
	if runErr != nil {
		fmt.Printf("note: the program exited with %v\n", runErr)
	}
	return nil
}

func runTest(args []string) error {
	fs := flag.NewFlagSet("test", flag.ExitOnError)
	mainPkg := fs.String("main", ".", "program whose removals are validated")
	planFile := fs.String("plan", "", "plan file: options and opt-outs are read from it; missing reflection types and verified warnings are written back")
	run := fs.String("run", "", "only run tests matching this regexp (-test.run)")
	timeout := fs.Duration("timeout", 10*time.Minute, "timeout per test binary")
	noStartup := fs.Bool("no-startup", false, "skip the start-up comparison of the program")
	noStrace := fs.Bool("no-strace", false, "do not trace system calls during start-up")
	startupArgs := fs.String("startup-args", "", "arguments for the program in the start-up comparison")
	work := fs.String("work", "", "work directory (default: temporary)")
	jsonOut := fs.String("json", "", "write a JSON report")
	sf := addSpecFlags(fs)
	fs.Parse(args)
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	patterns := fs.Args()
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	var pl *plan.Plan
	if *planFile != "" {
		var err error
		if pl, err = plan.Load(*planFile); err != nil {
			return err
		}
		if pl == nil {
			return fmt.Errorf("%s: no such plan file (create it with go-treeshake plan)", *planFile)
		}
	}
	spec := sf.resolve(set, pl)
	if *work == "" {
		d, err := os.MkdirTemp("", "go-treeshake-test-")
		if err != nil {
			return err
		}
		*work = d
	}
	cwd, _ := os.Getwd()
	opt := testrun.Options{
		Analyze: analyze.Options{
			Build:              toolchain.Config{Dir: cwd, Packages: []string{*mainPkg}},
			WorkDir:            *work,
			Log:                io.Discard,
			SpecializeFmt:      spec.fmtForce,
			FmtAuto:            spec.fmtAuto,
			SpecializeTemplate: spec.template,
			Reflect:            spec.reflect,
			FIPSInits:          spec.fips,
			RuntimePrune:       spec.runtime,
			Deps:               spec.deps,
			OptOut:             pl.OptOut(),
			ReflectExtraTypes:  pl.ReflectExtras(),
		},
		TestPatterns: patterns,
		Run:          *run,
		Timeout:      *timeout,
		Startup:      !*noStartup,
		Strace:       !*noStrace,
		StartupArgs:  strings.Fields(*startupArgs),
		Log:          os.Stderr,
	}
	rep, err := testrun.Run(opt)
	if err != nil {
		return err
	}
	fmt.Printf("\ntests: %d packages, %d with regressions\n", len(rep.Packages), rep.Regressions())
	for _, p := range rep.Packages {
		if len(p.Regressions) > 0 || p.Error != "" {
			fmt.Printf("    %s: %s%s\n", p.Pkg, strings.Join(p.Regressions, ", "), p.Error)
		}
	}
	excluded := 0
	for _, p := range rep.Packages {
		excluded += len(p.Excluded)
	}
	if excluded > 0 {
		fmt.Printf("removals not applied to some test binaries because test code uses the variable: %d (expected; they are kept in those tests only)\n", excluded)
	}
	fmt.Printf("reflection: %d receiver types looked up during tests", len(rep.ReflectSeen))
	if rep.Prod.ReflectApplied {
		fmt.Printf(", %d not in the allowlist", len(rep.ReflectMissing))
	}
	fmt.Println()
	for _, t := range rep.ReflectMissing {
		fmt.Println("    missing: " + t)
	}
	if rep.StartupChecked {
		fmt.Printf("start-up: original initialized=%v, stripped initialized=%v\n", rep.InitDoneOrig, rep.InitDoneStripped)
		if rep.StartupNote != "" {
			fmt.Printf("    %s\n", strings.TrimSuffix(rep.StartupNote, "; "))
		}
		if len(rep.SyscallDiff) > 0 {
			fmt.Printf("    system calls during initialization that differ (%d, %d possibly state-changing):\n", len(rep.SyscallDiff), len(rep.StateChanging))
			for _, d := range rep.SyscallDiff {
				mark := ""
				for _, sc := range rep.StateChanging {
					if sc == d {
						mark = "   <- state-changing"
					}
				}
				fmt.Printf("      %s%s\n", d, mark)
			}
		} else if !*noStrace {
			fmt.Println("    no difference in system calls during initialization")
		}
		fmt.Printf("    %d \"may panic\" warnings verified (deterministic initializers; the original program initialized)\n", len(rep.VerifiedWarnings))
	}
	if pl != nil {
		goos, _ := toolchain.GoEnv("GOOS")
		goarch, _ := toolchain.GoEnv("GOARCH")
		goroot, _ := toolchain.GoEnv("GOROOT")
		pl.Merge(rep.Prod, goos+"/"+goarch, goroot)
		added := pl.AddReflectTypes(rep.ReflectMissing)
		nv := pl.MarkVerified(rep.VerifiedWarnings, "initialization completed in the original program; the initializer is deterministic")
		if err := pl.Save(*planFile); err != nil {
			return err
		}
		fmt.Printf("plan %s updated: %d reflection types added, %d warnings marked verified\n", *planFile, added, nv)
	}
	if *jsonOut != "" {
		data, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(*jsonOut, data, 0o644); err != nil {
			return err
		}
	}
	if rep.Regressions() > 0 {
		return fmt.Errorf("%d packages with regressions", rep.Regressions())
	}
	return nil
}

// specFlags are the optional transformations. fmt, template, reflect and
// runtime are on by default and can be turned off with -no-<name> (or
// -<name>=false, or in the plan file); -fips-inits is opt-in because it
// changes behavior under GODEBUG=fips140=on.
type specFlags struct {
	fmt, template, reflect, runtime, deps, icf, fips       *bool
	noFmt, noTemplate, noReflect, noRuntime, noDeps, noICF *bool
}

type spec struct {
	fmtForce, fmtAuto, template, reflect, runtime, deps, icf, fips bool
}

func addSpecFlags(fs *flag.FlagSet) *specFlags {
	return &specFlags{
		fmt:        fs.Bool("fmt", true, "specialize simple fmt calls in the main module; by default only when that drops fmt entirely, -fmt forces it"),
		template:   fs.Bool("template", true, "restrict text/template's reflective method lookup to the names used in the program's templates (when all templates are known)"),
		reflect:    fs.Bool("reflect", true, "restrict the keep-all-methods fallback of reflection to the receiver types found by type flow analysis (plus plan reflect_extra_types)"),
		runtime:    fs.Bool("runtime", true, "remove runtime subsystems the program cannot enable (execution tracer without runtime/trace, CPU profiler without runtime/pprof)"),
		deps:       fs.Bool("deps", true, "also rewrite third-party modules from the module cache (built from copies; the binary records the original modules)"),
		icf:        fs.Bool("icf", true, "fold identical functions into one (amd64, arm64); stack traces and runtime.FuncForPC then show the name and lines of the function kept"),
		fips:       fs.Bool("fips-inits", false, "also remove FIPS 140 module initializers (self-test registrations); only for programs never run with GODEBUG=fips140=on"),
		noFmt:      fs.Bool("no-fmt", false, "disable the fmt specialization"),
		noTemplate: fs.Bool("no-template", false, "disable the text/template specialization"),
		noReflect:  fs.Bool("no-reflect", false, "disable the reflection allowlist"),
		noRuntime:  fs.Bool("no-runtime", false, "disable runtime pruning"),
		noDeps:     fs.Bool("no-deps", false, "leave modules in the module cache unchanged"),
		noICF:      fs.Bool("no-icf", false, "disable identical code folding"),
	}
}

// resolve applies, in order of precedence: flags given on the command line,
// the plan file, the defaults.
func (f *specFlags) resolve(set map[string]bool, pl *plan.Plan) spec {
	pick := func(name string, on, off *bool, fromPlan *bool) bool {
		switch {
		case set["no-"+name] && *off:
			return false
		case set[name]:
			return *on
		case fromPlan != nil:
			return *fromPlan
		}
		return *on // default
	}
	var pf, pt, pr, prt, pd, pi *bool
	if pl != nil {
		pf, pt, pr, prt, pd, pi = pl.Fmt, pl.Template, pl.Reflect, pl.Runtime, pl.Deps, pl.ICF
	}
	s := spec{
		template: pick("template", f.template, f.noTemplate, pt),
		reflect:  pick("reflect", f.reflect, f.noReflect, pr),
		runtime:  pick("runtime", f.runtime, f.noRuntime, prt),
		deps:     pick("deps", f.deps, f.noDeps, pd),
		icf:      pick("icf", f.icf, f.noICF, pi),
		fips:     *f.fips,
	}
	fmtOn := pick("fmt", f.fmt, f.noFmt, pf)
	explicit := set["fmt"] && *f.fmt || !set["fmt"] && !set["no-fmt"] && pf != nil && *pf
	s.fmtForce = fmtOn && explicit
	s.fmtAuto = fmtOn && !explicit
	return s
}

// record stores explicit choices in the plan (defaults are not written, so
// changing a default later applies to existing plans too).
func (f *specFlags) record(set map[string]bool, pl *plan.Plan) {
	val := func(name string, on, off *bool, cur **bool) {
		switch {
		case set["no-"+name] && *off:
			v := false
			*cur = &v
		case set[name]:
			v := *on
			*cur = &v
		}
	}
	val("fmt", f.fmt, f.noFmt, &pl.Fmt)
	val("template", f.template, f.noTemplate, &pl.Template)
	val("reflect", f.reflect, f.noReflect, &pl.Reflect)
	val("runtime", f.runtime, f.noRuntime, &pl.Runtime)
	val("deps", f.deps, f.noDeps, &pl.Deps)
	val("icf", f.icf, f.noICF, &pl.ICF)
}

// goValueFlags are go build flags that take a separate value.
var goValueFlags = map[string]bool{
	"ldflags": true, "gcflags": true, "asmflags": true, "gccgoflags": true, "tags": true,
	"mod": true, "modfile": true, "p": true, "pkgdir": true, "installsuffix": true,
	"buildmode": true, "compiler": true, "pgo": true, "covermode": true, "coverpkg": true,
	"buildvcs": false, "C": true, "o": true,
}

func flagName(a string) (name string, hasValue bool) {
	name = strings.TrimLeft(a, "-")
	if i := strings.IndexByte(name, '='); i >= 0 {
		return name[:i], true
	}
	return name, false
}

func takesValue(a string) bool {
	name, has := flagName(a)
	return !has && goValueFlags[name]
}

// splitArgs separates go-treeshake's own flags from go build flags and
// packages, so that go-treeshake build accepts a go build command line as is:
//
//	go-treeshake build -o app -ldflags "-s -w" -tags prod ./cmd/app
//
// Everything after "--" goes to go build unchanged.
// splitBuildArgs separates go build flags (with their values) from packages
// (default ".").
func splitBuildArgs(goArgs []string) (buildArgs, pkgs []string) {
	for i := 0; i < len(goArgs); i++ {
		a := goArgs[i]
		if strings.HasPrefix(a, "-") {
			buildArgs = append(buildArgs, a)
			if takesValue(a) && i+1 < len(goArgs) {
				buildArgs = append(buildArgs, goArgs[i+1])
				i++
			}
			continue
		}
		pkgs = append(pkgs, a)
	}
	if len(pkgs) == 0 {
		pkgs = []string{"."}
	}
	return buildArgs, pkgs
}

func splitArgs(fs *flag.FlagSet, args []string) (ours, goArgs []string, err error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			goArgs = append(goArgs, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			goArgs = append(goArgs, a)
			continue
		}
		name, hasValue := flagName(a)
		switch name {
		case "toolexec", "overlay":
			return nil, nil, fmt.Errorf("-%s is used by go-treeshake itself and cannot be passed to go build", name)
		}
		if f := fs.Lookup(name); f != nil {
			ours = append(ours, a)
			if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); (!ok || !bf.IsBoolFlag()) && !hasValue && i+1 < len(args) {
				ours = append(ours, args[i+1])
				i++
			}
			continue
		}
		goArgs = append(goArgs, a)
		if !hasValue && goValueFlags[name] && i+1 < len(args) {
			goArgs = append(goArgs, args[i+1])
			i++
		}
	}
	return ours, goArgs, nil
}
