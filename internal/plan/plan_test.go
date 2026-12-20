package plan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shibukawa/go-treeshake/internal/analyze"
)

func TestMergeKeepsUserChoices(t *testing.T) {
	p := filepath.Join(t.TempDir(), "go-treeshake.yaml")
	pl := &Plan{}
	pl.Merge(&analyze.Report{
		Removed: []analyze.Decision{{Unit: "a: var X", File: "/x/a.go:3"}, {Unit: "b: var Y", Warnings: []string{"may panic: calls regexp.MustCompile"}}},
		Kept:    []analyze.Decision{{Unit: "c: var Z", Reason: "writes live state: c.reg"}},
	}, "linux/amd64", "")
	if err := pl.Save(p); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	edited := strings.Replace(string(data), "id: 'b: var Y'\n    action: remove", "id: 'b: var Y'\n    action: keep", 1)
	if edited == string(data) {
		t.Fatalf("unexpected plan format:\n%s", data)
	}
	os.WriteFile(p, []byte(edited), 0o644)

	pl, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if oo := pl.OptOut(); !oo["b: var Y"] || oo["a: var X"] {
		t.Fatalf("OptOut = %v", oo)
	}
	// Second run on another target: b is reported as opted out, a new
	// entry appears with the default action.
	pl.Merge(&analyze.Report{
		Removed:  []analyze.Decision{{Unit: "a: var X"}, {Unit: "d: var W"}},
		OptedOut: []analyze.Decision{{Unit: "b: var Y"}},
	}, "js/wasm", "")
	got := map[string]Entry{}
	for _, e := range pl.Initializers {
		got[e.ID] = e
	}
	if got["b: var Y"].Action != Keep || got["d: var W"].Action != Remove || len(got["a: var X"].Targets) != 2 {
		t.Fatalf("merge result %+v", pl.Initializers)
	}
	if len(pl.NotRemovable) != 0 {
		t.Fatalf("not_removable should be regenerated: %+v", pl.NotRemovable)
	}
}

func TestLoadRejectsBadAction(t *testing.T) {
	p := filepath.Join(t.TempDir(), "p.yaml")
	os.WriteFile(p, []byte("version: 1\ninitializers:\n  - id: x\n    action: delete\n"), 0o644)
	if _, err := Load(p); err == nil {
		t.Fatal("expected error")
	}
}
