#!/bin/sh
# Builds every program in testdata/ with plain `go build` and with go-treeshake,
# runs both and compares their output. Usage: scripts/verify.sh [outdir]
set -e
root=$(cd "$(dirname "$0")/.." && pwd)
out=${1:-/tmp/go-treeshake-verify}
mkdir -p "$out"
echo "# $(go version), $(uname -sr)"
go build -o "$out/go-treeshake" "$root/cmd/go-treeshake"
cd "$root/testdata"
status=0
for pv in hello httpjson cli tlsdemo imagedemo fmtcases tmpl tmpldyn rpcdemo rpcmiss hello:fmt cli:fmt fmtcases:fmt cli:template tmpl:template tmpldyn:template rpcdemo:reflect rpcmiss:reflect tmpldyn:reflect hello:runtime rpcdemo:runtime cli:all rpcdemo:all hello:default cli:default rpcdemo:default tmpl:default; do
	# Specializations are on by default: the plain variant turns them all
	# off (initializer removal only); the others enable one at a time.
	none="-no-fmt -no-template -no-reflect -no-runtime"
	p=${pv%:*}; flags="$none"; tag=$p
	case $pv in
	*:fmt) flags="-fmt -no-template -no-reflect -no-runtime"; tag="$p-fmt";;
	*:template) flags="-no-fmt -no-reflect -no-runtime"; tag="$p-template";;
	*:reflect) flags="-no-fmt -no-template -no-runtime"; tag="$p-reflect";;
	*:runtime) flags="-no-fmt -no-template -no-reflect"; tag="$p-runtime";;
	*:all) flags="-fmt"; tag="$p-all";;
	*:default) flags=""; tag="$p-default";;
	esac
	go build -o "$out/$p.orig" "./$p"
	"$out/go-treeshake" build $flags -o "$out/$tag.strip" -work "$out/work-$tag" -json "$out/$tag.json" "./$p" > "$out/$tag.log" 2>&1 || { echo "FAIL build $tag"; tail "$out/$tag.log"; status=1; continue; }
	args=""
	[ "$p" = cli ] && args="-name gopher -n 3"
	timeout 30 "$out/$p.orig" $args > "$out/$p.orig.out" 2>&1 || true
	timeout 30 "$out/$tag.strip" $args > "$out/$tag.strip.out" 2>&1 || true
	if diff "$out/$p.orig.out" "$out/$tag.strip.out" > "$out/$tag.diff"; then r=same; else r=DIFFERENT; status=1; fi
	o=$(wc -c < "$out/$p.orig"); s=$(wc -c < "$out/$tag.strip")
	printf "%-14s %10d -> %10d  %+8d (%6.2f%%)  output %s\n" "$tag" "$o" "$s" $((s-o)) "$(echo "100*($s-$o)/$o" | bc -l)" "$r"
done
exit $status
