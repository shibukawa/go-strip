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
| third-party modules | `scripts/verify-deps.sh`, `testdata/thirdparty` | cobra, logrus, prometheus, x/text, grpc from the module cache: size, output, module information |
| the Go toolchain | `scripts/verify-gotools.sh` | cmd/compile, link, asm, gofmt, vet, go built with go-treeshake; std and cmd rebuilt with both and every output compared byte for byte |
| go-treeshake on itself | `scripts/verify-self.sh` | `go-treeshake test` on its own packages; a go-treeshake built with go-treeshake writes the same plan |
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
`go install golang.org/dl/<version>@latest && <version> download`). The CI workflow
(`.github/workflows/verify.yml`) runs the unit tests, the regression tests, the third-party module check
and the self check on Linux, Windows and macOS.

## Summary

| | Go 1.27.5 | Go 1.28rc1 |
|---|---|---|
| unit tests | all pass | all pass |
| regression (`scripts/verify.sh`) | 27 / 27 identical output | 27 / 27 identical output |
| standard library sweep | 179 / 179 identical behavior | 183 / 183 identical behavior |
| wasm runs (js/wasm, wasip1) | 10 / 10 identical output | 10 / 10 identical output |
| Windows and macOS (CI, Go 1.27.5) | all checks pass | |
| `go-treeshake test` on `testdata/apptests` | no regression | no regression |
| third-party modules (`scripts/verify-deps.sh`) | 5 / 5 identical output and module information | 5 / 5 identical output and module information |
| `go-treeshake test` on go-treeshake itself | 13 packages, no regression, no system call difference | 13 packages, no regression, no system call difference |
| go-treeshake built with go-treeshake | same plan, same module information | same plan, same module information |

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
| **rpcdemo, default** | 8,927,805 → 4,596,981 | -48.51% | 8,923,062 → 4,664,224 | -47.73% |
| **tmpl, default** | 6,411,457 → 5,197,921 | -18.93% | 6,319,467 → 4,918,911 | -22.16% |
| hello, removal only | 2,346,636 → 2,306,994 | -1.69% | 2,325,216 → 2,281,667 | -1.87% |
| httpjson (net/http server + client, JSON), removal only | 10,612,337 → 10,458,089 | -1.45% | 10,727,774 → 10,574,825 | -1.43% |
| cli (flag, regexp, text/template, time, unicode), removal only | 4,919,821 → 4,647,399 | -5.54% | 4,919,369 → 4,689,495 | -4.67% |
| tlsdemo (x509 generation, TLS handshake), removal only | 7,715,898 → 7,662,430 | -0.69% | 7,721,520 → 7,667,545 | -0.70% |
| imagedemo (png/gif/jpeg registration and decoding), removal only | 3,044,532 → 3,001,641 | -1.41% | 2,999,888 → 2,951,474 | -1.61% |
| fmtcases (75 lines of fmt edge cases), removal only | 2,394,593 → 2,352,188 | -1.77% | 2,374,301 → 2,330,493 | -1.85% |
| tmpl (methods called from templates, html/template, embed, ParseFS, Delims), removal only | 6,411,457 → 6,237,170 | -2.72% | 6,319,467 → 6,142,738 | -2.80% |
| tmpldyn (template known only at run time), removal only | 4,350,550 → 4,078,240 | -6.26% | 4,324,795 → 4,088,097 | -5.47% |
| rpcdemo (net/rpc server and client), removal only | 8,927,805 → 5,834,787 | -34.64% | 8,923,062 → 5,857,349 | -34.36% |
| rpcmiss (service registered through `reflect.Value.Set`), removal only | 8,917,065 → 5,812,596 | -34.81% | 8,916,434 → 5,834,846 | -34.56% |
| hello, fmt | 2,346,636 → 2,021,728 | -13.85% | 2,325,216 → 2,093,534 | -9.96% |
| cli, fmt (forced) | 4,919,821 → 4,649,255 | -5.50% | 4,919,369 → 4,691,263 | -4.64% |
| fmtcases, fmt | 2,394,593 → 2,341,169 | -2.23% | 2,374,301 → 2,319,714 | -2.30% |
| cli, template | 4,919,821 → 3,802,929 | -22.70% | 4,919,369 → 3,776,585 | -23.23% |
| tmpl, template | 6,411,457 → 5,352,494 | -16.52% | 6,319,467 → 5,070,708 | -19.76% |
| tmpldyn, template (refused, with the reason) | 4,350,550 → 4,078,240 | -6.26% | 4,324,795 → 4,088,097 | -5.47% |
| rpcdemo, reflect | 8,927,805 → 4,752,853 | -46.76% | 8,923,062 → 4,817,208 | -46.01% |
| rpcmiss, reflect (conservative allowlist) | 8,917,065 → 5,139,833 | -42.36% | 8,916,434 → 5,227,233 | -41.38% |
| tmpldyn, reflect | 4,350,550 → 3,657,117 | -15.94% | 4,324,795 → 3,723,016 | -13.91% |
| hello, runtime | 2,346,636 → 2,149,109 | -8.42% | 2,325,216 → 2,132,270 | -8.30% |
| rpcdemo, runtime | 8,927,805 → 5,674,795 | -36.44% | 8,923,062 → 5,703,365 | -36.08% |
| cli, all (fmt forced) | 4,919,821 → 3,648,484 | -25.84% | 4,919,369 → 3,629,220 | -26.23% |
| rpcdemo, all (fmt forced) | 8,927,805 → 4,597,677 | -48.50% | 8,923,062 → 4,664,984 | -47.72% |

## Cross builds

`scripts/cross.sh` with default options (`GOTREESHAKE_FLAGS=""`). ✓ = the wasm build was run under
Node.js and its output is identical to the original. PE and Mach-O binaries cannot be run in this
environment; their sizes were checked here, and they are run in CI (below).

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

## Windows and macOS (CI)

`.github/workflows/verify.yml` runs the unit tests, `scripts/verify.sh`, `scripts/verify-deps.sh` and
`scripts/verify-self.sh` on GitHub-hosted runners, so PE and Mach-O binaries are run, not only measured.
Go 1.27.5; all checks pass on all three.

| | Windows (windows/amd64, PE) | macOS (darwin/arm64, Mach-O) |
|---|---|---|
| regression (`scripts/verify.sh`) | 27 / 27 identical output | 27 / 27 identical output |
| third-party modules | 5 / 5 identical output and module information | 5 / 5 identical output and module information |
| `go-treeshake test` on go-treeshake | 13 packages, no regression | 13 packages, no regression |
| hello, default | 2,500,096 → 1,967,616 (-21.3%) | 2,429,746 → 1,958,290 (-19.4%) |
| cli, default | 4,982,784 → 3,754,496 (-24.7%) | 4,740,114 → 3,612,082 (-23.8%) |
| rpcdemo, default | 8,972,800 → 4,669,952 (-48.0%) | 8,543,202 → 4,442,946 (-48.0%) |
| `import _ "google.golang.org/grpc"` | 16,285,184 → 10,087,424 (-38.1%) | 15,501,922 → 9,471,218 (-38.9%) |

Getting there fixed Windows-only problems: process groups (`Setpgid`) and executable names without
`.exe` in go-treeshake itself, an unrelated `strace` shipped with Git for Windows being taken for the Linux
one, and a test binary that could not be started counting as "no regression" (it is now an error).

## Real programs

Programs built with `go build` and with `go-treeshake build` (default options, Go 1.27.1, linux/amd64),
both run with the same arguments (`--help` for command-line tools); output and exit status compared.
Without a display, the GUI programs stop when they open their window; their behavior up to that point
(including the panic message and stack) is compared.

| program | `go build` → `go-treeshake build` | behavior |
|---|---:|---|
| an Ebitengine game | 14,761,368 → 11,921,456 (-19.2%) | same |
| guigui `example/calc` | 20,727,560 → 17,845,552 (-13.9%) | same |
| guigui `example/gallery` | 44,314,456 → 40,409,752 (-8.8%) | same |
| guigui `example/todo` | 40,873,152 → 37,944,512 (-7.2%) | same |
| [bacon](https://github.com/shibukawa/bacon) `cmd/bacon` | 57,718,656 → 48,366,160 (-16.2%) | same |
| bacon `cmd/bacon-alias` | 2,946,569 → 2,774,869 (-5.8%) | same |
| [bonsaiai](https://github.com/shibukawa/bonsaiai), 8 commands (servers, CLI) | 19.0–64.5 MB, -1.5% to -9.4% | same (all 8) |
| [bdf](https://github.com/shibukawa/bdf) `cmd/bdf`, `cmd/docflow` | 53,552,258 → 48,967,507 (-8.6%); 62,842,121 → 61,827,284 (-1.6%) | same |

Found and fixed with these:

* **Scalability of the reflection type flow.** On bdf's `cmd/docflow` (62 MB) the analysis ran out of memory
  (22 GB). Edges are now deduplicated and, when a newly reached method adds edges, only the new edges get
  the types their sources already hold. For programs this large it could still exceed its budget (then 30
  million facts, `GOTREESHAKE_REFLFLOW_BUDGET`); the allowlist was then not applied, with the reason, and
  the build continued (167 s, 8 GB at peak). Bit sets and cycle merging later made such programs finish
  (see [design](design.md#reflection-allowlist--reflect)).
* **Toolchains downloaded by the go command.** With `toolchain go1.27.4` in go.mod (bacon), GOROOT lies inside the
  module cache, where the go command refuses overlays, so the patched linker could not be built.
  go-treeshake now points GOMODCACHE at a symlink to the same cache and runs that toolchain directly
  (`GOTOOLCHAIN=local`), so GOROOT keeps a path that may be overlaid; names are mapped back as for
  module copies. (Not on Windows, where it reports how to avoid it.)

## Build time

`go-treeshake build` analyzes and relinks the program several times, so it is much slower than
`go build` (0.1–0.2 s here with a warm build cache). Measured on the machine above, Go 1.27.1, default
options, warm build cache:

| program | binary | before the speedup | now |
|---|---:|---:|---:|
| testdata/hello | 2.3 MB | 2.3 s | 2.5 s |
| testdata/cli | 4.7 MB | 5.1 s | 3.3 s |
| testdata/rpcdemo | 8.5 MB | 17.6 s | 11.5 s |
| an Ebitengine game | 15 MB | 75.5 s | 13.6 s |
| guigui `example/calc` | 20 MB | 77.7 s | 14.3 s |
| bonsaiai `cmd/bonsaiai-chat` | 24 MB | 45.4 s | 21.2 s |
| bdf `cmd/bdf` | 52 MB | 106.4 s | 25.8 s |
| bdf `cmd/docflow` | 62 MB | 167 s | 40.2 s |
| bacon `cmd/bacon` | 56 MB | 215.0 s | 46.2 s |

Two changes made the difference, with identical results (the same initializers removed, the same sizes):

* **Recursion in the effect analysis.** A function reaching a summary still being computed used to make
  the analysis recompute every summary known so far, up to 50 times; on large programs this was most of
  the time. Now only the functions that saw a partial summary are recomputed, and their callers only
  when a summary grows.
* **Static references of initializers.** For every initializer the code it may run is walked to collect
  the variables it reads. The facts of each function (variables, types converted to interfaces, calls)
  are now extracted once and shared, and interface calls are resolved incrementally with a cache.

What remains is mostly loading and type-checking the packages and building SSA (twice: the first and
the last round), and the relinks (one per round, typically 5–7).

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
| Go 1.27.5 | default | 179 | 179 | 1,896,039 → 1,735,261 | 99.8 MB → 31.6 MB | **68.3%** | 69.7% |
| Go 1.27.5 | `-fips-inits` | 179 | 179 | 1,896,039 → 1,735,261 | 99.8 MB → 22.7 MB | **77.3%** | 78.9% |
| Go 1.28rc1 | default | 183 | 183 | 1,958,327 → 1,795,534 | 98.0 MB → 38.0 MB | **61.2%** | 67.3% |
| Go 1.28rc1 | `-fips-inits` | 183 | 183 | 1,958,327 → 1,795,526 | 98.0 MB → 28.9 MB | **70.5%** | 77.6% |

`time/tzdata` is not measured: a blank import of it alone fails to link (a Go limitation). Go 1.28rc1
adds four packages (`go/analysis`, `go/types/exportdata`, `simd`, `simd/archsimd`).

The overall rate is lower on Go 1.28rc1 mainly because go/types grew a lot (its overhead went from
1.16 MB to 2.40 MB) and go-treeshake keeps most of it: the `func init` that builds `Universe` is kept,
a known limitation. Without the go/types family (`go/types*`, `go/importer`, `go/analysis`) the two
versions are close (69.7% / 67.3%, and 78.9% / 77.6% with `-fips-inits`); the remaining difference is
the larger runtime.

Selected packages (original → go-treeshake, share of the overhead removed):

| package | Go 1.27.5 default | Go 1.27.5 `-fips-inits` | Go 1.28rc1 default | Go 1.28rc1 `-fips-inits` |
|---|---:|---:|---:|---:|
| net/http | 5.38 → 2.74 MB (71%) | 5.38 → 2.16 MB (88%) | 5.36 → 2.85 MB (69%) | 5.36 → 2.29 MB (85%) |
| expvar | 7.00 → 2.73 MB (80%) | 7.00 → 2.15 MB (92%) | 6.64 → 2.85 MB (78%) | 6.64 → 2.29 MB (89%) |
| net/http/pprof | 6.97 → 2.73 MB (80%) | 6.97 → 2.15 MB (92%) | 6.97 → 2.85 MB (79%) | 6.97 → 2.29 MB (90%) |
| net/rpc | 6.56 → 3.56 MB (61%) | 6.56 → 2.98 MB (73%) | 6.50 → 3.61 MB (60%) | 6.50 → 3.05 MB (72%) |
| crypto/tls | 4.12 → 2.73 MB (55%) | 4.12 → 2.30 MB (74%) | 3.93 → 2.84 MB (47%) | 3.93 → 2.29 MB (75%) |
| crypto/x509 | 3.74 → 2.62 MB (52%) | 3.74 → 2.25 MB (72%) | 3.59 → 2.78 MB (40%) | 3.59 → 2.22 MB (74%) |
| html/template | 3.44 → 1.76 MB (98%) | 3.44 → 1.76 MB (98%) | 3.39 → 1.83 MB (98%) | 3.39 → 1.83 MB (98%) |
| go/types | 3.05 → 2.73 MB (14%) | 3.05 → 2.73 MB (14%) | 4.36 → 4.07 MB (5%) | 4.36 → 4.07 MB (5%) |
| go/importer | 3.74 → 3.05 MB (29%) | 3.74 → 3.04 MB (29%) | 4.90 → 4.28 MB (16%) | 4.90 → 4.27 MB (16%) |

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

## The Go toolchain

`scripts/verify-gotools.sh` builds the Go toolchain's own commands with go-treeshake and checks them
against the normal build. The compiler's output is a strict test: std and cmd are rebuilt (`go build
-a`) through a `-toolexec` wrapper that runs both builds of compile, link and asm on the same arguments
and compares their outputs byte for byte. gofmt, `go list` and vet are compared on their output (vet
prints its findings in no fixed order, so they are compared sorted).

darwin/arm64, Go 1.27.3, default options (sizes without `-s -w`):

| command | `go build` | go-treeshake |
|---|---:|---:|
| compile | 36,264,130 | 34,910,482 (-3.7%) |
| link | 9,637,138 | 8,713,794 (-9.6%) |
| asm | 7,092,178 | 6,839,682 (-3.6%) |
| gofmt | 4,211,074 | 3,977,106 (-5.6%) |
| vet | 11,916,466 | 11,455,218 (-3.9%) |
| go | 22,065,410 | 21,187,922 (-4.0%) |

Rebuilding std and cmd: 944 compilations, 176 assemblies and 21 links, all byte-identical; gofmt over
GOROOT/src, `go list -deps -json std` and vet's findings identical. With `-ldflags="-s -w"`, cmd/compile
goes from 25,283,842 to 24,196,066 bytes (-4.3%) since the reflection allowlist applies to it (2,483
receiver types; the type flow analysis exceeded its budget before). The script takes about 3 minutes (15 on a CI runner; CI runs it on Linux only).

## Third-party modules

`scripts/verify-deps.sh`: programs of `testdata/thirdparty` using modules from the module cache, built with
`go build`, with `go-treeshake build -no-deps` (module cache untouched, as before) and with the default
(modules rewritten from copies, see [design](design.md#third-party-modules)). Output, `go version -m`
and the absence of the copies' paths in the binary are checked.

| program | Go | `go build` | `-no-deps` | default (with modules) | output and `go version -m` |
|---|---|---:|---:|---:|---|
| `import _ "google.golang.org/grpc"` | 1.27.5 | 16,128,906 | 10,816,501 (-32.9%) | 9,880,575 (-38.7%) | same |
| `import _ "google.golang.org/grpc"` | 1.28rc1 | 16,107,644 | 10,875,781 (-32.5%) | 9,963,365 (-38.1%) | same |
| prom (`prometheus/client_golang` counter) | 1.27.5 | 10,270,631 | 6,895,864 (-32.9%) | 6,862,260 (-33.2%) | same |
| prom (`prometheus/client_golang` counter) | 1.28rc1 | 10,056,862 | 6,966,018 (-30.7%) | 6,926,810 (-31.1%) | same |
| cobra (`spf13/cobra` command with a flag) | 1.27.5 | 3,788,235 | 3,221,906 (-14.9%) | 3,222,486 (-14.9%) | same |
| cobra (`spf13/cobra` command with a flag) | 1.28rc1 | 3,764,976 | 3,241,140 (-13.9%) | 3,241,456 (-13.9%) | same |
| logrus (`sirupsen/logrus` logger) | 1.27.5 | 2,989,134 | 2,554,339 (-14.6%) | 2,550,115 (-14.7%) | same |
| logrus (`sirupsen/logrus` logger) | 1.28rc1 | 2,966,112 | 2,537,009 (-14.5%) | 2,537,817 (-14.4%) | same |
| xtext (`x/text` language tags and cases) | 1.27.5 | 2,806,895 | 2,606,560 (-7.1%) | 2,574,268 (-8.3%) | same |
| xtext (`x/text` language tags and cases) | 1.28rc1 | 2,785,607 | 2,590,704 (-7.0%) | 2,553,428 (-8.3%) | same |

Most of what these libraries add stays because their initializers do real work the program may use
(cobra's and logrus's are mostly live), or because the analysis cannot prove them unobservable yet: the
prometheus default registry (`MustRegister(NewProcessCollector(...), NewGoCollector())`) reaches
collector interfaces resolved by class hierarchy analysis, where any `Collector` implementation could be
called. gRPC gains the most (about 0.95 MB on top of `-no-deps`).

Analysis improvements made for these (general, also used by the standard library):

* functional options (`New(opts ...Option)`), iterators (`for x := range seq(t)`), functions stored in
  unexported struct fields, goroutines with channels created by the unit
* values that cannot hold pointers carry none: `goautoneg.ParseAccept` sorted a slice holding a
  `float64` from `strconv.ParseFloat`, and the error side of that call made the sort look like a write
  to `strconv`'s tables
* `statfs`, `lstat`, `uname` and the x/sys/unix variants are read-only system calls

On the standard library sweep these raise the suppressed share from 67.4% to 68.3% (Go 1.27.5) and from
60.3% to 61.2% (Go 1.28rc1); `testing/quick` and `net/http/httptest` each lose another 0.4–0.5 MB.

A real bug was found on the way, by `go-treeshake test` on go-treeshake itself: the linker escapes package
paths in symbol names (`gopkg.in/yaml.v3` is `gopkg.in/yaml%2ev3`). go-treeshake compared them with Go
package paths, so variables of such packages looked absent from the binary, were treated as unused,
and the post-check did not see them either. yaml.v3's `structMap` was removed although used, and writing
a plan file panicked (`assignment to entry in nil map`) in the test binary. This already affected
vendored modules; names are now decoded when the graph is read.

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
| production removals applied to the test binary / dropped because the test code needs them | 864 / 664 | 887 / 655 |
| reflection types missing from the allowlist (found by tracing, added to the plan) | `calc.Echo` (registered with net/rpc only by a test) | `calc.Echo` |
| system calls differing during initialization | `fcntl F_GETFL` 3 → 2 (the unused `os.Stdin` is no longer created; read-only) | same |
| `may panic` warnings verified | 10 | 9 |

Run on go-treeshake itself (`-main ./cmd/go-treeshake ./...`, `scripts/verify-self.sh`): all tests of its
13 packages pass with both versions, with no difference in system calls during initialization; its
dependencies (x/tools, x/mod, x/arch, yaml.v3) come from the module cache and are rewritten too.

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
