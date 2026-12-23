# go-treeshake

**Tree shaking for Go package initialization: use `go-treeshake build` instead of `go build` and get a
smaller binary.**

[日本語版 / Japanese](README.ja.md)

Importing a Go package runs its initialization even if you never use it: package-level variables are
computed, `init()` functions run, and everything they touch is linked into your binary. A blank
`import _ "net/http"` in an otherwise empty program grows it from 1.2 MB to 3.6 MB
(`-ldflags="-s -w"`).

go-treeshake finds the initialization whose results your program never uses, proves that removing it
changes nothing observable, removes it, and lets the linker drop the code and data that only that
initialization needed. It also removes a few things the standard linker has to keep conservatively
(see [what it removes](#what-it-removes)).

```
$ go build           -ldflags="-s -w" -o app .   # 3,612,935 bytes  (import _ "net/http", Go 1.27.5)
$ go-treeshake build -ldflags="-s -w" -o app .   # 1,810,695 bytes  (-49.9%)
```

| program (linux/amd64, `-ldflags="-s -w"`) | `go build` (Go 1.27.5) | `go-treeshake build` (Go 1.27.5) | Go 1.28rc1 |
|---|---:|---:|---:|
| hello world (`fmt.Println`) | 1.52 MB | 1.18 MB (-21.9%) | -18.1% |
| CLI with flag, regexp, text/template | 3.29 MB | 2.43 MB (-25.9%) | -26.7% |
| `import _ "net/http"` + `print("hello")` | 3.61 MB | 1.81 MB (-49.9%) | -47.8% |
| net/rpc server and client | 6.07 MB | 3.11 MB (-48.8%) | -48.3% |
| HTTP server/client with JSON (uses most of net/http) | 7.21 MB | 7.01 MB (-2.8%) | -2.7% |

Every binary above behaves exactly like the original, with one exception: a function folded into an
identical one (identical code folding, on by default) shows the name and lines of the function kept in
stack traces and `runtime.Caller`/`FuncForPC`; `-no-icf` turns folding off. ELF (Linux), PE (Windows), Mach-O (macOS) and
WebAssembly (`js/wasm`, `wasip1/wasm`) are supported. Verified with Go 1.27.5 and Go 1.28rc1; see
[docs/verification.md](docs/verification.md) for the methods and full results, including a sweep over
every standard library package.

## Install

```
go install github.com/shibukawa/go-treeshake/cmd/go-treeshake@latest
```

or, to pin the version in your module (Go 1.24+ tool dependencies):

```
go get -tool github.com/shibukawa/go-treeshake/cmd/go-treeshake@latest
go tool go-treeshake build -o app ./cmd/app
```

Requirements: a Go toolchain with its source tree (`$(go env GOROOT)/src`, included in the official
distributions and in `actions/setup-go`). Verified with Go 1.27.5 and Go 1.28rc1. go-treeshake must be
built with a Go version at least as new as the toolchain you build with, because it parses the
standard library with its own `go/parser` and `go/types`; it stops with an explanation otherwise
(`go install` with that toolchain, or `go tool`, takes care of it). On first use go-treeshake
builds a patched copy of the linker from your GOROOT into your user cache directory
(`~/.cache/go-treeshake` on Linux); this takes a few seconds once.

### In a Docker build

Each release is published as an image that carries only the binary (statically linked, linux/amd64
and linux/arm64), `ghcr.io/shibukawa/go-treeshake`. Copy it into the build stage of a multi-stage
Dockerfile:

```dockerfile
FROM golang:1.27 AS build
COPY --from=ghcr.io/shibukawa/go-treeshake:v0.1.2 /go-treeshake /usr/local/bin/go-treeshake
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# The cache mount keeps the go build cache and go-treeshake's patched linker between builds.
RUN --mount=type=cache,target=/root/.cache \
    CGO_ENABLED=0 go-treeshake build -ldflags="-s -w" -trimpath -o /out/app ./cmd/app

FROM gcr.io/distroless/static-debian12
COPY --from=build /out/app /app
ENTRYPOINT ["/app"]
```

Tags: `vX.Y.Z` (and `X.Y.Z`, `X.Y`) for each release, `latest` for the newest. The images are built with
Go 1.27, so they work in build stages with Go 1.27 or older; for a newer Go, use `go install` in the build
stage until an image built with it is published.

## Usage

### As a replacement for `go build`

```
go-treeshake build -o app ./cmd/app
go-treeshake build -o app -ldflags "-s -w" -trimpath -tags prod ./cmd/app
GOOS=windows GOARCH=amd64 go-treeshake build -o app.exe ./cmd/app
GOOS=wasip1 GOARCH=wasm go-treeshake build -o app.wasm ./cmd/app
```

`go build` flags (`-ldflags`, `-tags`, `-trimpath`, `-gcflags`, ...) are passed through unchanged, and
`GOOS`, `GOARCH`, `CGO_ENABLED` and `GOFLAGS` are taken from the environment as usual. Only
`-overlay` and `-toolexec` are rejected, because go-treeshake uses them itself.

go-treeshake reports what it did:

```
removed 1353 initializers in 3 rounds
runtime: removed execution tracer, CPU profiler (cannot be enabled by this program)
reflection allowlist: not needed (no reflective method lookup reachable)
size: 5361966 -> 2727702 bytes (-2634264, -49.13%)
```

If the result would be larger than the original (it can happen by a few bytes for tiny programs), the
original build is written instead.

### Options

Everything except `-fips-inits` is on by default. Turn a transformation off with `-no-<name>`
(`--no-fmt` works too) or in the plan file. Precedence: flags given on the command line, then the plan
file, then the defaults.

| option | default | what it does |
|---|---|---|
| (initializer removal) | always | removes unused package initialization |
| `-no-fmt` / `-fmt` | auto | rewrites simple `fmt` calls of your module (`fmt.Println("x", n)`) into direct code. By default only when this removes `fmt` from the binary entirely; `-fmt` forces it |
| `-no-template` | on | when all `text/template` / `html/template` templates are known at build time, the linker keeps only the methods the templates can call |
| `-no-reflect` | on | when code calls `reflect` `Method`/`MethodByName` with a non-constant argument, keeps methods only for the types that can reach that call instead of every exported method of every type |
| `-no-runtime` | on | removes the execution tracer and the CPU profiler from the runtime when the program cannot enable them (no `runtime/trace`, no `runtime/pprof`) |
| `-no-icf` | on | identical code folding: functions with the same code and the same frame and GC metadata are kept once (amd64, arm64). A folded function shows the name and lines of the function kept in stack traces, `runtime.Caller` and `runtime.FuncForPC` |
| `-no-deps` | on | also rewrites third-party modules from the module cache. They are built from copies (`go.mod` is not changed); file names and the module information in the binary (`go version -m`, `runtime/debug.ReadBuildInfo`) stay those of a normal build |
| `-fips-inits` | off | also removes initialization inside the FIPS 140 crypto module (its self-test registrations); only for programs never run with `GODEBUG=fips140=on`; refused for programs built to run in FIPS mode by default (`GOFIPS140`, `godebug fips140=on`) |
| `-plan file` | | follow and update a plan file (below) |
| `-v` | | print every decision with its reason |
| `-work dir` | temporary | keep the generated overlay and intermediate builds |
| `-exclude p1,p2` | | never modify these packages (a trailing `/` means the subtree) |

`go-treeshake analyze -v ./cmd/app` shows the decisions without building.

### Reviewing and opting out: the plan file

```
go-treeshake plan ./cmd/app                               # writes go-treeshake.yaml
go-treeshake build -plan go-treeshake.yaml -o app ./cmd/app
```

`go-treeshake.yaml` lists every initializer go-treeshake removes and why the others are kept. Set
`action: keep` to opt out of an entry. New entries are added with `action: remove`; your choices are
preserved and entries are merged across targets. Initializers that validate something at start-up
(`regexp.MustCompile`, `template.Must`, an explicit `panic`) carry a `may panic` warning. In your own
code, `//go-treeshake:keep` above a declaration opts it out too.

```yaml
initializers:
  - id: 'main: var unusedRE'
    action: remove            # change to keep to opt out
    file: main.go:68
    warnings:
      - 'may panic: calls regexp.MustCompile'
    verified: initialization completed in the original program; the initializer is deterministic
    targets: [linux/amd64]
```

Commit the plan file to review changes in pull requests.

### Validating with your tests: `go-treeshake test`

```
go-treeshake test -main ./cmd/app -plan go-treeshake.yaml ./...
```

For every package with tests, go-treeshake builds the test binary with the removals decided for
`./cmd/app`, runs it next to the original test binary and reports tests that only fail with go-treeshake.
It also records the types looked up through reflection during the tests (types missing from the
allowlist are added to the plan), compares the system calls made during initialization (Linux, with
`strace`), and marks `may panic` warnings of deterministic initializers as verified. It exits with a
non-zero status on a regression.

If a program built with the reflection allowlist ever calls a method that was removed, it stops with
`unreachable method called: the method was probably dropped by go-treeshake's reflection allowlist ...`.
Run `go-treeshake reflect-trace -plan go-treeshake.yaml ./cmd/app -- <args>` to record the types your program
really looks up, or build with `-no-reflect`.

### Other commands

```
go-treeshake inspect app          # init order, sizes per package, init-only estimate (ELF/PE/Mach-O/wasm)
go-treeshake diff app.orig app    # size difference per package
go-treeshake inittrace ./app      # GODEBUG=inittrace=1 summary: time and allocations per package
go-treeshake patch -disable unicode.init -o app2 app   # skip an init function in an existing binary
```

### What keeps the bytes: `go-treeshake bloat`

```
go-treeshake bloat ./cmd/app                       # the program as go build makes it
go-treeshake bloat -shaken ./cmd/app               # the result of go-treeshake (runs the analysis first)
go-treeshake bloat -why regexp/syntax ./cmd/app    # why a package (or a symbol) is in the binary
go-treeshake build -graph app.graph -o app ./cmd/app && go-treeshake bloat -graph app.graph
```

`bloat` computes the dominator tree of the linker's symbol graph and lists symbols and packages by
**retained size**: what would leave the binary if nothing referenced them, including everything only
reachable through them. `-why` prints the shortest chain of references from the program's roots, the
symbols every chain passes through, and what references it. It also says how much is kept only
because reflection may call any exported method. Sizes are linker symbol sizes (code, data, and each
function's pc tables and funcdata); headers, symbol tables, debug information and bss are not counted.

## GitHub Actions

Build release binaries with go-treeshake:

```yaml
name: release
on:
  push:
    tags: ['v*']
jobs:
  build:
    runs-on: ubuntu-latest
    strategy:
      matrix:
        include:
          - { goos: linux,   goarch: amd64 }
          - { goos: darwin,  goarch: arm64 }
          - { goos: windows, goarch: amd64, ext: .exe }
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: '1.27'
      - name: Cache go-treeshake's patched linker
        uses: actions/cache@v4
        with:
          path: ~/.cache/go-treeshake
          key: go-treeshake-${{ runner.os }}-${{ hashFiles('go.mod') }}
      - run: go install github.com/shibukawa/go-treeshake/cmd/go-treeshake@latest
      - name: Build
        env:
          GOOS: ${{ matrix.goos }}
          GOARCH: ${{ matrix.goarch }}
          CGO_ENABLED: '0'
        run: >-
          go-treeshake build -plan go-treeshake.yaml
          -o dist/app-${{ matrix.goos }}-${{ matrix.goarch }}${{ matrix.ext }}
          -ldflags "-s -w" -trimpath ./cmd/app
      - uses: actions/upload-artifact@v4
        with:
          name: app-${{ matrix.goos }}-${{ matrix.goarch }}
          path: dist/
```

Validate the removals with your tests (Linux runner; `strace` enables the start-up comparison):

```yaml
  verify:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: '1.27'
      - run: sudo apt-get update && sudo apt-get install -y strace
      - run: go install github.com/shibukawa/go-treeshake/cmd/go-treeshake@latest
      - run: go-treeshake test -main ./cmd/app -plan go-treeshake.yaml ./...
```

Notes:

* The patched linker is built from the runner's GOROOT; the cache only saves those few seconds.
  go-treeshake keys the cached linker on the Go version and sources, so a stale cache is harmless.
* With `-plan`, the build follows the reviewed plan file; new removable initializers are still added
  with `action: remove`, so let a job fail on `git diff --exit-code go-treeshake.yaml` if you want every
  change reviewed.
* Pin a go-treeshake version (`@vX.Y.Z` instead of `@latest`) for release builds.

## What it removes

* **Unused package initialization.** Variable initializers and `func init` bodies whose results the
  program never uses and that have no observable side effect. A linker-based post-check reverts any
  removal whose variables are still referenced in the final binary.
* **Reflection's keep-all-methods fallback.** One `reflect.Value.MethodByName(name)` with a
  non-constant `name` (`text/template`, `net/rpc`, ...) makes the linker keep every exported method of
  every type that can be stored in an interface. go-treeshake keeps only what can actually be looked up.
* **Unreachable runtime subsystems.** The execution tracer and the CPU profiler stay linked through
  hooks in the scheduler and the signal handler even when nothing can enable them.
* **`fmt`**, when every use in your module can be replaced by direct code and nothing else needs it.
* **Identical functions.** The compiler emits many functions with the same machine code: a wrapper for
  each `defer`, generic functions instantiated for types of the same shape, generated marshalling code.
  The linker keeps them all; go-treeshake keeps one (1–3% of mid-size and large programs).

How each of these is decided is described in [docs/design.md](docs/design.md).

## Limitations

* A build takes seconds for small programs and up to about a minute for 50–60 MB ones (several analyses
  and relinks; see [build time](docs/verification.md#build-time)), so use it for release builds rather than
  every edit-compile cycle.
* The go command refuses overlays of files in the module cache, so go-treeshake builds the third-party
  packages it may rewrite from copies (in the user cache directory, `go-treeshake/mods`) through a
  separate `go.mod` with `replace` directives (`-modfile`), and maps file names and module information
  back to those of a normal build. This is skipped with `-no-deps`, in workspaces (`go.work`) and when
  you pass `-mod`/`-modfile` yourself; vendored modules are rewritten directly.
* The runtime, `internal/runtime/*`, files processed by cgo and (unless `-fips-inits`) the FIPS 140
  module are never modified.
* Removing an initializer that would panic (for example `regexp.MustCompile` on an invalid constant)
  removes the panic. Such entries are marked `may panic` in the plan file; `go-treeshake test` verifies
  them when the initializer is deterministic.
* Identical code folding changes what tracebacks show for the functions folded (their name and lines are
  those of the function kept; the call chain is unchanged) and makes their `reflect.Value.Pointer`
  equal. It is implemented for amd64 and arm64 executables, linked internally or externally (not for wasm,
shared libraries or plugins), and
  never folds functions of the runtime or the FIPS 140 module. `-no-icf` turns it off.
* The reflection allowlist combines static analysis with run-time safety nets; see
  [docs/design.md](docs/design.md#reflection-allowlist--reflect).
* Run-time behavior is verified on Linux (ELF), WebAssembly (Node.js), and, in CI
  (`.github/workflows/verify.yml`), Windows (PE) and macOS (Mach-O).
* The reflection type flow analysis takes seconds for most programs and minutes for very large ones
  that need it (3 minutes for a 40 MB program). If it exceeds its budget (`GOTREESHAKE_REFLFLOW_BUDGET`,
  1e9 facts), the reflection allowlist is not applied (the rest is).
* Verified with Go 1.27.5 and Go 1.28rc1 (developed with Go 1.27.1). go-treeshake patches the linker and a few runtime and standard
  library files from your GOROOT at exact text anchors, and stops with an error if they changed.

## License

Apache License 2.0. See [LICENSE](LICENSE).

The patched linker that go-treeshake builds on your machine is compiled from your local Go source tree,
which is distributed under the Go project's BSD-style license.
