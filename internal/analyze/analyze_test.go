package analyze

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/shibukawa/go-treeshake/internal/toolchain"
)

func TestImportable(t *testing.T) {
	for _, c := range []struct {
		from, to string
		ok       bool
	}{
		{"os", "internal/poll", true},
		{"main", "internal/poll", false},
		{"crypto/tls", "crypto/internal/fips140/aes", true},
		{"net/http", "crypto/internal/fips140/aes", false},
		{"net/http", "vendor/golang.org/x/net/idna", true},
		{"example.com/x", "vendor/golang.org/x/net/idna", false},
	} {
		if got := importable(c.from, c.to); got != c.ok {
			t.Errorf("importable(%s, %s) = %v", c.from, c.to, got)
		}
	}
}

// TestEndToEnd strips testdata/hello and checks it still prints the same.
// Note: go test builds go-treeshake's test binary, which is used as -toolexec,
// so we build the real command first.
func TestEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	dir := t.TempDir()
	tool := filepath.Join(dir, "go-treeshake"+exeSuffix)
	if b, err := exec.Command("go", "build", "-o", tool, "../../cmd/go-treeshake").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	td, _ := filepath.Abs("../../testdata")
	out := filepath.Join(dir, "hello"+exeSuffix)
	cmd := exec.Command(tool, "build", "-fmt", "-o", out, "-work", filepath.Join(dir, "work"), "./hello")
	cmd.Dir = td
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	b, err := exec.Command(out).Output()
	if err != nil || string(b) != "hello, world 42\n" {
		t.Fatalf("output %q, %v", b, err)
	}
	orig := filepath.Join(dir, "orig"+exeSuffix)
	if err := toolchain.Build(toolchain.Config{Dir: td, Packages: []string{"./hello"}}, orig, ""); err != nil {
		t.Fatal(err)
	}
	if fileSize(out) >= fileSize(orig)*95/100 {
		t.Fatalf("expected >5%% reduction: %d -> %d", fileSize(orig), fileSize(out))
	}
	_ = io.Discard
}

// TestLinknamePush: the initializer of a variable that is pushed to another
// package with //go:linkname is kept, although no Go code of its own package
// reads it (purego's fakecgo gives runtime and syscall their cgo hooks so).
func TestLinknamePush(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	dir := t.TempDir()
	tool := filepath.Join(dir, "go-treeshake"+exeSuffix)
	if b, err := exec.Command("go", "build", "-o", tool, "../../cmd/go-treeshake").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	td, _ := filepath.Abs("../../testdata")
	out := filepath.Join(dir, "linkname"+exeSuffix)
	cmd := exec.Command(tool, "build", "-o", out, "-work", filepath.Join(dir, "work"), "./linkname")
	cmd.Dir = td
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	b, err := exec.Command(out).CombinedOutput()
	if err != nil || string(b) != "provided: 42\n" {
		t.Fatalf("output %q, %v", b, err)
	}
}

// TestICF: identical code folding (on by default) folds functions of
// testdata/icfdemo, makes the binary smaller and keeps its output.
func TestICF(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	if a := runtime.GOARCH; a != "amd64" && a != "arm64" {
		t.Skip("identical code folding is implemented for amd64 and arm64")
	}
	dir := t.TempDir()
	tool := filepath.Join(dir, "go-treeshake"+exeSuffix)
	if b, err := exec.Command("go", "build", "-o", tool, "../../cmd/go-treeshake").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	td, _ := filepath.Abs("../../testdata")
	build := func(name string, flags ...string) (string, string) {
		out := filepath.Join(dir, name+exeSuffix)
		args := append(append([]string{"build"}, flags...), "-o", out, "-work", filepath.Join(dir, "work-"+name), "./icfdemo")
		cmd := exec.Command(tool, args...)
		cmd.Dir = td
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, b)
		}
		return out, string(b)
	}
	icf, log := build("icf")
	noicf, _ := build("noicf", "-no-icf")
	if !strings.Contains(log, "identical code folding: ") {
		t.Fatalf("nothing folded:\n%s", log)
	}
	if fileSize(icf) >= fileSize(noicf) {
		t.Errorf("not smaller: %d with folding, %d without", fileSize(icf), fileSize(noicf))
	}
	orig := filepath.Join(dir, "orig"+exeSuffix)
	if err := toolchain.Build(toolchain.Config{Dir: td, Packages: []string{"./icfdemo"}}, orig, ""); err != nil {
		t.Fatal(err)
	}
	want, err := exec.Command(orig).Output()
	if err != nil {
		t.Fatal(err)
	}
	got, err := exec.Command(icf).Output()
	if err != nil || string(got) != string(want) {
		t.Fatalf("output %q, %v; want %q", got, err, want)
	}
}

// TestLinknameLocals: every form of the directive names a local symbol.
func TestLinknameLocals(t *testing.T) {
	src := "package p\n\nimport _ \"unsafe\"\n\n//go:linkname a runtime.a\nvar a int\n\n//go:linkname b\nvar b int\n\n// go:linkname c x.c\nvar c int\n"
	f, err := parser.ParseFile(token.NewFileSet(), "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	got := linknameLocals([]*ast.File{f})
	if !got["a"] || !got["b"] || got["c"] || len(got) != 2 {
		t.Fatalf("linknameLocals = %v", got)
	}
}

// TestDefaultFIPSMode: a program built to run in FIPS 140 mode by default is
// recognized from its build information (-fips-inits refuses it).
func TestDefaultFIPSMode(t *testing.T) {
	for _, c := range []struct{ godebug, want string }{{"", ""}, {"godebug fips140=on\n", "on"}} {
		dir := t.TempDir()
		mod := "module example.com/f\n\ngo 1.24\n" + c.godebug
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		exe := filepath.Join(dir, "f"+exeSuffix)
		cmd := exec.Command("go", "build", "-o", exe, ".")
		cmd.Dir = dir
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, b)
		}
		if got := defaultFIPSMode(exe); got != c.want {
			t.Errorf("godebug %q: defaultFIPSMode = %q, want %q", c.godebug, got, c.want)
		}
	}
}
