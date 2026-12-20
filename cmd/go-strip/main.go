// Command go-strip removes package initializers whose results are never used
// by the program, so that the linker can drop the code and data they
// reference.
//
// Usage:
//
//	go-strip build [-o out] [-work dir] [-v] [build flags] [packages]
//	go-strip analyze [flags] [packages]      (like build, but no output)
//	go-strip inspect binary                  (ELF, PE, Mach-O, wasm)
//	go-strip diff old new                    (symbol size diff)
//	go-strip patch -disable pkg.init.0 -o out binary
//	go-strip inittrace binary [args...]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/shibukawa/go-strip/internal/analyze"
	"github.com/shibukawa/go-strip/internal/binfmt"
	"github.com/shibukawa/go-strip/internal/inittrace"
	"github.com/shibukawa/go-strip/internal/plan"
	"github.com/shibukawa/go-strip/internal/reflecttrace"
	"github.com/shibukawa/go-strip/internal/testrun"
	"github.com/shibukawa/go-strip/internal/toolchain"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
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
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "go-strip:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  go-strip build   [-o out] [-work dir] [-rounds n] [-v] [-json report.json] [-exclude p1,p2] [-- go build flags] [packages]
  go-strip analyze [same flags]            report only, no output binary
  go-strip plan    [-plan go-strip.yaml] [same flags]   write/update the plan file (no output binary)
                   build -plan go-strip.yaml follows it; set "action: keep" to opt out
  go-strip inspect binary                  list init tasks and init-only data (ELF/PE/Mach-O/wasm)
  go-strip diff old new                    compare symbol sizes per package
  go-strip patch -disable sym[,sym] -o out binary   skip init functions at run time (ELF/PE/Mach-O)
  go-strip inittrace binary [args...]      run with GODEBUG=inittrace=1 and summarize
  go-strip test [-main .] [-plan go-strip.yaml] [-run regexp] [-startup-args "..."] [go-strip flags] [packages (default ./...)]
                   validate the removals decided for -main with the packages' tests (stripped vs original
                   test binaries), trace reflective lookups, compare start-up system calls (strace)
  go-strip reflect-trace [-plan go-strip.yaml] [build flags] package [-- args...]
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
	specTmpl := fs.Bool("template", false, "restrict text/template's reflective method lookup to names used in the program's templates")
	specFmt := fs.Bool("fmt", false, "specialize simple fmt calls in the main module (may drop fmt/reflect entirely)")
	reflectAuto := fs.Bool("reflect", false, "when reflection may call any exported method, keep methods only for the receiver types found by type flow analysis (plus plan reflect_extra_types)")
	reflectAllow := fs.String("reflect-allow", "", "file of receiver types (one per line) whose exported methods reflection may call; restricts the linker's keep-all-methods fallback")
	fipsInits := fs.Bool("fips-inits", false, "also remove FIPS 140 module initializers (self-test registrations); only for programs never run with GODEBUG=fips140=on")
	runtimePrune := fs.Bool("runtime", false, "remove runtime subsystems the program cannot enable (execution tracer without runtime/trace, CPU profiler without runtime/pprof)")
	planFile := fs.String("plan", "", "plan file (YAML) listing removable initializers; entries with action: keep are not removed")
	exclude := fs.String("exclude", "", "comma separated package paths (prefix with / suffix) never to modify")
	fs.Parse(args)
	if mode == "plan" && *planFile == "" {
		*planFile = "go-strip.yaml"
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	var pl *plan.Plan
	if *planFile != "" {
		var err error
		if pl, err = plan.Load(*planFile); err != nil {
			return err
		}
		if pl != nil {
			if pl.Fmt != nil && !set["fmt"] {
				*specFmt = *pl.Fmt
			}
			if pl.Template != nil && !set["template"] {
				*specTmpl = *pl.Template
			}
			if pl.Reflect != nil && !set["reflect"] {
				*reflectAuto = *pl.Reflect
			}
			if pl.Runtime != nil && !set["runtime"] {
				*runtimePrune = *pl.Runtime
			}
		} else {
			pl = &plan.Plan{}
		}
	}
	rest := fs.Args()
	var buildArgs, pkgs []string
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if strings.HasPrefix(a, "-") {
			buildArgs = append(buildArgs, a)
			if (a == "-tags" || a == "-ldflags" || a == "-gcflags") && i+1 < len(rest) {
				buildArgs = append(buildArgs, rest[i+1])
				i++
			}
			continue
		}
		pkgs = append(pkgs, a)
	}
	if len(pkgs) == 0 {
		pkgs = []string{"."}
	}
	if *work == "" {
		d, err := os.MkdirTemp("", "go-strip-")
		if err != nil {
			return err
		}
		*work = d
	}
	if mode == "build" && *out == "" {
		*out = filepath.Base(mustAbs(pkgs[0]))
		if os.Getenv("GOOS") == "windows" {
			*out += ".exe"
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
		OptOut:             pl.OptOut(),
		ReflectAllowFile:   *reflectAllow,
		Reflect:            *reflectAuto,
		FIPSInits:          *fipsInits,
		RuntimePrune:       *runtimePrune,
		ReflectExtraTypes:  pl.ReflectExtras(),
		SpecializeFmt:      *specFmt,
		SpecializeTemplate: *specTmpl,
		TemplateNameCosts:  mode == "plan" && *specTmpl,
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
		fmt.Printf("note: reflection may call any exported method because of %d function(s); the linker keeps all exported methods of types used in interfaces (try -reflect):\n", len(rep.ReflectRoots))
		for _, n := range rep.ReflectRoots {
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
		pl.Fmt, pl.Template, pl.Reflect, pl.Runtime = specFmt, specTmpl, reflectAuto, runtimePrune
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
	planFile := fs.String("plan", "go-strip.yaml", "plan file to update (reflect_extra_types)")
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
	dir, err := os.MkdirTemp("", "go-strip-trace-")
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
		bin = filepath.Join(dir, "traced")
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
		fmt.Printf("(no plan file %s: run go-strip plan -reflect first to compare)\n", *planFile)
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
	specFmt := fs.Bool("fmt", false, "as for build")
	specTmpl := fs.Bool("template", false, "as for build")
	reflectAuto := fs.Bool("reflect", false, "as for build")
	fipsInits := fs.Bool("fips-inits", false, "as for build")
	runtimePrune := fs.Bool("runtime", false, "as for build")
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
			return fmt.Errorf("%s: no such plan file (create it with go-strip plan)", *planFile)
		}
		if pl.Fmt != nil && !set["fmt"] {
			*specFmt = *pl.Fmt
		}
		if pl.Template != nil && !set["template"] {
			*specTmpl = *pl.Template
		}
		if pl.Reflect != nil && !set["reflect"] {
			*reflectAuto = *pl.Reflect
		}
		if pl.Runtime != nil && !set["runtime"] {
			*runtimePrune = *pl.Runtime
		}
	}
	if *work == "" {
		d, err := os.MkdirTemp("", "go-strip-test-")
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
			SpecializeFmt:      *specFmt,
			SpecializeTemplate: *specTmpl,
			Reflect:            *reflectAuto,
			FIPSInits:          *fipsInits,
			RuntimePrune:       *runtimePrune,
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
