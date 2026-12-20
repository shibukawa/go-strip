#!/bin/sh
# go-treeshake on itself (it depends on golang.org/x/tools, x/mod, x/arch and
# gopkg.in/yaml.v3 from the module cache):
#
#  1. `go-treeshake test`: the removals decided for the command are applied to
#     the test binary of every package, and the tests are run.
#  2. go-treeshake built with go-treeshake must write the same plan as the
#     normal build, and record the same module information.
#
# Usage: scripts/verify-self.sh [outdir]
set -e
root=$(cd "$(dirname "$0")/.." && pwd)
out=${1:-/tmp/go-treeshake-verify-self}
# Git Bash on Windows: use forward slashes (D:/a/_temp), which every tool accepts.
command -v cygpath > /dev/null && out=$(cygpath -m "$out")
rm -rf "$out"
mkdir -p "$out"
echo "# $(go version), $(uname -sr)"
exe=$(go env GOEXE)
cd "$root"
go build -o "$out/go-treeshake$exe" ./cmd/go-treeshake
status=0

echo "-- go-treeshake test on go-treeshake"
"$out/go-treeshake$exe" test -main ./cmd/go-treeshake -work "$out/test" ./... > "$out/test.txt" 2>&1 || status=1
sed -n '/^tests:/,$p' "$out/test.txt"

echo "-- go-treeshake built with go-treeshake"
"$out/go-treeshake$exe" build -o "$out/self$exe" -work "$out/self-work" ./cmd/go-treeshake > "$out/self.log" 2>&1 || { tail "$out/self.log"; exit 1; }
tail -1 "$out/self.log"
go version -m "$out/go-treeshake$exe" | sed 1d > "$out/orig.mod"
go version -m "$out/self$exe" | sed 1d > "$out/self.mod"
if diff "$out/orig.mod" "$out/self.mod"; then echo "module information: same"; else echo "module information: DIFFERENT"; status=1; fi
cd "$root/testdata"
"$out/go-treeshake$exe" plan -plan "$out/plan-orig.yaml" -work "$out/w1" ./cli > /dev/null 2>&1
"$out/self$exe" plan -plan "$out/plan-self.yaml" -work "$out/w2" ./cli > /dev/null 2>&1 || { echo "self-built go-treeshake failed"; status=1; }
if diff "$out/plan-orig.yaml" "$out/plan-self.yaml" > "$out/plan.diff"; then echo "plan for testdata/cli: same"; else echo "plan for testdata/cli: DIFFERENT"; head "$out/plan.diff"; status=1; fi
exit $status
