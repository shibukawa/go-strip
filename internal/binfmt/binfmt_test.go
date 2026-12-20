package binfmt

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// buildHello cross-compiles testdata/hello.
func buildHello(t *testing.T, goos, goarch string) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds binaries")
	}
	out := filepath.Join(t.TempDir(), "hello-"+goos+"-"+goarch)
	cmd := exec.Command("go", "build", "-o", out, "./hello")
	cmd.Dir = filepath.Join("..", "..", "testdata")
	cmd.Env = append(cmd.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, b)
	}
	return out
}

func TestFormats(t *testing.T) {
	for _, tc := range []struct{ goos, goarch, format, arch string }{
		{"linux", "amd64", "elf", "amd64"},
		{"linux", "arm64", "elf", "arm64"},
		{"windows", "amd64", "pe", "amd64"},
		{"darwin", "arm64", "macho", "arm64"},
		{"darwin", "amd64", "macho", "amd64"},
		{"js", "wasm", "wasm", "wasm"},
		{"wasip1", "wasm", "wasm", "wasm"},
	} {
		t.Run(tc.goos+"/"+tc.goarch, func(t *testing.T) {
			b, err := Open(buildHello(t, tc.goos, tc.goarch))
			if err != nil {
				t.Fatal(err)
			}
			if b.Format != tc.format || b.Arch != tc.arch {
				t.Fatalf("got %s/%s", b.Format, b.Arch)
			}
			if b.Lookup("main.main") == nil {
				t.Fatal("main.main not found")
			}
			g, err := b.References()
			if err != nil {
				t.Fatal(err)
			}
			var tasks []*InitTask
			if tc.format != "wasm" {
				tasks, err = b.InitTasks()
				if err != nil {
					t.Fatal(err)
				}
				var pkgs []string
				for _, tk := range tasks {
					pkgs = append(pkgs, tk.Pkg())
				}
				if !strings.Contains(strings.Join(pkgs, " "), "unicode") {
					t.Fatalf("init tasks %v lack unicode", pkgs)
				}
			}
			res := g.AnalyzeInitOnly(tasks)
			if !res.Live[b.Lookup("main.main")] {
				t.Fatal("main.main not live")
			}
			if len(res.InitOnly) == 0 {
				t.Fatal("no init-only symbols found")
			}
		})
	}
}

func TestPatchInit(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("runs the patched binary")
	}
	in := buildHello(t, "linux", "amd64")
	out := in + ".patched"
	var log strings.Builder
	if err := PatchInit(in, out, []string{"unicode.init"}, &log); err != nil {
		t.Fatal(err)
	}
	b, _ := exec.Command(out).CombinedOutput()
	if string(b) != "hello, world 42\n" {
		t.Fatalf("patched output %q", b)
	}
	pb, err := Open(out)
	if err != nil {
		t.Fatal(err)
	}
	tasks, _ := pb.InitTasks()
	for _, tk := range tasks {
		for _, f := range tk.Fns {
			if f != nil && f.Name == "unicode.init" {
				t.Fatal("unicode.init still scheduled")
			}
		}
	}
}
