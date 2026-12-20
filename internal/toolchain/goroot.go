package toolchain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// envModLink maps the module cache symlink back to the real module cache in
// file names ("link=>real"); see RedirectModCache.
const envModLink = "GOTREESHAKE_MODCACHE_LINK"

// RedirectModCache handles toolchains downloaded by the go command
// (`toolchain go1.27.4` in go.mod): their GOROOT is inside the module cache,
// where the go command refuses overlays, so neither the patched linker nor
// the runtime changes could be built. The go command compares path names
// only, so go-treeshake points GOMODCACHE at a symlink to the same module
// cache and runs the downloaded toolchain directly (GOTOOLCHAIN=local), so
// GOROOT keeps its real path and may be overlaid. File names under the
// symlink are mapped back by the toolexec shim.
func RedirectModCache() error {
	if os.Getenv(envModLink) != "" {
		return nil // already done (child process)
	}
	out, err := exec.Command("go", "env", "-json", "GOROOT", "GOMODCACHE").Output()
	if err != nil {
		return fmt.Errorf("go env: %w", err)
	}
	var ev map[string]string
	if err := json.Unmarshal(out, &ev); err != nil {
		return err
	}
	goroot, mc := ev["GOROOT"], ev["GOMODCACHE"]
	if mc == "" || !strings.HasPrefix(goroot, mc+string(filepath.Separator)) {
		return nil
	}
	if runtime.GOOS == "windows" {
		return fmt.Errorf("the go toolchain %s is inside the module cache, which cannot be overlaid; install it outside (or set GOTOOLCHAIN=local with that version on PATH)", goroot)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	h := sha256.Sum256([]byte(mc))
	link := filepath.Join(cache, "go-treeshake", "modcache-"+hex.EncodeToString(h[:4]))
	if target, err := os.Readlink(link); err != nil || target != mc {
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			return err
		}
		os.Remove(link)
		if err := os.Symlink(mc, link); err != nil {
			if t, err2 := os.Readlink(link); err2 != nil || t != mc { // another process may have made it
				return err
			}
		}
	}
	os.Setenv("GOMODCACHE", link)
	os.Setenv(envModLink, link+"=>"+mc)
	// Run that toolchain directly: through the symlinked module cache the
	// go command would locate it under the symlink as well.
	os.Setenv("PATH", filepath.Join(goroot, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	os.Setenv("GOTOOLCHAIN", "local")
	return nil
}
