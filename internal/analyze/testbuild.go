package analyze

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/shibukawa/go-treeshake/internal/graph"
	"github.com/shibukawa/go-treeshake/internal/toolchain"
)

// TestBuild is a test binary built with the production removals.
type TestBuild struct {
	Binary string
	// Applied is the number of production removals in effect.
	Applied int
	// Excluded are production removals not applied to this test binary
	// because test code still uses the variable (by the same linker
	// post-check as for the program).
	Excluded []Decision
}

// BuildTest builds the test binary of pkg (an import path or directory
// pattern accepted by `go test -c`) with the removals decided by the Run
// that produced rep, so that the package's tests exercise them. Removals
// whose variables the test binary still references are dropped for this
// binary only. The text/template specialization and the reflection
// allowlist are computed for the program's templates and types and are not
// applied (use the reflection trace to validate the latter). extra overlay
// files (for instrumentation) are added verbatim.
func (rep *Report) BuildTest(pkg, out string, extra map[string][]byte, logf func(string, ...any)) (*TestBuild, error) {
	st := rep.st
	if st == nil {
		return nil, fmt.Errorf("BuildTest: report has no run state")
	}
	active := map[string]*unit{}
	for k, u := range st.removed {
		active[k] = u
	}
	base := map[string][]byte{}
	for p, b := range st.base {
		if strings.Contains(filepath.ToSlash(p), "/src/text/template/") || strings.Contains(filepath.ToSlash(p), "/src/runtime/") {
			// Program-specific: the template specialization, and runtime
			// pruning (test binaries can enable tracing: go test -trace).
			continue
		}
		base[p] = b
	}
	dir := filepath.Join(st.opt.WorkDir, "test", strings.NewReplacer("/", "_", ".", "_").Replace(pkg))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	tb := &TestBuild{Binary: out}
	cfg := st.opt.Build
	cfg.Packages = []string{pkg}
	cfg.Test = true
	cfg.ReflectAllow = ""
	for iter := 0; iter < 6; iter++ {
		files, failed, err := regenerate(active, base, logf)
		if err != nil {
			return nil, err
		}
		for _, u := range failed {
			tb.Excluded = append(tb.Excluded, Decision{Unit: u.String(), Reason: "cannot rewrite: " + u.rewriteErr})
		}
		for p, b := range extra {
			files[p] = &srcFile{path: p, src: b}
		}
		ov, err := writeOverlay(dir, files)
		if err != nil {
			return nil, err
		}
		cfg.Overlay = ov
		gpath := filepath.Join(dir, "test.graph")
		if err := toolchain.Build(cfg, filepath.Join(dir, "probe.test"), gpath); err != nil {
			return nil, err
		}
		g, err := graph.Load(gpath)
		if err != nil {
			return nil, err
		}
		n := 0
		for k, u := range active {
			for _, v := range u.checkVars {
				if sym := g.ByName[v]; sym != nil && graph.IsDataKind(sym.Kind) {
					delete(active, k)
					tb.Excluded = append(tb.Excluded, Decision{Unit: u.String(), Reason: fmt.Sprintf("%s is used by the test binary", v)})
					n++
					break
				}
			}
		}
		if n == 0 {
			tb.Applied = len(active)
			if err := toolchain.Build(cfg, out, ""); err != nil {
				return nil, err
			}
			return tb, nil
		}
	}
	return nil, fmt.Errorf("BuildTest %s: did not converge", pkg)
}

// BuildVariant builds the program with the production result plus extra
// overlay files (e.g. a start-up marker in the runtime). With original set,
// no removal is applied (only extra), for a like-for-like comparison.
func (rep *Report) BuildVariant(out string, extra map[string][]byte, original bool, logf func(string, ...any)) error {
	st := rep.st
	if st == nil {
		return fmt.Errorf("BuildVariant: report has no run state")
	}
	files := map[string]*srcFile{}
	if !original {
		var err error
		if files, _, err = regenerate(st.removed, st.base, logf); err != nil {
			return err
		}
	}
	for p, b := range extra {
		files[p] = &srcFile{path: p, src: b}
	}
	dir := filepath.Join(st.opt.WorkDir, "variant")
	if original {
		dir += "-orig"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	ov, err := writeOverlay(dir, files)
	if err != nil {
		return err
	}
	cfg := st.opt.Build
	cfg.Overlay = ov
	if !original {
		cfg.ReflectAllow = st.opt.ReflectAllowFile
	}
	return toolchain.Build(cfg, out, "")
}

// FileContent returns the content go-treeshake gives path in the stripped
// build, or nil when the file is not rewritten.
func (rep *Report) FileContent(path string) []byte {
	if rep.st == nil {
		return nil
	}
	return rep.st.base[path]
}
