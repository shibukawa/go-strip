// Package testrun validates go-treeshake's decisions with the program's own
// tests and with run-time observation:
//
//  1. The production analysis is run for the main package.
//  2. For every package with tests, the test binary is built with the
//     production removals (minus those the test code itself still needs,
//     found by the linker post-check on the test binary) and with package
//     reflect instrumented. The original and the stripped test binaries are
//     both run; tests that pass originally but fail stripped are regressions.
//     The receiver types of reflective method lookups seen while testing are
//     compared with the reflection allowlist.
//  3. The original and stripped program are started with a marker at the end
//     of package initialization (optionally under strace): system calls made
//     during initialization are compared, and "may panic" warnings of
//     deterministic initializers are verified once the original program got
//     past initialization.
package testrun

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/shibukawa/go-treeshake/internal/analyze"
	"github.com/shibukawa/go-treeshake/internal/reflecttrace"
	"github.com/shibukawa/go-treeshake/internal/startup"
	"github.com/shibukawa/go-treeshake/internal/toolchain"
)

// Options configures a validation run.
type Options struct {
	Analyze      analyze.Options // production analysis (Output is ignored)
	TestPatterns []string        // packages whose tests to run
	Run          string          // -test.run filter
	Timeout      time.Duration   // per test binary
	Startup      bool            // compare start-up behavior of the program
	Strace       bool            // trace system calls during start-up
	StartupArgs  []string
	Log          io.Writer
}

// PkgResult is the outcome for one package's tests.
type PkgResult struct {
	Pkg          string             `json:"pkg"`
	Applied      int                `json:"removals_applied"`
	Excluded     []analyze.Decision `json:"removals_excluded,omitempty"`
	OrigPass     bool               `json:"original_pass"`
	StrippedPass bool               `json:"stripped_pass"`
	Regressions  []string           `json:"regressions,omitempty"` // tests failing only when stripped
	ReflectTypes []string           `json:"reflect_types,omitempty"`
	Error        string             `json:"error,omitempty"`
	Seconds      float64            `json:"seconds"`
}

// Report is the result of Run.
type Report struct {
	Prod     *analyze.Report `json:"-"`
	Packages []PkgResult     `json:"packages"`
	// ReflectSeen are receiver types looked up reflectively in any test;
	// ReflectMissing those not in the program's reflection allowlist.
	ReflectSeen    []string `json:"reflect_seen,omitempty"`
	ReflectMissing []string `json:"reflect_missing,omitempty"`
	// Start-up comparison.
	StartupChecked   bool `json:"startup_checked"`
	InitDoneOrig     bool `json:"init_done_original"`
	InitDoneStripped bool `json:"init_done_stripped"`
	// StartupNote explains a run that did not reach the end of
	// initialization (exit status and first output line).
	StartupNote   string   `json:"startup_note,omitempty"`
	SyscallDiff   []string `json:"syscall_diff,omitempty"`
	StateChanging []string `json:"syscall_diff_state_changing,omitempty"`
	// VerifiedWarnings are units whose "may panic" warning no longer
	// applies: deterministic, and the original program initialized.
	VerifiedWarnings []string `json:"verified_warnings,omitempty"`
}

// Regressions counts packages with regressions or errors.
func (r *Report) Regressions() int {
	n := 0
	for _, p := range r.Packages {
		if len(p.Regressions) > 0 || p.Error != "" || p.OrigPass && !p.StrippedPass {
			n++
		}
	}
	return n
}

// Run performs the validation.
func Run(opt Options) (*Report, error) {
	logf := func(format string, args ...any) { fmt.Fprintf(opt.Log, format+"\n", args...) }
	if opt.Timeout == 0 {
		opt.Timeout = 10 * time.Minute
	}
	a := opt.Analyze
	a.DryRun = true
	a.Output = ""
	a.DepsPackages = opt.TestPatterns
	logf("analyzing %s ...", strings.Join(a.Build.Packages, " "))
	prod, err := analyze.Run(a)
	if err != nil {
		return nil, err
	}
	rep := &Report{Prod: prod}
	goroot, err := toolchain.GoEnv("GOROOT")
	if err != nil {
		return nil, err
	}
	trace, err := reflecttrace.Overlay(goroot)
	if err != nil {
		return nil, err
	}

	pkgs, err := testPackages(a.Build, opt.TestPatterns)
	if err != nil {
		return nil, err
	}
	logf("%d removals decided; testing %d packages", len(prod.Removed), len(pkgs))
	seen := map[string]bool{}
	for _, p := range pkgs {
		start := time.Now()
		pr := PkgResult{Pkg: p.path}
		func() {
			dir := filepath.Join(a.WorkDir, "testbin")
			os.MkdirAll(dir, 0o755)
			name := strings.NewReplacer("/", "_", ".", "_").Replace(p.path)
			orig := filepath.Join(dir, name+".orig.test"+toolchain.ExeSuffix())
			cfg := a.Build
			cfg.Packages, cfg.Test, cfg.Overlay = []string{p.path}, true, ""
			if err := toolchain.Build(cfg, orig, ""); err != nil {
				pr.Error = "building original test binary: " + firstLine(err.Error())
				return
			}
			tb, err := prod.BuildTest(p.path, filepath.Join(dir, name+".strip.test"+toolchain.ExeSuffix()), trace, logf)
			if err != nil {
				pr.Error = "building stripped test binary: " + lastLines(err.Error(), 4)
				return
			}
			pr.Applied, pr.Excluded = tb.Applied, tb.Excluded
			oOut, oCode := runTest(orig, p.dir, opt.Run, opt.Timeout)
			sRaw, sCode := runTest(tb.Binary, p.dir, opt.Run, opt.Timeout)
			if oCode == -1 || sCode == -1 {
				pr.Error = "running test binaries: " + firstLine(oOut) + " / " + firstLine(sRaw)
				return
			}
			var sOut strings.Builder
			pr.ReflectTypes = reflecttrace.Parse(strings.NewReader(sRaw), &sOut)
			for _, t := range pr.ReflectTypes {
				seen[t] = true
			}
			pr.OrigPass, pr.StrippedPass = oCode == 0, sCode == 0
			oFail, sFail := failures(oOut), failures(sOut.String())
			for t := range sFail {
				if !oFail[t] {
					pr.Regressions = append(pr.Regressions, t)
				}
			}
			sort.Strings(pr.Regressions)
			if pr.OrigPass && !pr.StrippedPass && len(pr.Regressions) == 0 {
				pr.Regressions = append(pr.Regressions, fmt.Sprintf("(test binary failed: exit %d) %s", sCode, lastLines(sOut.String(), 3)))
			}
			if len(pr.Regressions) == 0 {
				os.Remove(orig)
				os.Remove(tb.Binary)
			}
		}()
		pr.Seconds = time.Since(start).Seconds()
		status := "ok"
		switch {
		case pr.Error != "":
			status = "ERROR " + pr.Error
		case len(pr.Regressions) > 0:
			status = "REGRESSION " + strings.Join(pr.Regressions, ", ")
		case !pr.OrigPass:
			status = "ok (fails without go-treeshake too)"
		}
		logf("  %-40s removals %4d (excluded %d)  %s", p.path, pr.Applied, len(pr.Excluded), status)
		rep.Packages = append(rep.Packages, pr)
	}

	// Reflection: compare with the allowlist.
	allowed := map[string]bool{}
	for _, t := range prod.ReflectTriggers {
		for _, ty := range t.Types {
			allowed[ty] = true
		}
	}
	for _, ty := range a.ReflectExtraTypes {
		allowed[ty] = true
	}
	for t := range seen {
		rep.ReflectSeen = append(rep.ReflectSeen, t)
		if prod.ReflectApplied && !allowed[t] {
			rep.ReflectMissing = append(rep.ReflectMissing, t)
		}
	}
	sort.Strings(rep.ReflectSeen)
	sort.Strings(rep.ReflectMissing)

	if opt.Startup {
		if err := checkStartup(opt, prod, rep, goroot, logf); err != nil {
			return nil, err
		}
	}
	return rep, nil
}

type testPkg struct{ path, dir string }

func testPackages(b toolchain.Config, patterns []string) ([]testPkg, error) {
	args := append([]string{"list", "-f", "{{.ImportPath}}|{{.Dir}}|{{len .TestGoFiles}}|{{len .XTestGoFiles}}"}, b.BuildArgs...)
	cmd := exec.Command("go", append(args, patterns...)...)
	cmd.Dir = b.Dir
	cmd.Env = append(os.Environ(), b.Env...)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	var pkgs []testPkg
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(l, "|")
		if len(f) == 4 && (f[2] != "0" || f[3] != "0") {
			pkgs = append(pkgs, testPkg{f[0], f[1]})
		}
	}
	return pkgs, nil
}

func runTest(bin, dir, run string, timeout time.Duration) (string, int) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	args := []string{"-test.v", "-test.count=1", fmt.Sprintf("-test.timeout=%s", timeout)}
	if run != "" {
		args = append(args, "-test.run="+run)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	startup.SetProcessGroup(cmd)
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		return err.Error(), -1 // could not run (or killed by the timeout)
	}
	return out.String(), code
}

var failRE = regexp.MustCompile(`^\s*--- FAIL: (\S+)`)

func failures(out string) map[string]bool {
	m := map[string]bool{}
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		if f := failRE.FindStringSubmatch(sc.Text()); f != nil {
			m[f[1]] = true
		}
	}
	return m
}

// stateChanging system calls alter the process or the system; a
// difference there during initialization is a behavior change worth a look.
var stateChanging = []string{
	"write", "pwrite", "writev", "prlimit64 ", "setrlimit", "socket", "bind", "connect", "listen",
	"ioctl", "fcntl", "unlink", "mkdir", "rename", "chdir", "kill", "execve", "setuid", "setgid",
	"setsid", "prctl", "signalfd", "eventfd", "timerfd", "inotify", "epoll_create", "epoll_ctl", "pipe",
}

func checkStartup(opt Options, prod *analyze.Report, rep *Report, goroot string, logf func(string, ...any)) error {
	procGo := filepath.Join(goroot, "src", "runtime", "proc.go")
	marker, err := startup.MarkerOverlay(goroot, nil)
	if err != nil {
		return err
	}
	markerStripped, err := startup.MarkerOverlay(goroot, prod.FileContent(procGo))
	if err != nil {
		return err
	}
	dir := filepath.Join(opt.Analyze.WorkDir, "startup")
	os.MkdirAll(dir, 0o755)
	orig, strip := filepath.Join(dir, "orig"+toolchain.ExeSuffix()), filepath.Join(dir, "stripped"+toolchain.ExeSuffix())
	if err := prod.BuildVariant(orig, marker, true, logf); err != nil {
		return err
	}
	if err := prod.BuildVariant(strip, markerStripped, false, logf); err != nil {
		return err
	}
	trace := opt.Strace && startup.StraceAvailable()
	o, err := startup.Run(orig, opt.StartupArgs, trace, 10*time.Second)
	if err != nil {
		return err
	}
	s, err := startup.Run(strip, opt.StartupArgs, trace, 10*time.Second)
	if err != nil {
		return err
	}
	rep.StartupChecked = true
	rep.InitDoneOrig, rep.InitDoneStripped = o.InitDone, s.InitDone
	for _, r := range []struct {
		name string
		res  *startup.Result
	}{{"original", o}, {"stripped", s}} {
		if !r.res.InitDone {
			first, _, _ := strings.Cut(strings.TrimSpace(r.res.Output), "\n")
			rep.StartupNote += fmt.Sprintf("%s: exit %d, output %q; ", r.name, r.res.Exit, first)
		}
	}
	if trace {
		rep.SyscallDiff = startup.Diff(o.Syscalls, s.Syscalls)
		for _, d := range rep.SyscallDiff {
			if strings.HasPrefix(d, "fcntl F_GET") || strings.HasPrefix(d, "ioctl TCGETS") || strings.HasPrefix(d, "getrlimit") ||
				strings.HasPrefix(d, "prlimit64 ") && strings.Contains(d, " get:") {
				continue // queries
			}
			for _, p := range stateChanging {
				if strings.HasPrefix(d, p) {
					rep.StateChanging = append(rep.StateChanging, d)
					break
				}
			}
		}
	}
	if o.InitDone {
		for _, d := range prod.Removed {
			if len(d.Warnings) > 0 && d.Deterministic {
				rep.VerifiedWarnings = append(rep.VerifiedWarnings, d.Unit)
			}
		}
	}
	return nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func lastLines(s string, n int) string {
	ls := strings.Split(strings.TrimSpace(s), "\n")
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, " | ")
}
