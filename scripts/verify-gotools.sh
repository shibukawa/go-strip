#!/bin/bash
# The Go toolchain as a test case: builds cmd/compile, cmd/link, cmd/asm,
# cmd/gofmt, cmd/vet and cmd/go with go build and with go-treeshake, then
#
#  1. rebuilds std and cmd (go build -a) with a -toolexec wrapper that runs
#     the original and the go-treeshake build of compile, link and asm on the
#     same arguments and compares their outputs byte for byte;
#  2. compares the output of gofmt, go list and vet.
#
# Usage: scripts/verify-gotools.sh [outdir]
set -e
root=$(cd "$(dirname "$0")/.." && pwd)
out=${1:-/tmp/go-treeshake-verify-gotools}
command -v cygpath > /dev/null && out=$(cygpath -m "$out")
rm -rf "$out"
mkdir -p "$out"
echo "# $(go version), $(uname -sr)"
exe=$(go env GOEXE)
go build -o "$out/go-treeshake$exe" "$root/cmd/go-treeshake"
pct() { awk -v o="$1" -v s="$2" 'BEGIN { printf "%6.2f", 100*(s-o)/o }'; }
cd "$out"
for c in compile link asm gofmt vet go; do
	go build -o "$out/$c.orig$exe" "cmd/$c"
	"$out/go-treeshake$exe" build -o "$out/$c.shaken$exe" -work "$out/work-$c" "cmd/$c" > "$out/$c.log" 2>&1 || { echo "FAIL build $c"; tail "$out/$c.log"; exit 1; }
	rm -rf "$out/work-$c"
	o=$(wc -c < "$out/$c.orig$exe"); s=$(wc -c < "$out/$c.shaken$exe")
	printf "%-8s %10d -> %10d (%s%%)\n" "$c" "$o" "$s" "$(pct "$o" "$s")"
done

# 1. Every compile, link and asm run of a full rebuild of std and cmd.
cat > "$out/wrap.sh" << 'WRAP'
#!/bin/bash
tool=$1; shift
base=$(basename "$tool" .exe)
shaken=""
case "$base" in compile|link|asm) shaken="$GOTOOLS_DIR/$base.shaken$GOTOOLS_EXE";; esac
if [ -z "$shaken" ] || [ "$1" = "-V=full" ] || [ "$1" = "-V" ]; then exec "$tool" "$@"; fi
"$tool" "$@" || exit $?
args=(); o=""; next=0
for a in "$@"; do
	if [ $next = 1 ]; then o=$a; args+=("$a.shaken"); next=0; continue; fi
	[ "$a" = "-o" ] && next=1
	args+=("$a")
done
[ -z "$o" ] && exit 0
if ! "$shaken" "${args[@]}" > /dev/null 2>&1; then echo "FAILED $base $o" >> "$GOTOOLS_DIR/compare.txt"
elif cmp -s "$o" "$o.shaken"; then echo "same $base" >> "$GOTOOLS_DIR/compare.txt"
else echo "DIFFERENT $base $o" >> "$GOTOOLS_DIR/compare.txt"; fi
rm -f "$o.shaken"
WRAP
chmod +x "$out/wrap.sh"
GOTOOLS_DIR=$out GOTOOLS_EXE=$exe GOCACHE="$out/gocache" go build -a -toolexec "$out/wrap.sh" std cmd > "$out/rebuild.log" 2>&1 || { echo "FAIL rebuild"; tail "$out/rebuild.log"; exit 1; }
status=0
sort "$out/compare.txt" | awk '{print $1, $2}' | uniq -c
grep -v '^same' "$out/compare.txt" && status=1

# 2. gofmt, go list, vet.
same() { if cmp -s "$1" "$2"; then echo "$3: same"; else echo "$3: DIFFERENT"; status=1; fi; }
src=$(go env GOROOT)/src
(cd "$src" && "$out/gofmt.orig$exe" -l -s . > "$out/gofmt1.txt" 2>&1; "$out/gofmt.shaken$exe" -l -s . > "$out/gofmt2.txt" 2>&1) || true
same "$out/gofmt1.txt" "$out/gofmt2.txt" "gofmt -l -s GOROOT/src"
"$out/go.orig$exe" list -deps -json std > "$out/list1.txt" 2>&1 || true
"$out/go.shaken$exe" list -deps -json std > "$out/list2.txt" 2>&1 || true
same "$out/list1.txt" "$out/list2.txt" "go list -deps -json std"
mkdir -p "$out/vetcase"
printf 'module example.com/v\n\ngo 1.24\n' > "$out/vetcase/go.mod"
printf 'package main\n\nimport (\n\t"fmt"\n\t"sync"\n)\n\ntype T struct{ mu sync.Mutex }\n\nfunc byValue(t T) {}\n\nfunc main() {\n\tvar x int\n\tfmt.Printf("%%s\\n", x)\n\tvar t T\n\tbyValue(t)\n}\n' > "$out/vetcase/main.go"
# vet prints its findings in no fixed order: compare them sorted.
(cd "$out/vetcase" && go vet -vettool="$out/vet.orig$exe" . 2>&1 | sort > "$out/vet1.txt"; go vet -vettool="$out/vet.shaken$exe" . 2>&1 | sed 's/vet\.shaken/vet.orig/' | sort > "$out/vet2.txt") || true
same "$out/vet1.txt" "$out/vet2.txt" "go vet (with findings)"
exit $status
