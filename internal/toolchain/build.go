package toolchain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Environment variables shared between the driver and the toolexec shim.
const (
	envLinker = "GOTREESHAKE_LINKER" // path of patched linker; enables substitution
	envNonce  = "GOTREESHAKE_NONCE"  // forces a relink (defeats the build cache)
	envGraph  = "GOTREESHAKE_GRAPH"  // graph output path (read by patched linker)
	envAllow  = "GOTREESHAKE_REFLECT_ALLOW"
	envICF    = "GOTREESHAKE_ICF" // identical code folding; names the report file
)

// Toolexec implements `go-treeshake toolexec <tool> <args...>`. It is invoked by
// the go command for every tool run; it substitutes the patched linker when
// GOTREESHAKE_LINKER is set and runs every other tool unchanged.
func Toolexec(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("toolexec: missing tool")
	}
	tool := args[0]
	base := strings.TrimSuffix(filepath.Base(tool), ".exe")
	if (os.Getenv(envModRoot) != "" || os.Getenv(envModLink) != "") && len(args) > 1 && args[1] == "-V=full" && !(base == "link" && os.Getenv(envLinker) != "") {
		// The output of builds from module copies differs (file names,
		// build information): keep it apart in the build cache.
		out, err := exec.Command(tool, "-V=full").Output()
		if err != nil {
			return err
		}
		fmt.Printf("%s go-treeshake-modcopy-%s\n", strings.TrimSpace(string(out)), selfHash())
		return nil
	}
	rest, err := modCopyToolexec(base, args[1:])
	if err != nil {
		return err
	}
	args = append([]string{tool}, rest...)
	if base == "link" && os.Getenv(envLinker) != "" {
		if len(args) > 1 && args[1] == "-V=full" {
			// The go command keys its build cache on this line.
			// Include the nonce so the link step is never cached
			// (the graph dump is a side effect of linking).
			out, err := exec.Command(tool, "-V=full").Output()
			if err != nil {
				return err
			}
			fmt.Printf("%s go-treeshake-%s\n", strings.TrimSpace(string(out)), os.Getenv(envNonce))
			return nil
		}
		tool = os.Getenv(envLinker)
	}
	cmd := exec.Command(tool, args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// Config describes how to build the target program.
type Config struct {
	Dir       string   // working directory of the go command
	Packages  []string // package patterns (usually one main package)
	BuildArgs []string // extra flags for `go build` (e.g. -tags, -trimpath)
	Env       []string // extra environment (GOOS=..., GOARCH=...)
	Overlay   string   // optional -overlay file
	// ReflectAllow, if set, is a file of receiver types whose exported
	// methods are kept when reflection could call any method. Using it
	// switches the final link to the patched linker.
	ReflectAllow string
	// ICFReport, if set, enables identical code folding in the patched
	// linker, which writes "<functions> <bytes>" folded into this file.
	ICFReport string
	// ModCopy, if set, builds third-party packages from copies outside
	// the module cache so that the overlay may rewrite them.
	ModCopy *ModCopy
	// Test builds the test binary of the single package in Packages
	// (`go test -c`) instead of the program.
	Test bool
}

// Build runs `go build` producing output. When graphOut is non-empty the
// patched linker is used and the reachability graph is written there.
func Build(cfg Config, output, graphOut string) error {
	args := []string{"build", "-o", output}
	if cfg.Test {
		args = []string{"test", "-c", "-o", output}
	}
	if cfg.Overlay != "" {
		args = append(args, "-overlay", cfg.Overlay)
	}
	env := append(os.Environ(), cfg.Env...)
	toolexec := os.Getenv(envModLink) != ""
	if cfg.ModCopy != nil {
		args, env = cfg.ModCopy.apply(args, env, cfg.BuildArgs)
		toolexec = true
	}
	if graphOut != "" || cfg.ReflectAllow != "" || cfg.ICFReport != "" {
		linker, err := PatchedLinker()
		if err != nil {
			return err
		}
		var nonce [8]byte
		rand.Read(nonce[:])
		toolexec = true
		env = append(env, envLinker+"="+linker, envNonce+"="+hex.EncodeToString(nonce[:]))
		if graphOut != "" {
			abs, err := filepath.Abs(graphOut)
			if err != nil {
				return err
			}
			env = append(env, envGraph+"="+abs)
		} else {
			env = append(env, envGraph+"=")
		}
		if cfg.ReflectAllow != "" {
			abs, err := filepath.Abs(cfg.ReflectAllow)
			if err != nil {
				return err
			}
			env = append(env, envAllow+"="+abs)
		} else {
			env = append(env, envAllow+"=")
		}
		if cfg.ICFReport != "" {
			abs, err := filepath.Abs(cfg.ICFReport)
			if err != nil {
				return err
			}
			os.Remove(abs)
			env = append(env, envICF+"="+abs)
		} else {
			env = append(env, envICF+"=")
		}
	}
	if toolexec {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		args = append(args, "-toolexec", self+" toolexec")
	}
	args = append(args, cfg.BuildArgs...)
	args = append(args, cfg.Packages...)
	cmd := exec.Command("go", args...)
	cmd.Dir = cfg.Dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return &BuildError{Output: string(out), Err: err}
	}
	return nil
}

// BuildError carries the go command's output.
type BuildError struct {
	Output string
	Err    error
}

func (e *BuildError) Error() string { return fmt.Sprintf("go build: %v\n%s", e.Err, e.Output) }

// selfHash identifies this go-treeshake executable, so that build cache
// entries produced through the shim are not reused by a different version.
func selfHash() string {
	self, err := os.Executable()
	if err != nil {
		return "unknown"
	}
	f, err := os.Open(self)
	if err != nil {
		return "unknown"
	}
	defer f.Close()
	h := sha256.New()
	io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// ExeSuffix is the executable suffix of the target ("go env GOEXE": ".exe"
// for Windows, empty otherwise).
func ExeSuffix() string {
	s, _ := GoEnv("GOEXE")
	return s
}
