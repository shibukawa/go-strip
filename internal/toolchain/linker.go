// Package toolchain builds and drives a lightly patched copy of the Go linker
// (cmd/link) that dumps the complete reachable symbol graph after dead code
// elimination.
//
// The stock linker's -dumpdep flag only prints the first edge through which
// each symbol was discovered (a spanning tree), which is not enough to decide
// whether a symbol is reachable *only* through package initialization. The
// patched linker is built from the installed GOROOT sources with `go build
// -overlay`, so it always matches the toolchain that compiles the program and
// it works for every GOOS/GOARCH the toolchain supports (ELF, PE, Mach-O and
// wasm output alike).
package toolchain

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

//go:embed gotreeshake_dump.go.txt
var dumpSource string

// Anchors in cmd/link/internal/ld/deadcode.go that the patch hooks into.
const (
	anchorMark = "	if symIdx != 0 && !d.ldr.AttrReachable(symIdx) {\n"
	anchorEnd  = "	if *flagPruneWeakMap {\n		d.mapinitcleanup()\n	}\n}\n"
	// In cmd/link/internal/ld/main.go.
	anchorLinksetup   = "\tctxt.linksetup()\n"
	anchorTextaddress = "\tctxt.textaddress()\n"
	// In cmd/link/internal/ld/data.go.
	anchorExtreloc = "func extreloc("
	// When reflection may call any exported method ("reflectSeen"), the
	// linker keeps exported methods of every type used in interfaces. The
	// patch lets an allowlist restrict that to selected receiver types.
	anchorReflect = "if (d.reflectSeen && (m.isExported() || d.dynlink)) ||"
)

// GoEnv returns the value of a `go env` variable.
func GoEnv(name string) (string, error) {
	out, err := exec.Command("go", "env", name).Output()
	if err != nil {
		return "", fmt.Errorf("go env %s: %w", name, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// PatchedLinker returns the path of the graph-dumping linker for the current
// toolchain, building it on first use.
func PatchedLinker() (string, error) {
	goroot, err := GoEnv("GOROOT")
	if err != nil {
		return "", err
	}
	version, err := GoEnv("GOVERSION")
	if err != nil {
		return "", err
	}
	deadcodePath := filepath.Join(goroot, "src", "cmd", "link", "internal", "ld", "deadcode.go")
	orig, err := os.ReadFile(deadcodePath)
	if err != nil {
		return "", err
	}
	mainPath := filepath.Join(filepath.Dir(deadcodePath), "main.go")
	mainOrig, err := os.ReadFile(mainPath)
	if err != nil {
		return "", err
	}
	dataPath := filepath.Join(filepath.Dir(deadcodePath), "data.go")
	dataOrig, err := os.ReadFile(dataPath)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write([]byte(version))
	h.Write([]byte(goroot))
	h.Write(orig)
	h.Write(mainOrig)
	h.Write(dataOrig)
	h.Write([]byte(dumpSource))
	key := hex.EncodeToString(h.Sum(nil))[:16]

	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	dir := filepath.Join(cache, "go-treeshake", key)
	exe := filepath.Join(dir, "link")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if _, err := os.Stat(exe); err == nil {
		return exe, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}

	src := string(orig)
	if strings.Count(src, anchorMark) != 1 || strings.Count(src, anchorEnd) != 1 || strings.Count(src, anchorReflect) != 1 {
		return "", fmt.Errorf("cannot patch %s: anchors not found (unsupported Go version %s?)", deadcodePath, version)
	}
	src = strings.Replace(src, anchorMark, anchorMark+"\t\tif parent == 0 {\n\t\t\tgotreeshakeRoots = append(gotreeshakeRoots, symIdx)\n\t\t}\n", 1)
	src = strings.Replace(src, anchorEnd, "	if *flagPruneWeakMap {\n		d.mapinitcleanup()\n	}\n	gotreeshakeICF(&d)\n	gotreeshakeDumpGraph(&d)\n}\n", 1)

	// Same line, but also record which methods are kept only because of
	// reflection (the rest of the condition is unchanged).
	const reflectLine = "if (d.reflectSeen && (m.isExported() || d.dynlink)) || d.ifaceMethod[m.m] || d.genericIfaceMethod[m.m.name] {"
	if strings.Count(src, reflectLine) != 1 {
		return "", fmt.Errorf("cannot patch %s: method marking condition changed (unsupported Go version %s?)", deadcodePath, version)
	}
	// Identical code folding: the copies leave the function lists after
	// linksetup and take the address of the function kept after
	// textaddress (gotreeshake_dump.go).
	mainSrc := string(mainOrig)
	if strings.Count(mainSrc, anchorLinksetup) != 1 || strings.Count(mainSrc, anchorTextaddress) != 1 {
		return "", fmt.Errorf("cannot patch %s: anchors not found (unsupported Go version %s?)", mainPath, version)
	}
	mainSrc = strings.Replace(mainSrc, anchorLinksetup, anchorLinksetup+"\tgotreeshakeICFTextp(ctxt)\n", 1)
	mainSrc = strings.Replace(mainSrc, anchorTextaddress, anchorTextaddress+"\tgotreeshakeICFAlias(ctxt)\n", 1)
	// With external linking, relocations the host linker resolves name the
	// function kept instead of a copy (which has no symbol table entry).
	dataSrc := string(dataOrig)
	if strings.Count(dataSrc, anchorExtreloc) != 1 {
		return "", fmt.Errorf("cannot patch %s: anchors not found (unsupported Go version %s?)", dataPath, version)
	}
	dataSrc = strings.Replace(dataSrc, anchorExtreloc, "func gotreeshakeExtreloc0(", 1)

	src = strings.Replace(src, reflectLine, "if gotreeshakeMarkMethod(&d, m, d.reflectSeen && (m.isExported() || d.dynlink), d.ifaceMethod[m.m] || d.genericIfaceMethod[m.m.name]) {", 1)

	// Several go-treeshake processes may build the linker at the same
	// time (parallel CI jobs, tests): each works in its own directory and
	// the finished binary is moved into place atomically.
	work, err := os.MkdirTemp(dir, "build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	patched := filepath.Join(work, "deadcode.go")
	patchedMain := filepath.Join(work, "main.go")
	patchedData := filepath.Join(work, "data.go")
	if err := os.WriteFile(patchedData, []byte(dataSrc), 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(patchedMain, []byte(mainSrc), 0o644); err != nil {
		return "", err
	}
	dump := filepath.Join(work, "gotreeshake_dump.go")
	if err := os.WriteFile(patched, []byte(src), 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(dump, []byte(dumpSource), 0o644); err != nil {
		return "", err
	}
	ov := map[string]map[string]string{"Replace": {
		deadcodePath: patched,
		mainPath:     patchedMain,
		dataPath:     patchedData,
		filepath.Join(filepath.Dir(deadcodePath), "gotreeshake_dump.go"): dump,
	}}
	ovData, _ := json.Marshal(ov)
	ovPath := filepath.Join(work, "overlay.json")
	if err := os.WriteFile(ovPath, ovData, 0o644); err != nil {
		return "", err
	}
	tmp := filepath.Join(work, filepath.Base(exe))
	cmd := exec.Command("go", "build", "-overlay", ovPath, "-o", tmp, "cmd/link")
	// The linker must be built for the host, whatever the target is.
	cmd.Env = append(os.Environ(), "GOOS=", "GOARCH=", "CGO_ENABLED=0", "GOFLAGS=")
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("building patched linker: %w", err)
	}
	if err := os.Rename(tmp, exe); err != nil {
		if _, statErr := os.Stat(exe); statErr == nil {
			return exe, nil // another process finished first
		}
		return "", err
	}
	return exe, nil
}
