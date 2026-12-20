// Package rtprune removes runtime subsystems that a program can never turn
// on. The scheduler, the allocator and the signal handler contain hooks such
// as `if traceEnabled() { ... }` that keep the execution tracer and the CPU
// profiler linked into every Go binary, although only runtime/trace (via
// runtime.StartTrace) and runtime/pprof (via runtime.setcpuprofilerate) can
// enable them. When the linker graph shows that the enabling function is not
// in the binary, the hooks' conditions are constant-folded to false through
// an overlay and the subsystem disappears.
package rtprune

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Feature is a prunable runtime subsystem.
type Feature struct {
	Name     string
	Enablers []string // runtime functions whose absence proves the feature is off
	Edits    []Edit
}

// Edit replaces one exact line fragment in a runtime file.
type Edit struct {
	File     string // relative to GOROOT/src/runtime
	Old, New string
}

// Features known for the supported Go versions.
var Features = []Feature{
	{
		Name:     "execution tracer",
		Enablers: []string{"runtime.StartTrace"},
		Edits: []Edit{
			{"traceruntime.go", "\treturn trace.enabled\n", "\treturn false && trace.enabled\n"},
			{"traceruntime.go", "\treturn trace.enabledWithAllocFree\n", "\treturn false && trace.enabledWithAllocFree\n"},
			{"traceruntime.go", "\treturn trace.shutdown.Load()\n", "\treturn false && trace.shutdown.Load()\n"},
		},
	},
	{
		Name:     "CPU profiler",
		Enablers: []string{"runtime.setcpuprofilerate", "runtime.SetCPUProfileRate"},
		Edits: []Edit{
			{"proc.go", "\tif prof.hz.Load() == 0 {\n", "\tif true || prof.hz.Load() == 0 {\n"},
		},
	},
}

// Plan returns the features that can be pruned given a predicate telling
// whether a symbol is in the binary.
func Plan(inBinary func(string) bool) []Feature {
	var out []Feature
	for _, f := range Features {
		on := false
		for _, e := range f.Enablers {
			if inBinary(e) {
				on = true
			}
		}
		if !on {
			out = append(out, f)
		}
	}
	return out
}

// Overlay applies the features' edits. read returns the current content of
// a file (nil for the pristine file).
func Overlay(goroot string, fs []Feature, read func(path string) []byte) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, f := range fs {
		for _, e := range f.Edits {
			p := filepath.Join(goroot, "src", "runtime", e.File)
			src, ok := out[p]
			if !ok {
				if src = read(p); src == nil {
					b, err := os.ReadFile(p)
					if err != nil {
						return nil, err
					}
					src = b
				}
			}
			s := string(src)
			if strings.Count(s, e.Old) != 1 {
				return nil, fmt.Errorf("runtime/%s: %q not found exactly once (unsupported Go version?) for %s", e.File, strings.TrimSpace(e.Old), f.Name)
			}
			out[p] = []byte(strings.Replace(s, e.Old, e.New, 1))
		}
	}
	return out, nil
}
