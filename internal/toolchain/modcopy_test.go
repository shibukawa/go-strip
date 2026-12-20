package toolchain

import (
	"path/filepath"
	"strings"
	"testing"
)

// p converts a slash path to the host's form (the rules the go command
// passes use host paths).
func p(s string) string { return filepath.FromSlash(s) }

func TestRewriteTrimpath(t *testing.T) {
	root, mc := p("/c/mods"), p("/home/u/go/pkg/mod")
	// Without -trimpath: copies map back to the module cache, overlaid
	// files keep the name of the file they replace.
	got := rewriteTrimpath(p("/w/ov/a.go")+"=>"+p("/c/mods/x.org/m@v1.0.0/a.go")+";$WORK/b001=>", root, mc, false)
	want := root + "=>" + mc + ";" + p("/w/ov/a.go") + "=>" + p("/home/u/go/pkg/mod/x.org/m@v1.0.0/a.go") + ";$WORK/b001=>"
	if got != want {
		t.Errorf("no trimpath:\n got %s\nwant %s", got, want)
	}
	// With -trimpath: module@version, unescaped.
	from := p("/c/mods/github.com/!burnt!sushi/toml@v1.2.0")
	got = rewriteTrimpath(from+"=>github.com/BurntSushi/toml;$WORK/b001=>", root, mc, true)
	want = from + "=>github.com/BurntSushi/toml@v1.2.0;$WORK/b001=>"
	if got != want {
		t.Errorf("trimpath:\n got %s\nwant %s", got, want)
	}
}

func TestFixModinfo(t *testing.T) {
	in := strings.ReplaceAll("path\tex/p\nmod\tex\t(devel)\t\ndep\tx.org/m\tv1.0.0\t\n=>\tCOPY\t\t\ndep\ty.org/n\tv2.0.0\th1:keep=\nbuild\t-compiler=gc\n", "COPY", p("/c/mods/x.org/m@v1.0.0"))
	sums := map[string]string{"x.org/m v1.0.0": "h1:abc="}
	got, ok := fixModinfo(in, p("/c/mods"), sums)
	want := "path\tex/p\nmod\tex\t(devel)\t\ndep\tx.org/m\tv1.0.0\th1:abc=\ndep\ty.org/n\tv2.0.0\th1:keep=\nbuild\t-compiler=gc\n"
	if !ok || got != want {
		t.Errorf("got %q (%v)\nwant %q", got, ok, want)
	}
	// User replacements are kept.
	in2 := "dep\tx.org/m\tv1.0.0\t\n=>\t../m\t(devel)\t\n"
	if got, ok := fixModinfo(in2, p("/c/mods"), sums); ok || got != in2 {
		t.Errorf("user replacement changed: %q", got)
	}
}
