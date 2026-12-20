#!/bin/sh
# Third-party modules from the module cache: builds each program in
# testdata/thirdparty with go build, with go-treeshake -no-deps (module cache
# untouched) and with go-treeshake (modules rewritten from copies), runs them
# and compares output and the embedded module information (go version -m).
# Usage: scripts/verify-deps.sh [outdir]
set -e
root=$(cd "$(dirname "$0")/.." && pwd)
out=${1:-/tmp/go-treeshake-verify-deps}
# Git Bash on Windows: use forward slashes (D:/a/_temp), which every tool accepts.
command -v cygpath > /dev/null && out=$(cygpath -m "$out")
mkdir -p "$out"
echo "# $(go version), $(uname -sr)"
exe=$(go env GOEXE)
run30() { perl -e 'alarm shift; exec { $ARGV[0] } @ARGV or die "exec: $!"' 30 "$@"; }
pct() { awk -v o="$1" -v s="$2" 'BEGIN { printf "%6.2f", 100*(s-o)/o }'; }
go build -o "$out/go-treeshake$exe" "$root/cmd/go-treeshake"
cd "$root/testdata/thirdparty"
status=0
printf "%-10s %10s %20s %20s  %s\n" program original "-no-deps" default result
for p in cobra logrus prom xtext grpcblank; do
	go build -o "$out/$p.orig$exe" "./$p"
	for v in nodeps deps; do
		flags=""
		[ $v = nodeps ] && flags="-no-deps"
		"$out/go-treeshake$exe" build $flags -o "$out/$p.$v$exe" -work "$out/work-$p-$v" "./$p" > "$out/$p.$v.log" 2>&1 || { echo "FAIL build $p $v"; tail "$out/$p.$v.log"; status=1; continue 2; }
		rm -rf "$out/work-$p-$v"
	done
	r=same
	run30 "$out/$p.orig$exe" > "$out/$p.orig.out" 2>&1 || true
	for v in nodeps deps; do
		run30 "$out/$p.$v$exe" > "$out/$p.$v.out" 2>&1 || true
		diff "$out/$p.orig.out" "$out/$p.$v.out" > "$out/$p.$v.diff" || { r="output DIFFERENT ($v)"; status=1; }
	done
	# Module information must be what go.mod says, not the copies.
	go version -m "$out/$p.orig$exe" | sed 1d > "$out/$p.orig.mod"
	go version -m "$out/$p.deps$exe" | sed 1d > "$out/$p.deps.mod"
	diff "$out/$p.orig.mod" "$out/$p.deps.mod" > "$out/$p.mod.diff" || { r="$r, build info DIFFERENT"; status=1; }
	if grep -q "go-treeshake/mods" "$out/$p.deps$exe"; then r="$r, copy paths in binary"; status=1; fi
	o=$(wc -c < "$out/$p.orig$exe"); n=$(wc -c < "$out/$p.nodeps$exe"); s=$(wc -c < "$out/$p.deps$exe")
	printf "%-10s %10d %10d (%s%%) %10d (%s%%)  %s\n" $p "$o" "$n" "$(pct "$o" "$n")" "$s" "$(pct "$o" "$s")" "$r"
done
exit $status
