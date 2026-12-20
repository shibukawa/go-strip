package testrun

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestApptests runs `go-treeshake test` on testdata/apptests: no regression,
// the reflective lookup of a type registered only by a test is reported,
// and the start-up comparison runs.
func TestApptests(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	dir := t.TempDir()
	tool := filepath.Join(dir, "go-treeshake"+exeSuffix)
	if b, err := exec.Command("go", "build", "-o", tool, "../../cmd/go-treeshake").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	cmd := exec.Command(tool, "test", "-work", filepath.Join(dir, "work"), "./...")
	cmd.Dir = "../../testdata/apptests"
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go-treeshake test: %v\n%s", err, out)
	}
	for _, want := range []string{
		"0 with regressions",
		"missing: example.com/testdata/apptests/calc.Echo",
		"start-up: original initialized=true, stripped initialized=true",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}
