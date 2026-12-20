#!/bin/sh
# Cross-builds testdata programs for several targets with and without
# go-treeshake, reports sizes, and runs the wasm builds under Node.js.
# Usage: [GOTREESHAKE_FLAGS="..."] scripts/cross.sh [outdir]
# GOTREESHAKE_FLAGS defaults to initializer removal only (the setting of the
# table in docs/verification.md); set it to "" for go-treeshake's defaults.
root=$(cd "$(dirname "$0")/.." && pwd)
out=${1:-/tmp/go-treeshake-cross}
mkdir -p "$out"
echo "# $(go version), $(uname -sr)"
go build -o "$out/go-treeshake" "$root/cmd/go-treeshake" || exit 1
goroot=$(go env GOROOT)
flags=${GOTREESHAKE_FLAGS--no-fmt -no-template -no-reflect -no-runtime}
cd "$root/testdata"
for target in linux/amd64 windows/amd64 darwin/arm64 js/wasm wasip1/wasm; do
	os=${target%/*}; arch=${target#*/}
	for p in hello cli imagedemo httpjson tlsdemo; do
		tag="$p.$os-$arch"
		GOOS=$os GOARCH=$arch go build -o "$out/$tag.orig" "./$p" || continue
		GOOS=$os GOARCH=$arch "$out/go-treeshake" build $flags -o "$out/$tag.strip" -work "$out/work-$tag" "./$p" > "$out/$tag.log" 2>&1 || { echo "FAIL $tag"; tail -5 "$out/$tag.log"; continue; }
		o=$(wc -c < "$out/$tag.orig"); s=$(wc -c < "$out/$tag.strip")
		run=""
		args=""; [ "$p" = cli ] && args="-name gopher -n 3"
		case $target in
		js/wasm)
			for v in orig strip; do timeout 60 node "$goroot/lib/wasm/wasm_exec_node.js" "$out/$tag.$v" $args > "$out/$tag.$v.out" 2>&1; done
			cmp -s "$out/$tag.orig.out" "$out/$tag.strip.out" && run="run: same" || run="run: DIFFERENT";;
		wasip1/wasm)
			for v in orig strip; do timeout 60 node --no-warnings "$root/scripts/wasi_run.mjs" "$out/$tag.$v" $args > "$out/$tag.$v.out" 2>&1; done
			cmp -s "$out/$tag.orig.out" "$out/$tag.strip.out" && run="run: same" || run="run: DIFFERENT";;
		esac
		printf "%-14s %-10s %10d -> %10d %+8d (%6.2f%%) %s\n" "$target" "$p" "$o" "$s" $((s-o)) "$(echo "100*($s-$o)/$o" | bc -l)" "$run"
	done
done
