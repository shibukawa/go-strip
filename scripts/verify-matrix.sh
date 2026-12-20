#!/bin/sh
# Runs the whole verification for one or more Go toolchains:
#
#   scripts/verify-matrix.sh go1.27.5 go1.28rc1
#
# Each version must be installed as $HOME/sdk/<version> (golang.org/dl:
# go install golang.org/dl/go1.28rc1@latest && go1.28rc1 download), or be
# "system" for the go on PATH. Results go to $OUT (default
# /tmp/go-treeshake-matrix/<version>); standard library sweep reports are written
# into test/stdsweep/report/<version>-<goos>_<goarch>/.
root=$(cd "$(dirname "$0")/.." && pwd)
base=${OUT:-/tmp/go-treeshake-matrix}
for v in "$@"; do
	if [ "$v" != system ]; then
		PATH="$HOME/sdk/$v/bin:$PATH"
	fi
	export PATH GOTOOLCHAIN=local
	ver=$(go env GOVERSION)
	out="$base/$ver"
	mkdir -p "$out"
	echo "== $ver ($(go env GOOS)/$(go env GOARCH), $(uname -sr))"
	cd "$root"

	echo "-- unit tests"
	go test ./... > "$out/unit.txt" 2>&1 && echo "ok" || { echo "FAIL (see $out/unit.txt)"; grep -v "^ok\|no test files" "$out/unit.txt" | head; }

	echo "-- regression (scripts/verify.sh)"
	scripts/verify.sh "$out/verify" > "$out/verify.txt" 2>&1; echo "exit $?"
	rm -rf "$out"/verify/work-*

	echo "-- standard library sweep"
	GOTREESHAKE_STD_SWEEP=1 GOTREESHAKE_STD_SWEEP_JOBS=5 go test ./test/stdsweep -run TestStdBlankImports -timeout 3h -v > "$out/sweep-default.txt" 2>&1; echo "default: exit $?"
	GOTREESHAKE_STD_SWEEP=1 GOTREESHAKE_STD_SWEEP_JOBS=5 GOTREESHAKE_STD_SWEEP_FLAGS="-fips-inits" go test ./test/stdsweep -run TestStdBlankImports -timeout 3h -v > "$out/sweep-fips.txt" 2>&1; echo "fips-inits: exit $?"

	echo "-- cross builds (default options)"
	GOTREESHAKE_FLAGS="" scripts/cross.sh "$out/cross" > "$out/cross.txt" 2>&1; echo "exit $?"
	rm -rf "$out"/cross/work-* "$out"/cross/*.orig "$out"/cross/*.strip

	echo "-- release settings (-ldflags=\"-s -w\", default options)"
	go build -o "$out/go-treeshake" ./cmd/go-treeshake
	tmp=$(mktemp -d)
	mkdir -p "$tmp/nethttp"
	printf 'module bi\ngo 1.26\n' > "$tmp/nethttp/go.mod"
	printf 'package main\n\nimport _ "net/http"\n\nfunc main() { print("hello") }\n' > "$tmp/nethttp/main.go"
	{
		for p in hello cli httpjson rpcdemo nethttp; do
			if [ $p = nethttp ]; then dir="$tmp/nethttp"; pkg=.; else dir="$root/testdata"; pkg=./$p; fi
			(cd "$dir" && go build -o "$tmp/$p.o" -ldflags "-s -w" $pkg && "$out/go-treeshake" build -o "$tmp/$p.s" -work "$tmp/w" -ldflags "-s -w" $pkg > /dev/null 2>&1)
			rm -rf "$tmp/w"
			o=$(wc -c < "$tmp/$p.o"); s=$(wc -c < "$tmp/$p.s")
			printf "%-10s %10d -> %10d (%6.2f%%)\n" $p "$o" "$s" "$(echo "100*($s-$o)/$o" | bc -l)"
		done
	} > "$out/release.txt" 2>&1
	rm -rf "$tmp"
	cat "$out/release.txt"

	echo "-- third-party modules (scripts/verify-deps.sh)"
	scripts/verify-deps.sh "$out/deps" > "$out/deps.txt" 2>&1; echo "exit $?"
	rm -rf "$out"/deps/work-*
	cat "$out/deps.txt"

	echo "-- go-treeshake on itself (scripts/verify-self.sh)"
	scripts/verify-self.sh "$out/self" > "$out/self.txt" 2>&1; echo "exit $?"
	rm -rf "$out"/self/test "$out"/self/self-work "$out"/self/w1 "$out"/self/w2
	cat "$out/self.txt"
done
