# Verification and results

[日本語](verification.ja.md) | [README](../README.md)

go-treeshake must make binaries smaller without changing what they do. This page lists how that is
checked and the results for each Go version. The scripts and tests are part of the repository.

| check | where | what |
|---|---|---|
| unit tests | `go test ./...` | analyses, rewriting, file formats, CLI, concurrent first use of the linker cache |
| regression | `scripts/verify.sh` | builds each program in `testdata/` with `go build` and with go-treeshake (27 option combinations), runs both and compares the output |
| cross builds | `scripts/cross.sh` | windows, darwin, js/wasm, wasip1: sizes; wasm builds are run under Node.js and their output compared |
| standard library sweep | `test/stdsweep` | a blank import of every standard library package: size and behavior |
| validation with tests | `go-treeshake test`, `testdata/apptests` | production removals applied to test binaries, reflection tracing, start-up system call comparison |
| all of the above per Go version | `scripts/verify-matrix.sh` | |

## Environment

| | |
|---|---|
| Go | **go1.27.5** and **go1.28rc1** (linux/amd64 toolchains from go.dev/dl, `GOTOOLCHAIN=local`); development used go1.27.1 |
| OS | Ubuntu 26.10, Linux 7.3.0-15-generic, x86_64 (AMD Ryzen AI 9 365, 20 threads) |
| WebAssembly runner | Node.js v24.19.0 (`wasm_exec_node.js` for js/wasm, `node:wasi` for wasip1) |
| System call tracing | strace 7.0 |
| go-treeshake | built with the same Go version as the toolchain under test |

Everything is reproduced with `scripts/verify-matrix.sh go1.27.5 go1.28rc1` (toolchains installed with
`go install golang.org/dl/<version>@latest && <version> download`). The standard library sweep, the
cross builds and the release-settings measurement were run with the same code just before the
project was renamed from go-strip to go-treeshake; the regression tests and the unit tests were run
again after the rename, with identical results.

## Summary

| | Go 1.27.5 | Go 1.28rc1 |
|---|---|---|
| unit tests | all pass | all pass |
| regression (`scripts/verify.sh`) | 27 / 27 identical output | 27 / 27 identical output |
| standard library sweep | 179 / 179 identical behavior | 183 / 183 identical behavior |
| wasm runs (js/wasm, wasip1) | 10 / 10 identical output | 10 / 10 identical output |
| `go-treeshake test` on `testdata/apptests` | no regression | no regression |
| `go-treeshake test` on go-treeshake itself | 12 packages, no regression, no system call difference | 12 packages, no regression, no system call difference |

## Release settings (`-ldflags="-s -w"`, default options)

The numbers in the README. Both builds use `-ldflags="-s -w"`; go-treeshake runs with its defaults.
All binaries behave identically to the originals.

| program | Go 1.27.5: `go build` → `go-treeshake build` | Go 1.28rc1: `go build` → `go-treeshake build` |
|---|---:|---:|
| hello (`testdata/hello`) | 1,515,680 → 1,183,904 (-21.9%) | 1,470,624 → 1,204,384 (-18.1%) |
| cli (`testdata/cli`) | 3,285,152 → 2,433,184 (-25.9%) | 3,231,904 → 2,367,648 (-26.7%) |
| `import _ "net/http"` + `print("hello")` | 3,612,935 → 1,810,695 (-49.9%) | 3,551,519 → 1,855,775 (-47.8%) |
| rpcdemo (`testdata/rpcdemo`) | 6,070,535 → 3,109,127 (-48.8%) | 5,992,735 → 3,100,959 (-48.2%) |
| httpjson (`testdata/httpjson`) | 7,213,319 → 7,012,615 (-2.8%) | 7,209,247 → 7,016,735 (-2.7%) |

With `-fips-inits` as well, `import _ "net/http"` becomes 1,392,903 bytes on Go 1.27.1 (-61.3%; not
re-measured on the newer versions).

Go 1.28rc1 removes a little less from hello: its runtime is about 16 KB larger after go-treeshake
(new code such as `releaseWaitingG`, `unpinObjects`, `sweepDebt`, `captureMProfMetrics` and the `xRegs`
functions) and its original hello is already smaller, because there is less to remove around fmt. This
is a toolchain difference, not a change in go-treeshake's decisions.

## Regression tests

`scripts/verify.sh` (no `-s -w`). Every case produced output identical to the original build. A case
enables only the transformations named; "default" means no options; "removal only" disables all
specializations.

| case | Go 1.27.5 | | Go 1.28rc1 | |
|---|---:|---:|---:|---:|
| **hello, default** | 2,346,636 → 1,856,374 | -20.89% | 2,325,216 → 1,926,365 | -17.15% |
| **cli, default** (fmt skipped automatically) | 4,919,821 → 3,646,868 | -25.87% | 4,919,369 → 3,623,212 | -26.35% |
| **rpcdemo, default** | 8,927,805 → 4,597,558 | -48.50% | 8,923,062 → 4,664,641 | -47.72% |
| **tmpl, default** | 6,411,457 → 5,197,921 | -18.93% | 6,319,467 → 4,918,911 | -22.16% |
| hello, removal only | 2,346,636 → 2,306,994 | -1.69% | 2,325,216 → 2,281,667 | -1.87% |
| httpjson (net/http server + client, JSON), removal only | 10,612,337 → 10,458,089 | -1.45% | 10,727,774 → 10,574,825 | -1.43% |
| cli (flag, regexp, text/template, time, unicode), removal only | 4,919,821 → 4,647,399 | -5.54% | 4,919,369 → 4,689,495 | -4.67% |
| tlsdemo (x509 generation, TLS handshake), removal only | 7,715,898 → 7,662,430 | -0.69% | 7,721,520 → 7,667,545 | -0.70% |
| imagedemo (png/gif/jpeg registration and decoding), removal only | 3,044,532 → 3,001,641 | -1.41% | 2,999,888 → 2,951,474 | -1.61% |
| fmtcases (75 lines of fmt edge cases), removal only | 2,394,593 → 2,352,188 | -1.77% | 2,374,301 → 2,330,493 | -1.85% |
| tmpl (methods called from templates, html/template, embed, ParseFS, Delims), removal only | 6,411,457 → 6,237,170 | -2.72% | 6,319,467 → 6,142,738 | -2.80% |
| tmpldyn (template known only at run time), removal only | 4,350,550 → 4,078,240 | -6.26% | 4,324,795 → 4,088,097 | -5.47% |
| rpcdemo (net/rpc server and client), removal only | 8,927,805 → 5,835,292 | -34.64% | 8,923,062 → 5,857,182 | -34.36% |
| rpcmiss (service registered through `reflect.Value.Set`), removal only | 8,917,065 → 5,813,293 | -34.81% | 8,916,434 → 5,835,303 | -34.56% |
| hello, fmt | 2,346,636 → 2,021,728 | -13.85% | 2,325,216 → 2,093,534 | -9.96% |
| cli, fmt (forced) | 4,919,821 → 4,649,255 | -5.50% | 4,919,369 → 4,691,263 | -4.64% |
| fmtcases, fmt | 2,394,593 → 2,341,169 | -2.23% | 2,374,301 → 2,319,714 | -2.30% |
| cli, template | 4,919,821 → 3,802,929 | -22.70% | 4,919,369 → 3,776,585 | -23.23% |
| tmpl, template | 6,411,457 → 5,352,494 | -16.52% | 6,319,467 → 5,070,708 | -19.76% |
| tmpldyn, template (refused, with the reason) | 4,350,550 → 4,078,240 | -6.26% | 4,324,795 → 4,088,097 | -5.47% |
| rpcdemo, reflect | 8,927,805 → 4,753,246 | -46.76% | 8,923,062 → 4,817,625 | -46.01% |
| rpcmiss, reflect (conservative allowlist) | 8,917,065 → 5,140,098 | -42.36% | 8,916,434 → 5,227,282 | -41.37% |
| tmpldyn, reflect | 4,350,550 → 3,657,117 | -15.94% | 4,324,795 → 3,723,016 | -13.91% |
| hello, runtime | 2,346,636 → 2,149,109 | -8.42% | 2,325,216 → 2,132,270 | -8.30% |
| rpcdemo, runtime | 8,927,805 → 5,679,236 | -36.39% | 8,923,062 → 5,703,278 | -36.08% |
| cli, all (fmt forced) | 4,919,821 → 3,648,484 | -25.84% | 4,919,369 → 3,629,220 | -26.23% |
| rpcdemo, all (fmt forced) | 8,927,805 → 4,598,190 | -48.50% | 8,923,062 → 4,665,449 | -47.71% |

## Cross builds

`scripts/cross.sh` with default options (`GOTREESHAKE_FLAGS=""`). ✓ = the wasm build was run under
Node.js and its output is identical to the original. PE and Mach-O binaries cannot be run in this
environment; their sizes were checked.

Go 1.27.5:

| target | hello | cli | imagedemo | httpjson | tlsdemo |
|---|---:|---:|---:|---:|---:|
| linux/amd64 | -20.9% | -25.9% | -6.6% | -2.9% | -2.7% |
| windows/amd64 | -21.3% | -24.7% | -8.8% | -2.6% | -2.5% |
| darwin/arm64 | -18.9% | -23.8% | -6.1% | -2.8% | -2.6% |
| js/wasm | -21.2% ✓ | -26.4% ✓ | -4.9% ✓ | -2.6% ✓ | -2.1% ✓ |
| wasip1/wasm | -21.5% ✓ | -25.7% ✓ | -4.8% ✓ | -2.6% ✓ | -2.1% ✓ |

Go 1.28rc1:

| target | hello | cli | imagedemo | httpjson | tlsdemo |
|---|---:|---:|---:|---:|---:|
| linux/amd64 | -17.1% | -26.4% | -6.6% | -2.8% | -2.6% |
| windows/amd64 | -16.8% | -24.5% | -7.2% | -2.4% | -2.1% |
| darwin/arm64 | -16.7% | -24.7% | -5.7% | -2.8% | -2.4% |
| js/wasm | -17.2% ✓ | -26.6% ✓ | -5.0% ✓ | -2.6% ✓ | -2.1% ✓ |
| wasip1/wasm | -17.5% ✓ | -26.0% ✓ | -4.9% ✓ | -2.6% ✓ | -2.1% ✓ |

Start-up cost goes down too (`go-treeshake inittrace`; measured on Go 1.27.1): cli performs 128
instead of 166 allocations during initialization (21.7 KB instead of 23.2 KB), httpjson 258 instead of
315 (35.0 KB instead of 38.6 KB).

## Standard library blank-import sweep

For each importable standard library package (`go list std` without internal, vendor and cmd), a
program with only `import _ "pkg"` and `func main() { print("hello") }` is built with `go build` and
with go-treeshake; both are run and must produce the same output and exit status (`test/stdsweep`).

```
GOTREESHAKE_STD_SWEEP=1 go test ./test/stdsweep -timeout 2h -v                       # default options
GOTREESHAKE_STD_SWEEP=1 GOTREESHAKE_STD_SWEEP_FLAGS="-fips-inits" go test ./test/stdsweep -timeout 2h -v
```

Full reports: `test/stdsweep/report/<go version>-linux_amd64/<options>/stdsweep.md`. *Overhead* is what
the import adds to the empty program; *remaining* is what it still adds to the empty program built
through go-treeshake with the same options, so that only the cost of the import is compared.

| Go | options | measured | identical behavior | empty program (original → go-treeshake) | total overhead | suppressed | suppressed without go/types family |
|---|---|---:|---:|---:|---:|---:|---:|
| Go 1.27.5 | default | 179 | 179 | 1,896,039 → 1,735,261 | 99.8 MB → 32.5 MB | **67.4%** | 68.8% |
| Go 1.27.5 | `-fips-inits` | 179 | 179 | 1,896,039 → 1,735,261 | 99.8 MB → 23.7 MB | **76.3%** | 77.9% |
| Go 1.28rc1 | default | 183 | 183 | 1,958,327 → 1,795,534 | 98.0 MB → 38.8 MB | **60.3%** | 66.3% |
| Go 1.28rc1 | `-fips-inits` | 183 | 183 | 1,958,327 → 1,795,526 | 98.0 MB → 29.8 MB | **69.6%** | 76.7% |

`time/tzdata` is not measured: a blank import of it alone fails to link (a Go limitation). Go 1.28rc1
adds four packages (`go/analysis`, `go/types/exportdata`, `simd`, `simd/archsimd`).

The overall rate is lower on Go 1.28rc1 mainly because go/types grew a lot (its overhead went from
1.16 MB to 2.40 MB) and go-treeshake keeps most of it: the `func init` that builds `Universe` is kept,
a known limitation. Without the go/types family (`go/types*`, `go/importer`, `go/analysis`) the two
versions are close (68.8% / 66.3%, and 77.9% / 76.7% with `-fips-inits`); the remaining difference is
the larger runtime.

Selected packages (original → go-treeshake, share of the overhead removed):

| package | Go 1.27.5 default | Go 1.27.5 `-fips-inits` | Go 1.28rc1 default | Go 1.28rc1 `-fips-inits` |
|---|---:|---:|---:|---:|
| net/http | 5.38 → 2.74 MB (71%) | 5.38 → 2.16 MB (88%) | 5.36 → 2.85 MB (69%) | 5.36 → 2.29 MB (85%) |
| expvar | 7.00 → 2.74 MB (80%) | 7.00 → 2.16 MB (92%) | 6.64 → 2.85 MB (78%) | 6.64 → 2.29 MB (89%) |
| net/http/pprof | 6.97 → 2.73 MB (80%) | 6.97 → 2.15 MB (92%) | 6.97 → 2.85 MB (79%) | 6.97 → 2.29 MB (90%) |
| net/rpc | 6.56 → 3.56 MB (61%) | 6.56 → 2.98 MB (73%) | 6.50 → 3.61 MB (60%) | 6.50 → 3.05 MB (72%) |
| crypto/tls | 4.12 → 2.73 MB (55%) | 4.12 → 2.30 MB (75%) | 3.93 → 2.84 MB (47%) | 3.93 → 2.29 MB (75%) |
| crypto/x509 | 3.74 → 2.62 MB (52%) | 3.74 → 2.25 MB (72%) | 3.59 → 2.78 MB (40%) | 3.59 → 2.22 MB (74%) |
| html/template | 3.44 → 1.76 MB (98%) | 3.44 → 1.76 MB (98%) | 3.39 → 1.83 MB (98%) | 3.39 → 1.83 MB (98%) |
| go/types | 3.05 → 2.73 MB (14%) | 3.05 → 2.73 MB (15%) | 4.36 → 4.07 MB (5%) | 4.36 → 4.07 MB (5%) |
| go/importer | 3.74 → 3.05 MB (28%) | 3.74 → 3.04 MB (29%) | 4.90 → 4.28 MB (16%) | 4.90 → 4.27 MB (16%) |

Problems found and fixed while building the sweep (on Go 1.27.1):

* **Variables that are not in the binary at all.** For `var DefaultTransport = &Transport{...}` the
  compiler emits static data plus init code storing some fields. Nothing references the variable, so it
  does not appear in the linker graph, but its init code and everything reachable from the static data
  (proxy functions, ...) stayed. Package variables absent from the graph are now treated as unused: the
  net/http blank import went from 5.36 MB to 2.95 MB.
* **FIPS module symbol kinds.** Since Go 1.24, `crypto/internal/fips140/...` uses separate kinds
  (`STEXTFIPS`, `SNOPTRDATAFIPS`). They were not recognized as init functions and variables, so FIPS
  init functions counted as roots and kept things alive. The FIPS module's own initializers (self-test
  registrations) are still left alone unless `-fips-inits` is given.
* **Inferred unexported types.** `var le = binary.LittleEndian` has an unexported type of another package
  and could not be rewritten. go-treeshake now adds `type Gotreeshake_littleEndian = littleEndian` next to
  the type. Units that cannot be rewritten are reverted instead of being proposed again.
* **Knowledge added:** lazy time zone loading (`time.Date` reading `/etc/localtime`) is not observable;
  `Error`/`String` called through interfaces by fmt are side-effect free by convention; calls of function
  values captured by closures are resolved where the closure is created (`http.HandleFunc` →
  `ServeMux.register` became analyzable; expvar went from 6.98 MB to 2.88 MB).
* **Never worse.** For packages with almost nothing to remove, section alignment sometimes made the
  result a few dozen bytes larger. go-treeshake now writes the original build in that case.

## Validation with tests and run-time observation (`go-treeshake test`)

```
go-treeshake plan ./cmd/app                                 # write the decisions to the plan
go-treeshake test -main ./cmd/app -plan go-treeshake.yaml ./... # validate and write the results back
```

1. **Tests with production removals.** The removals decided for `-main` are applied to the test binary
   of each package (`go test -c`). Test binaries reach more than the program (test code reads variables
   the program does not use), so the linker post-check is run on the test binary as well and removals
   still referenced there are dropped for that test binary only. The original and the stripped test
   binaries are both run; tests that pass originally but fail with go-treeshake are regressions. The
   template specialization, the reflection allowlist and runtime pruning are specific to the program and
   are not applied to test binaries.
2. **Reflection tracing.** The test binaries built by go-treeshake record the receiver types of `Method`
   and `MethodByName` lookups. Types not in the program's allowlist are added to `reflect_extra_types`.
3. **Start-up comparison** (Linux, with `strace`). The original and the go-treeshake program are started
   with a marker at the end of initialization (written to stderr only when `GOTREESHAKE_INIT_MARK=1`), and
   the system calls before `main` are compared. Calls caused by memory management and scheduling (mmap,
   futex, `prctl(PR_SET_VMA)`, ...) are ignored; differences in state-changing calls (`write`,
   `prlimit64 ... set`, `socket`, ...) are highlighted.
4. **Verifying `may panic` warnings.** A deterministic initializer (no environment, arguments, files,
   clock or randomness) cannot panic if the original program got through initialization once. Such plan
   entries get `verified:`.

Results for `testdata/apptests`:

| | Go 1.27.5 | Go 1.28rc1 |
|---|---|---|
| test regressions | none | none |
| production removals applied to the test binary / dropped because the test code needs them | 864 / 662 | 887 / 653 |
| reflection types missing from the allowlist (found by tracing, added to the plan) | `calc.Echo` (registered with net/rpc only by a test) | `calc.Echo` |
| system calls differing during initialization | `fcntl F_GETFL` 3 → 2 (the unused `os.Stdin` is no longer created; read-only) | same |
| `may panic` warnings verified | 10 | 9 |

Run on go-treeshake itself (`-main ./cmd/go-treeshake ./...`): all tests of its 12 packages pass with
both versions, with no difference in system calls during initialization.

One real problem was found this way (on Go 1.27.1). gob advances a counter (`nextId`) inside
`var tReserved1 = bootstrapType(...)`. In the program gob was unused and both could go. In the test binary
`nextId` was used but nothing referenced `tReserved1`, so the post-check, which looked only at the
variables an initializer names, missed it and gob's init panicked. The post-check now requires **every
unused variable an initializer writes** (counters and registries of other packages included) to be gone
from the binary, for programs as well as test binaries.

Found while verifying Go 1.28rc1: the standard library of Go 1.28 uses new syntax (`f(x, {})`) that the
`go/parser` of an older Go cannot read. go-treeshake parses the standard library with the `go/parser`
and `go/types` it was built with, so it must be built with a Go at least as new as the toolchain; it now
checks this at start and explains how to reinstall.

Also found while renaming: when several go-treeshake processes built the patched linker at the same
time into an empty cache, one could fail (`rename .../link.tmp: no such file or directory`). Each
process now builds in its own directory and installs the result atomically (covered by a unit test).

Caveats:

* Tests only cover the paths they run. They are used to validate decisions, never as the reason to
  remove something.
* The go command refuses overlays of files in the module cache (`GOMODCACHE`), so third-party
  dependencies cannot be rewritten; vendored dependencies can.
