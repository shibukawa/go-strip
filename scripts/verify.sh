#!/bin/sh
# Builds every program in testdata/ with plain `go build` and with go-treeshake,
# runs both and compares their output. Usage: scripts/verify.sh [outdir]
set -e
root=$(cd "$(dirname "$0")/.." && pwd)
out=${1:-/tmp/go-treeshake-verify}
# Git Bash on Windows: use forward slashes (D:/a/_temp), which every tool accepts.
command -v cygpath > /dev/null && out=$(cygpath -m "$out")
mkdir -p "$out"
echo "# $(go version), $(uname -sr)"
# Portable across Linux, macOS and Windows (Git Bash): executables get the
# platform suffix, timeouts use perl (macOS has no timeout(1)).
exe=$(go env GOEXE)
run30() { perl -e 'alarm shift; exec { $ARGV[0] } @ARGV or die "exec: $!"' 30 "$@"; }
pct() { awk -v o="$1" -v s="$2" 'BEGIN { printf "%6.2f", 100*(s-o)/o }'; }
go build -o "$out/go-treeshake$exe" "$root/cmd/go-treeshake"
cd "$root/testdata"
status=0
# A cgo program (external linking) when there is a C compiler.
cgo=""
if [ "$(go env CGO_ENABLED)" = 1 ] && command -v "$(go env CC)" > /dev/null 2>&1; then
	cgo="cgodemo cgodemo:icf"
fi
for pv in $cgo hello linkname httpjson cli tlsdemo imagedemo fmtcases tmpl tmpldyn tmplfs tmplread rpcdemo rpcmiss icfdemo hello:fmt cli:fmt fmtcases:fmt cli:template tmpl:template tmpldyn:template tmplfs:template tmplread:template rpcdemo:reflect rpcmiss:reflect tmpldyn:reflect hello:runtime rpcdemo:runtime icfdemo:icf cli:icf httpjson:icf rpcdemo:icf cli:all rpcdemo:all hello:default cli:default rpcdemo:default tmpl:default icfdemo:default; do
	# Specializations are on by default: the plain variant turns them all
	# off (initializer removal only); the others enable one at a time.
	none="-no-fmt -no-template -no-reflect -no-runtime -no-icf"
	p=${pv%:*}; flags="$none"; tag=$p
	case $pv in
	*:fmt) flags="-fmt -no-template -no-reflect -no-runtime -no-icf"; tag="$p-fmt";;
	*:template) flags="-no-fmt -no-reflect -no-runtime -no-icf"; tag="$p-template";;
	*:reflect) flags="-no-fmt -no-template -no-runtime -no-icf"; tag="$p-reflect";;
	*:runtime) flags="-no-fmt -no-template -no-reflect -no-icf"; tag="$p-runtime";;
	*:icf) flags="-no-fmt -no-template -no-reflect -no-runtime"; tag="$p-icf";;
	*:all) flags="-fmt"; tag="$p-all";;
	*:default) flags=""; tag="$p-default";;
	esac
	go build -o "$out/$p.orig$exe" "./$p"
	"$out/go-treeshake$exe" build $flags -o "$out/$tag.strip$exe" -work "$out/work-$tag" -json "$out/$tag.json" "./$p" > "$out/$tag.log" 2>&1 || { echo "FAIL build $tag"; tail "$out/$tag.log"; status=1; continue; }
	args=""
	[ "$p" = cli ] && args="-name gopher -n 3"
	run30 "$out/$p.orig$exe" $args > "$out/$p.orig.out" 2>&1 || true
	run30 "$out/$tag.strip$exe" $args > "$out/$tag.strip.out" 2>&1 || true
	if diff "$out/$p.orig.out" "$out/$tag.strip.out" > "$out/$tag.diff"; then r=same; else r=DIFFERENT; status=1; fi
	o=$(wc -c < "$out/$p.orig$exe"); s=$(wc -c < "$out/$tag.strip$exe")
	printf "%-14s %10d -> %10d  %+8d (%s%%)  output %s\n" "$tag" "$o" "$s" $((s-o)) "$(pct "$o" "$s")" "$r"
done
exit $status
