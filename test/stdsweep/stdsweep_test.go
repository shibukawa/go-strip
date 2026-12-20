// Package stdsweep measures, for every importable standard library package,
// how much binary size a blank import costs and how much of that go-treeshake
// removes:
//
//	package main
//
//	import _ "net/http"
//
//	func main() { print("hello") }
//
// It is a long-running sweep (one plain build and one go-treeshake build per
// package), so it only runs when GOTREESHAKE_STD_SWEEP=1:
//
//	GOTREESHAKE_STD_SWEEP=1 go test ./test/stdsweep -timeout 2h -v
//
// Options (environment):
//
//	GOTREESHAKE_STD_SWEEP_PKGS    comma separated packages (default: all of `go list std`
//	                          except internal, vendor and cmd)
//	GOTREESHAKE_STD_SWEEP_FLAGS   go-treeshake flags (default: none, i.e. go-treeshake's defaults)
//	GOTREESHAKE_STD_SWEEP_LDFLAGS extra -ldflags for both builds, e.g. "-s -w"
//	GOTREESHAKE_STD_SWEEP_JOBS    parallel packages (default NumCPU/4)
//	GOTREESHAKE_STD_SWEEP_OUT     report directory (default
//	                          test/stdsweep/report/<go version>-<goos>_<goarch>/<flags or "default">)
//
// Every stripped binary is executed and must behave like the original (same
// output and exit status). The report lists the size of the blank import
// (relative to an empty program) before and after go-treeshake.
package stdsweep

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// Result is one package's measurement.
type Result struct {
	Pkg        string  `json:"pkg"`
	Orig       int64   `json:"orig"`
	Stripped   int64   `json:"stripped"`
	Overhead   int64   `json:"overhead"`           // Orig - empty program
	Remaining  int64   `json:"remaining"`          // Stripped - empty program
	Suppressed float64 `json:"suppressed_percent"` // share of Overhead removed
	Removed    int     `json:"removed_initializers"`
	Reflect    string  `json:"reflect,omitempty"`
	Template   string  `json:"template,omitempty"`
	Behavior   string  `json:"behavior"` // "same", or a description of the difference
	Error      string  `json:"error,omitempty"`
	Skipped    string  `json:"skipped,omitempty"`
	Seconds    float64 `json:"seconds"`
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func TestStdBlankImports(t *testing.T) {
	if os.Getenv("GOTREESHAKE_STD_SWEEP") != "1" {
		t.Skip("set GOTREESHAKE_STD_SWEEP=1 to run the standard library sweep")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	tool := filepath.Join(work, "go-treeshake"+exeSuffix)
	run(t, root, "go", "build", "-o", tool, "./cmd/go-treeshake")

	pkgs := listPackages(t)
	ldflags := os.Getenv("GOTREESHAKE_STD_SWEEP_LDFLAGS")
	flags := strings.Fields(os.Getenv("GOTREESHAKE_STD_SWEEP_FLAGS")) // default: go-treeshake's defaults
	jobs := runtime.NumCPU() / 4
	if v := os.Getenv("GOTREESHAKE_STD_SWEEP_JOBS"); v != "" {
		fmt.Sscan(v, &jobs)
	}
	jobs = max(jobs, 1)

	// Baseline: the same program without the import.
	emptyDir := writeProgram(t, work, "", "_empty")
	emptyBin := filepath.Join(work, "empty.bin")
	if out, err := goBuild(emptyDir, emptyBin, ldflags); err != nil {
		t.Fatalf("empty program: %v\n%s", err, out)
	}
	empty := size(emptyBin)
	// The same empty program through go-treeshake: the reference for the
	// stripped builds (runtime pruning makes every binary smaller, which
	// is not the import's overhead).
	emptyStripped := empty
	{
		args := append([]string{"build", "-o", emptyBin + ".strip", "-work", filepath.Join(work, "empty-work")}, flags...)
		if ldflags != "" {
			args = append(args, "--", "-ldflags", ldflags)
		}
		cmd := exec.Command(tool, append(args, ".")...)
		cmd.Dir = emptyDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go-treeshake on the empty program: %v\n%s", err, out)
		}
		emptyStripped = size(emptyBin + ".strip")
	}
	t.Logf("empty program: %d bytes, through go-treeshake: %d bytes", empty, emptyStripped)

	results := make([]Result, len(pkgs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, jobs)
	for i, p := range pkgs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = measure(work, tool, p, flags, ldflags, empty, emptyStripped)
			r := results[i]
			if r.Skipped != "" {
				t.Logf("%-28s skipped: %s", p, r.Skipped)
			} else {
				t.Logf("%-28s %9d -> %9d  overhead %9d -> %9d (%5.1f%% suppressed) %s", p, r.Orig, r.Stripped, r.Overhead, r.Remaining, r.Suppressed, r.Behavior)
			}
		}()
	}
	wg.Wait()

	// Reports are kept per toolchain, target and flags:
	// report/go1.27.5-linux_amd64/default, .../fips-inits, ...
	label := "default"
	if len(flags) > 0 || ldflags != "" {
		label = strings.Trim(strings.NewReplacer("-", "", " ", "_", "=", "", "\"", "").Replace(strings.Join(append(flags, ldflags), " ")), "_")
		label = strings.ReplaceAll(label, "fipsinits", "fips-inits")
	}
	outDir := env("GOTREESHAKE_STD_SWEEP_OUT", filepath.Join(root, "test", "stdsweep", "report",
		fmt.Sprintf("%s-%s_%s", runtime.Version(), env("GOOS", runtime.GOOS), env("GOARCH", runtime.GOARCH)), label))
	if err := writeReport(outDir, results, empty, emptyStripped, flags, ldflags); err != nil {
		t.Fatal(err)
	}
	t.Logf("report written to %s", outDir)
	for _, r := range results {
		switch {
		case r.Error != "":
			t.Errorf("%s: %s", r.Pkg, r.Error)
		case r.Skipped == "" && r.Behavior != "same":
			t.Errorf("%s: stripped binary behaves differently: %s", r.Pkg, r.Behavior)
		case r.Skipped == "" && r.Stripped > r.Orig:
			t.Errorf("%s: stripped binary is larger (%d > %d)", r.Pkg, r.Stripped, r.Orig)
		}
	}
}

func listPackages(t *testing.T) []string {
	if v := os.Getenv("GOTREESHAKE_STD_SWEEP_PKGS"); v != "" {
		return strings.Split(v, ",")
	}
	out, err := exec.Command("go", "list", "std").Output()
	if err != nil {
		t.Fatal(err)
	}
	internal := regexp.MustCompile(`(^|/)internal(/|$)|^vendor/|^cmd/`)
	var pkgs []string
	for _, p := range strings.Fields(string(out)) {
		if !internal.MatchString(p) {
			pkgs = append(pkgs, p)
		}
	}
	return pkgs
}

func writeProgram(t *testing.T, work, pkg, name string) string {
	dir := filepath.Join(work, "prog", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	imp := ""
	if pkg != "" {
		imp = fmt.Sprintf("import (\n\t_ %q\n)\n\n", pkg)
	}
	src := "package main\n\n" + imp + "func main() {\n\tprint(\"hello\")\n}\n"
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module sweep\n\ngo 1.26\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644)
	return dir
}

func goBuild(dir, out, ldflags string) ([]byte, error) {
	args := []string{"build", "-o", out}
	if ldflags != "" {
		args = append(args, "-ldflags="+ldflags)
	}
	cmd := exec.Command("go", append(args, ".")...)
	cmd.Dir = dir
	return cmd.CombinedOutput()
}

func size(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return st.Size()
}

var (
	reRemoved  = regexp.MustCompile(`removed (\d+) initializers`)
	reReflect  = regexp.MustCompile(`(?m)^reflection allowlist: (.*)$`)
	reTemplate = regexp.MustCompile(`(?m)^template specialization: (.*)$`)
)

func measure(work, tool, pkg string, flags []string, ldflags string, empty, emptyStripped int64) Result {
	start := time.Now()
	r := Result{Pkg: pkg}
	defer func() { r.Seconds = time.Since(start).Seconds() }()
	name := strings.ReplaceAll(pkg, "/", "_")
	dir := filepath.Join(work, "prog", name)
	os.MkdirAll(dir, 0o755)
	src := fmt.Sprintf("package main\n\nimport (\n\t_ %q\n)\n\nfunc main() {\n\tprint(\"hello\")\n}\n", pkg)
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module sweep\n\ngo 1.26\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644)

	orig := filepath.Join(dir, "orig.bin")
	if out, err := goBuild(dir, orig, ldflags); err != nil {
		r.Skipped = "does not build: " + firstLine(string(out))
		return r
	}
	stripped := filepath.Join(dir, "stripped.bin")
	args := []string{"build", "-o", stripped, "-work", filepath.Join(dir, "work")}
	args = append(args, flags...)
	if ldflags != "" {
		args = append(args, "--", "-ldflags", ldflags)
	}
	args = append(args, ".")
	cmd := exec.Command(tool, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	os.WriteFile(filepath.Join(dir, "go-treeshake.log"), out, 0o644)
	if err != nil {
		r.Error = "go-treeshake failed: " + lastLines(string(out), 6)
		return r
	}
	if m := reRemoved.FindSubmatch(out); m != nil {
		fmt.Sscan(string(m[1]), &r.Removed)
	}
	if m := reReflect.FindSubmatch(out); m != nil {
		r.Reflect = string(m[1])
	}
	if m := reTemplate.FindSubmatch(out); m != nil {
		r.Template = string(m[1])
	}
	r.Orig, r.Stripped = size(orig), size(stripped)
	r.Overhead, r.Remaining = r.Orig-empty, r.Stripped-emptyStripped
	if r.Overhead > 0 {
		r.Suppressed = 100 * float64(r.Overhead-r.Remaining) / float64(r.Overhead)
	}
	r.Behavior = compareRuns(orig, stripped)
	// Keep the disk footprint small: ~180 packages x 2 binaries.
	os.RemoveAll(filepath.Join(dir, "work"))
	os.Remove(orig)
	os.Remove(stripped)
	return r
}

func execute(bin string) (string, int) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		code = -1
	}
	if ctx.Err() != nil {
		code = -2
	}
	return buf.String(), code
}

func compareRuns(orig, stripped string) string {
	o, oc := execute(orig)
	s, sc := execute(stripped)
	if o == s && oc == sc {
		return "same"
	}
	return fmt.Sprintf("orig exit %d %q, stripped exit %d %q", oc, trunc(o), sc, trunc(s))
}

func trunc(s string) string {
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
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

func writeReport(dir string, rs []Result, empty, emptyStripped int64, flags []string, ldflags string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, _ := json.MarshalIndent(map[string]any{
		"go":             runtime.Version(),
		"goos":           env("GOOS", runtime.GOOS),
		"goarch":         env("GOARCH", runtime.GOARCH),
		"flags":          flags,
		"ldflags":        ldflags,
		"empty":          empty,
		"empty_stripped": emptyStripped,
		"results":        rs,
	}, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "stdsweep.json"), data, 0o644); err != nil {
		return err
	}
	sorted := append([]Result(nil), rs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Overhead > sorted[j].Overhead })
	var b strings.Builder
	fmt.Fprintf(&b, "# Blank import sweep\n\n")
	fmt.Fprintf(&b, "`import _ \"pkg\"` + `func main() { print(\"hello\") }`, %s %s/%s, go-treeshake flags `%s`", runtime.Version(), env("GOOS", runtime.GOOS), env("GOARCH", runtime.GOARCH), strings.Join(flags, " "))
	if ldflags != "" {
		fmt.Fprintf(&b, ", ldflags `%s`", ldflags)
	}
	fmt.Fprintf(&b, ".\nEmpty program: %d bytes (through go-treeshake: %d). *Overhead* is the size the import adds to the empty program; *remaining* is what it still adds to the empty program built through go-treeshake with the same flags; *suppressed* is the share of the overhead removed.\n\n", empty, emptyStripped)
	var totO, totR int64
	n, same, skipped, failed := 0, 0, 0, 0
	for _, r := range rs {
		switch {
		case r.Skipped != "":
			skipped++
		case r.Error != "":
			failed++
		default:
			n++
			totO += r.Overhead
			totR += r.Remaining
			if r.Behavior == "same" {
				same++
			}
		}
	}
	fmt.Fprintf(&b, "Packages measured: %d (behavior identical: %d), skipped: %d, go-treeshake errors: %d.\n", n, same, skipped, failed)
	if totO > 0 {
		fmt.Fprintf(&b, "Sum of overheads: %d -> %d bytes (%.1f%% suppressed).\n\n", totO, totR, 100*float64(totO-totR)/float64(totO))
	}
	fmt.Fprintf(&b, "| package | original | go-treeshake | overhead | remaining | suppressed | inits removed | behavior |\n|---|---:|---:|---:|---:|---:|---:|---|\n")
	for _, r := range sorted {
		switch {
		case r.Skipped != "":
			fmt.Fprintf(&b, "| %s | | | | | | | skipped: %s |\n", r.Pkg, r.Skipped)
		case r.Error != "":
			fmt.Fprintf(&b, "| %s | %d | | %d | | | | **error**: %s |\n", r.Pkg, r.Orig, r.Overhead, r.Error)
		default:
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %.1f%% | %d | %s |\n", r.Pkg, r.Orig, r.Stripped, r.Overhead, r.Remaining, r.Suppressed, r.Removed, r.Behavior)
		}
	}
	return os.WriteFile(filepath.Join(dir, "stdsweep.md"), []byte(b.String()), 0o644)
}

func run(t *testing.T, dir string, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
}
