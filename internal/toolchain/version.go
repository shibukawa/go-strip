package toolchain

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"
)

// goMinor parses "go1.28rc1" or "go1.27.5" into (1, 28). ok is false for
// development versions.
func goMinor(v string) (major, minor int, ok bool) {
	v = strings.TrimPrefix(v, "go")
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return 0, 0, false
	}
	maj, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, false
	}
	m := parts[1]
	if i := strings.IndexFunc(m, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		m = m[:i]
	}
	min, err := strconv.Atoi(m)
	if err != nil {
		return 0, 0, false
	}
	return maj, min, true
}

// CheckToolchain verifies that go-treeshake can read the toolchain's
// sources: go-treeshake parses and type-checks the standard library with the
// go/parser and go/types it was built with, so it must not be older than the
// toolchain (a newer language version may not parse).
func CheckToolchain() error {
	tc, err := GoEnv("GOVERSION")
	if err != nil {
		return err
	}
	return checkVersions(runtime.Version(), tc)
}

func checkVersions(built, toolchain string) error {
	bmaj, bmin, ok1 := goMinor(built)
	tmaj, tmin, ok2 := goMinor(toolchain)
	if !ok1 || !ok2 {
		return nil
	}
	if tmaj > bmaj || tmaj == bmaj && tmin > bmin {
		return fmt.Errorf("go-treeshake was built with %s but the go toolchain is %s; reinstall it with that toolchain "+
			"(go install github.com/shibukawa/go-treeshake/cmd/go-treeshake@latest) or use go tool go-treeshake", built, toolchain)
	}
	return nil
}
