package analyze

import (
	"io"
	"os/exec"
	"path/filepath"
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
