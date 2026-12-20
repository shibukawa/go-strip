package toolchain

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/mod/module"
)

// The go command refuses overlays of files beneath GOMODCACHE, so the
// initializers of third-party modules cannot be rewritten in place. A ModCopy
// copies the packages of those modules out of the module cache and points the
// build at the copies with version-specific replace directives in a separate
// go.mod (-modfile); the user's go.mod is not touched. The toolexec shim then
// makes the result indistinguishable from a normal build: file names in the
// binary are mapped back to their module cache names (-trimpath rewrites of the
// compiler and assembler) and the module information embedded for
// runtime/debug.ReadBuildInfo and `go version -m` is restored to the original
// (no replacements, original checksums).
type ModCopy struct {
	Root     string // directory holding the copies (laid out like GOMODCACHE)
	ModCache string // GOMODCACHE
	ModFile  string // go.mod with the replace directives (-modfile)
	SumFile  string // the original go.sum
	Modules  int    // number of modules copied
}

// Environment variables read by the toolexec shim.
const (
	envModRoot  = "GOTREESHAKE_MODCOPY_ROOT"
	envModCache = "GOTREESHAKE_MODCOPY_CACHE"
	envModSum   = "GOTREESHAKE_MODCOPY_SUM"
	envModTrim  = "GOTREESHAKE_MODCOPY_TRIM"
)

// ModCopyRoot is where module copies are kept. Module versions are immutable,
// so copies are shared by all runs.
func ModCopyRoot() string {
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	return filepath.Join(cache, "go-treeshake", "mods")
}

type listedModule struct {
	Path    string
	Version string
	Dir     string
	Main    bool
	Replace *listedModule
}

type listedPackage struct {
	ImportPath string
	Dir        string
	Standard   bool
	Module     *listedModule
	EmbedFiles []string
	TestEmbedFiles,
	XTestEmbedFiles []string
}

// PrepareModCopy copies the module cache packages the build uses and returns
// the configuration to build from the copies. It returns nil (and no error)
// when the build does not use the module cache in a way that can be
// redirected: GOPATH mode, workspaces, vendoring, or an explicit -mod/-modfile.
//
// extra are more package patterns whose dependencies the copies must cover
// (the packages whose tests are built).
func PrepareModCopy(cfg Config, extra []string, workDir string, log io.Writer) (*ModCopy, error) {
	for _, a := range cfg.BuildArgs {
		if strings.HasPrefix(a, "-mod=") || strings.HasPrefix(a, "-modfile") || a == "-mod" {
			return nil, nil
		}
	}
	env := append(os.Environ(), cfg.Env...)
	ecmd := exec.Command("go", "env", "-json", "GOMOD", "GOWORK", "GOMODCACHE", "GOFLAGS")
	ecmd.Dir, ecmd.Env = cfg.Dir, env
	eout, err := ecmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go env: %w", err)
	}
	var ev map[string]string
	if err := json.Unmarshal(eout, &ev); err != nil {
		return nil, err
	}
	gomod, gowork, modcache, goflags := ev["GOMOD"], ev["GOWORK"], ev["GOMODCACHE"], ev["GOFLAGS"]
	if gomod == "" || gomod == os.DevNull || (gowork != "" && gowork != "off") || modcache == "" {
		return nil, nil
	}
	if strings.Contains(goflags, "-mod") {
		return nil, nil
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(gomod), "vendor", "modules.txt")); err == nil {
		return nil, nil // vendored: already rewritable
	}

	// Packages of the build, including those only tests use.
	args := []string{"list", "-deps", "-test", "-json=ImportPath,Dir,Standard,Module,EmbedFiles,TestEmbedFiles,XTestEmbedFiles"}
	args = append(args, listFlags(cfg.BuildArgs)...)
	args = append(args, cfg.Packages...)
	args = append(args, extra...)
	cmd := exec.Command("go", args...)
	cmd.Dir, cmd.Env = cfg.Dir, env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %v\n%s", err, stderr.String())
	}
	root := ModCopyRoot()
	sep := string(filepath.Separator)
	mods := map[string]*listedModule{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var p listedPackage
		if err := dec.Decode(&p); err != nil {
			return nil, err
		}
		m := p.Module
		if p.Standard || m == nil || m.Main || m.Replace != nil || m.Version == "" || m.Dir == "" {
			continue
		}
		if !strings.HasPrefix(p.Dir, modcache+sep) || !strings.HasPrefix(m.Dir, modcache+sep) {
			continue
		}
		rel, _ := filepath.Rel(modcache, p.Dir)
		if err := copyPackage(p.Dir, filepath.Join(root, rel), append(append(p.EmbedFiles, p.TestEmbedFiles...), p.XTestEmbedFiles...)); err != nil {
			return nil, err
		}
		mods[m.Path+"@"+m.Version] = m
	}
	if len(mods) == 0 {
		return nil, nil
	}

	orig, err := os.ReadFile(gomod)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.Write(orig)
	b.WriteString("\n// Added by go-treeshake: build third-party packages from copies so\n// that their initializers can be rewritten.\n")
	for _, m := range sortedModules(mods) {
		rel, _ := filepath.Rel(modcache, m.Dir)
		dst := filepath.Join(root, rel)
		if err := copyGoMod(m, dst); err != nil {
			return nil, err
		}
		fmt.Fprintf(&b, "replace %s %s => %s\n", m.Path, m.Version, strconv.Quote(dst))
	}
	// File names are mapped to the real module cache, also when the build
	// goes through the symlink of RedirectModCache.
	realMC := modcache
	if from, to, ok := strings.Cut(os.Getenv(envModLink), "=>"); ok && from == modcache {
		realMC = to
	}
	mc := &ModCopy{Root: root, ModCache: realMC, Modules: len(mods)}
	mc.ModFile = filepath.Join(workDir, "go.treeshake.mod")
	if err := os.WriteFile(mc.ModFile, b.Bytes(), 0o644); err != nil {
		return nil, err
	}
	sum := strings.TrimSuffix(gomod, ".mod") + ".sum"
	sumData, err := os.ReadFile(sum)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	mc.SumFile = filepath.Join(workDir, "go.treeshake.sum")
	if err := os.WriteFile(mc.SumFile, sumData, 0o644); err != nil {
		return nil, err
	}
	if log != nil {
		fmt.Fprintf(log, "dependencies: building %d module(s) from copies in %s\n", len(mods), root)
	}
	return mc, nil
}

// listFlags keeps the go build flags that affect which packages are listed.
func listFlags(buildArgs []string) []string {
	var out []string
	for i := 0; i < len(buildArgs); i++ {
		a := buildArgs[i]
		switch {
		case a == "-tags" && i+1 < len(buildArgs):
			out = append(out, a, buildArgs[i+1])
			i++
		case strings.HasPrefix(a, "-tags="):
			out = append(out, a)
		}
	}
	return out
}

func sortedModules(mods map[string]*listedModule) []*listedModule {
	keys := make([]string, 0, len(mods))
	for k := range mods {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]*listedModule, len(keys))
	for i, k := range keys {
		out[i] = mods[k]
	}
	return out
}

// copyPackage copies the files of one package directory (not its
// subdirectories, which are other packages) plus its embedded files.
func copyPackage(src, dst string, embeds []string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, e := range entries {
		if e.Type().IsRegular() {
			if err := copyFile(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
	}
	for _, f := range embeds {
		d := filepath.Join(dst, f)
		if err := os.MkdirAll(filepath.Dir(d), 0o755); err != nil {
			return err
		}
		if err := copyFile(filepath.Join(src, f), d); err != nil {
			return err
		}
	}
	return nil
}

// copyGoMod gives the copy of a module its go.mod. Modules without one
// (pre-module code) get a minimal file, as the go command synthesizes.
func copyGoMod(m *listedModule, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(m.Dir, "go.mod")); err == nil {
		return copyFile(filepath.Join(m.Dir, "go.mod"), filepath.Join(dst, "go.mod"))
	}
	d := filepath.Join(dst, "go.mod")
	if _, err := os.Stat(d); err == nil {
		return nil
	}
	return writeAtomic(d, []byte("module "+m.Path+"\n"))
}

// copyFile copies a file unless the destination already exists (module
// contents never change for a given version).
func copyFile(src, dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return writeAtomic(dst, data)
}

func writeAtomic(dst string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(dst), ".tmp-")
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(f.Name())
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return err
	}
	if err := os.Rename(f.Name(), dst); err != nil {
		os.Remove(f.Name())
		if _, statErr := os.Stat(dst); statErr == nil {
			return nil
		}
		return err
	}
	return nil
}

// apply adds the module copy to a build: the go.mod with the replacements
// and the environment the toolexec shim needs.
func (mc *ModCopy) apply(args []string, env []string, buildArgs []string) ([]string, []string) {
	args = append(args, "-modfile="+mc.ModFile)
	trim := "0"
	for _, a := range buildArgs {
		if a == "-trimpath" || a == "-trimpath=true" {
			trim = "1"
		}
	}
	if strings.Contains(os.Getenv("GOFLAGS"), "-trimpath") {
		trim = "1"
	}
	env = append(env, envModRoot+"="+mc.Root, envModCache+"="+mc.ModCache, envModSum+"="+mc.SumFile, envModTrim+"="+trim)
	return args, env
}

// BuildFlags returns the flags tools such as go/packages need to see the
// same packages as the build.
func (mc *ModCopy) BuildFlags() []string {
	if mc == nil {
		return nil
	}
	return []string{"-modfile=" + mc.ModFile}
}

// DisplayPath maps a file of a copy back to its module cache name.
func DisplayPath(path string) string {
	root := ModCopyRoot() + string(filepath.Separator)
	if strings.HasPrefix(path, root) {
		return "$GOMODCACHE/" + filepath.ToSlash(path[len(root):])
	}
	return path
}

// modCopyToolexec adjusts tool invocations of a build that uses a ModCopy.
// It returns the (possibly rewritten) arguments.
func modCopyToolexec(tool string, args []string) ([]string, error) {
	root := os.Getenv(envModRoot)
	link := os.Getenv(envModLink)
	if root == "" && link == "" {
		return args, nil
	}
	rewrite := func(rules string) string {
		if root != "" {
			rules = rewriteTrimpath(rules, root, os.Getenv(envModCache), os.Getenv(envModTrim) == "1")
		}
		if link != "" {
			// Packages read through the module cache symlink (see
			// RedirectModCache) get their usual names.
			rules = link + ";" + rules
		}
		return rules
	}
	switch tool {
	case "compile", "asm", "cgo":
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-trimpath" {
				args[i+1] = rewrite(args[i+1])
				return args, nil
			}
			if v, ok := strings.CutPrefix(args[i], "-trimpath="); ok {
				args[i] = "-trimpath=" + rewrite(v)
				return args, nil
			}
		}
	case "link":
		if root == "" {
			return args, nil
		}
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-importcfg" {
				p, err := fixImportcfg(args[i+1], root)
				if err != nil {
					return nil, err
				}
				args[i+1] = p
				return args, nil
			}
		}
	}
	return args, nil
}

// rewriteTrimpath maps source file names of copied packages to what the
// go command would record for the module cache: the absolute module cache
// path, or module@version with -trimpath.
func rewriteTrimpath(rules, root, modcache string, trim bool) string {
	var out []string
	if !trim {
		out = append(out, root+"=>"+modcache)
	}
	for _, r := range strings.Split(rules, ";") {
		from, to, ok := strings.Cut(r, "=>")
		if ok && !trim && strings.HasPrefix(to, root+string(filepath.Separator)) {
			// Overlaid files are named after the file they replace.
			r = from + "=>" + modcache + to[len(root):]
		}
		if ok && trim && strings.HasPrefix(from, root+string(filepath.Separator)) {
			rel := filepath.ToSlash(from[len(root)+1:])
			if at := strings.LastIndex(rel, "@"); at >= 0 {
				if p, err := module.UnescapePath(rel[:at]); err == nil {
					if v, err := module.UnescapeVersion(rel[at+1:]); err == nil {
						r = from + "=>" + p + "@" + v
					}
				}
			}
		}
		out = append(out, r)
	}
	return strings.Join(out, ";")
}

// fixImportcfg rewrites the modinfo line of the linker's importcfg so that the
// embedded build information shows the modules as they are in go.mod.
func fixImportcfg(path, root string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sums, err := readSums(os.Getenv(envModSum))
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	changed := false
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Text()
		if q, ok := strings.CutPrefix(line, "modinfo "); ok {
			if s, err := strconv.Unquote(q); err == nil {
				if fixed, ok := fixModinfo(s, root, sums); ok {
					line = "modinfo " + strconv.Quote(fixed)
					changed = true
				}
			}
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	if !changed {
		return path, nil
	}
	p := path + ".treeshake"
	return p, os.WriteFile(p, out.Bytes(), 0o644)
}

func readSums(path string) (map[string]string, error) {
	sums := map[string]string{}
	if path == "" {
		return sums, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	for _, l := range strings.Split(string(data), "\n") {
		f := strings.Fields(l)
		if len(f) == 3 && !strings.HasSuffix(f[1], "/go.mod") {
			sums[f[0]+" "+f[1]] = f[2]
		}
	}
	return sums, nil
}

// fixModinfo turns "dep P V\n=> COPYDIR" pairs back into "dep P V SUM".
// The text is the runtime/debug.BuildInfo format between its 16-byte
// start and end markers.
func fixModinfo(s, root string, sums map[string]string) (string, bool) {
	lines := strings.Split(s, "\n")
	changed := false
	var out []string
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if strings.HasPrefix(l, "dep\t") && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "=>\t") {
			f := strings.Split(l, "\t")
			r := strings.Split(lines[i+1], "\t")
			if len(f) >= 3 && len(r) >= 2 && strings.HasPrefix(r[1], root+string(filepath.Separator)) {
				out = append(out, "dep\t"+f[1]+"\t"+f[2]+"\t"+sums[f[1]+" "+f[2]])
				i++
				changed = true
				continue
			}
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n"), changed
}
