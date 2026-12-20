package toolchain

import (
	"os"
	"sync"
	"testing"
)

// TestPatchedLinkerConcurrent builds the patched linker from several
// goroutines at once into an empty cache, as parallel jobs do.
func TestPatchedLinkerConcurrent(t *testing.T) {
	if testing.Short() {
		t.Skip("builds cmd/link")
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir()) // UserCacheDir on macOS
	var wg sync.WaitGroup
	errs := make([]error, 4)
	paths := make([]string, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			paths[i], errs[i] = PatchedLinker()
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("goroutine %d: %v", i, err)
		}
		if _, err := os.Stat(paths[i]); err != nil {
			t.Fatalf("goroutine %d: %v", i, err)
		}
	}
}
