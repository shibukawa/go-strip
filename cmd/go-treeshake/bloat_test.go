package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shibukawa/go-treeshake/internal/toolchain"
)

// TestBloat runs go-treeshake bloat on testdata/cli. The command itself is
// built first: the go command calls it back as -toolexec.
func TestBloat(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	dir := t.TempDir()
	tool := filepath.Join(dir, "go-treeshake"+toolchain.ExeSuffix())
	if b, err := exec.Command("go", "build", "-o", tool, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	td, _ := filepath.Abs("../../testdata")
	run := func(args ...string) string {
		cmd := exec.Command(tool, append([]string{"bloat"}, args...)...)
		cmd.Dir = td
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("bloat %v: %v\n%s", args, err, b)
		}
		return string(b)
	}
	out := run("-top", "50", "./cli")
	for _, want := range []string{"symbols by retained size", "packages by retained size", "regexp/syntax", "text/template"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	// Function metadata (pc tables, funcdata) is attributed to its function:
	// almost nothing is left without a reference.
	for _, l := range strings.Split(out, "\n") {
		var n int
		if strings.Contains(l, "without a recorded reference") {
			if _, err := fmt.Sscan(l, &n); err == nil && n > 10000 {
				t.Errorf("unattributed: %s", l)
			}
		}
	}
	why := run("-why", "regexp.compile", "./cli")
	for _, want := range []string{"shortest reference chain", "main.main", "regexp.MustCompile", "referenced by"} {
		if !strings.Contains(why, want) {
			t.Errorf("-why lacks %q:\n%s", want, why)
		}
	}
	pkg := run("-why", "regexp/syntax", "./cli")
	if !strings.Contains(pkg, "package regexp/syntax:") || !strings.Contains(pkg, "regexp.compile ->") {
		t.Errorf("-why package:\n%s", pkg)
	}
}
