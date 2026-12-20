package startup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sample = `100 execve("./prog", ["./prog"], 0x7ffd /* 30 vars */) = 0
100 arch_prctl(ARCH_SET_FS, 0x5a0b30) = 0
100 mmap(NULL, 262144, PROT_READ|PROT_WRITE, MAP_PRIVATE|MAP_ANONYMOUS, -1, 0) = 0x7f
100 prctl(PR_SET_VMA, PR_SET_VMA_ANON_NAME, 0x7f, 262144, " Go: heap") = 0
100 prlimit64(0, RLIMIT_NOFILE, NULL, {rlim_cur=1024, rlim_max=4096}) = 0
100 prlimit64(0, RLIMIT_NOFILE, {rlim_cur=4095, rlim_max=4096}, NULL) = 0
101 fcntl(0, F_GETFL <unfinished ...>
100 openat(AT_FDCWD, "/etc/localtime", O_RDONLY|O_CLOEXEC) = 3
101 <... fcntl resumed>)                = 0x2 (flags O_RDWR)
100 write(2, "go-treeshake: init done\n", 20) = 20
100 write(1, "hello\n", 6) = 6
`

func TestParseTrace(t *testing.T) {
	p := filepath.Join(t.TempDir(), "trace")
	os.WriteFile(p, []byte(sample), 0o644)
	got, err := parseTrace(p)
	if err != nil {
		t.Fatal(err)
	}
	want := "prlimit64 RLIMIT_NOFILE get|prlimit64 RLIMIT_NOFILE set|fcntl F_GETFL|openat /etc/localtime"
	if strings.Join(got, "|") != want {
		t.Fatalf("parseTrace = %q", strings.Join(got, "|"))
	}
	d := Diff(got, got[:1])
	if len(d) != 3 || !strings.HasPrefix(d[2], "prlimit64 RLIMIT_NOFILE set: original 1, stripped 0") {
		t.Fatalf("Diff = %q", d)
	}
}
