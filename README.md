# go-strip

**Use `go-strip build` instead of `go build` and get a smaller binary.**

[日本語版 / Japanese](README.ja.md)

Importing a Go package runs its initialization even if you never use it: package-level variables are
computed, `init()` functions run, and everything they touch is linked into your binary. A blank
`import _ "net/http"` in an otherwise empty program grows it from 1.2 MB to 3.6 MB
(`-ldflags="-s -w"`).

go-strip finds the initialization whose results your program never uses, proves that removing it
changes nothing observable, removes it, and lets the linker drop the code and data that only that
initialization needed. It also removes a few things the standard linker has to keep conservatively
(see [what it removes](#what-it-removes)).

```
$ go build       -ldflags="-s -w" -o app .   # 3,600,647 bytes  (import _ "net/http")
$ go-strip build -ldflags="-s -w" -o app .   # 1,806,599 bytes  (-49.8%)
```

| program (linux/amd64, `-ldflags="-s -w"`) | `go build` | `go-strip build` |
|---|---:|---:|
| hello world (`fmt.Println`) | 1.51 MB | 1.18 MB (-21.7%) |
| CLI with flag, regexp, text/template | 3.28 MB | 2.43 MB (-26.0%) |
| `import _ "net/http"` + `print("hello")` | 3.60 MB | 1.81 MB (-49.8%) |
| net/rpc server and client | 6.06 MB | 3.11 MB (-48.7%) |
| HTTP server/client with JSON (uses most of net/http) | 7.17 MB | 6.97 MB (-2.8%) |

Every binary above behaves exactly like the original. ELF (Linux), PE (Windows), Mach-O (macOS) and
WebAssembly (`js/wasm`, `wasip1/wasm`) are supported. See [docs/verification.md](docs/verification.md)
for how this is verified, including a sweep over every standard library package.

## Install

```
go install github.com/shibukawa/go-strip/cmd/go-strip@latest
```

Requirements: a Go toolchain with its source tree (`$(go env GOROOT)/src`, included in the official
distributions and in `actions/setup-go`). Developed and tested with Go 1.27. On first use go-strip
builds a patched copy of the linker from your GOROOT into your user cache directory
(`~/.cache/go-strip` on Linux); this takes a few seconds once.

## Usage

### As a replacement for `go build`

```
go-strip build -o app ./cmd/app
go-strip build -o app -ldflags "-s -w" -trimpath -tags prod ./cmd/app
GOOS=windows GOARCH=amd64 go-strip build -o app.exe ./cmd/app
GOOS=wasip1 GOARCH=wasm go-strip build -o app.wasm ./cmd/app
```

`go build` flags (`-ldflags`, `-tags`, `-trimpath`, `-gcflags`, ...) are passed through unchanged, and
`GOOS`, `GOARCH`, `CGO_ENABLED` and `GOFLAGS` are taken from the environment as usual. Only
`-overlay` and `-toolexec` are rejected, because go-strip uses them itself.

go-strip reports what it did:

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
| `-fips-inits` | off | also removes initialization inside the FIPS 140 crypto module (its self-test registrations); only for programs never run with `GODEBUG=fips140=on` |
| `-plan file` | | follow and update a plan file (below) |
| `-v` | | print every decision with its reason |
| `-work dir` | temporary | keep the generated overlay and intermediate builds |
| `-exclude p1,p2` | | never modify these packages (a trailing `/` means the subtree) |

`go-strip analyze -v ./cmd/app` shows the decisions without building.

### Reviewing and opting out: the plan file

```
go-strip plan ./cmd/app                               # writes go-strip.yaml
go-strip build -plan go-strip.yaml -o app ./cmd/app
```

`go-strip.yaml` lists every initializer go-strip removes and why the others are kept. Set
`action: keep` to opt out of an entry. New entries are added with `action: remove`; your choices are
preserved and entries are merged across targets. Initializers that validate something at start-up
(`regexp.MustCompile`, `template.Must`, an explicit `panic`) carry a `may panic` warning. In your own
code, `//go-strip:keep` above a declaration opts it out too.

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

### Validating with your tests: `go-strip test`

```
go-strip test -main ./cmd/app -plan go-strip.yaml ./...
```

For every package with tests, go-strip builds the test binary with the removals decided for
`./cmd/app`, runs it next to the original test binary and reports tests that only fail with go-strip.
It also records the types looked up through reflection during the tests (types missing from the
allowlist are added to the plan), compares the system calls made during initialization (Linux, with
`strace`), and marks `may panic` warnings of deterministic initializers as verified. It exits with a
non-zero status on a regression.

If a program built with the reflection allowlist ever calls a method that was removed, it stops with
`unreachable method called: the method was probably dropped by go-strip's reflection allowlist ...`.
Run `go-strip reflect-trace -plan go-strip.yaml ./cmd/app -- <args>` to record the types your program
really looks up, or build with `-no-reflect`.

### Other commands

```
go-strip inspect app          # init order, sizes per package, init-only estimate (ELF/PE/Mach-O/wasm)
go-strip diff app.orig app    # size difference per package
go-strip inittrace ./app      # GODEBUG=inittrace=1 summary: time and allocations per package
go-strip patch -disable unicode.init -o app2 app   # skip an init function in an existing binary
```

## GitHub Actions

Build release binaries with go-strip:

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
      - name: Cache go-strip's patched linker
        uses: actions/cache@v4
        with:
          path: ~/.cache/go-strip
          key: go-strip-${{ runner.os }}-${{ hashFiles('go.mod') }}
      - run: go install github.com/shibukawa/go-strip/cmd/go-strip@latest
      - name: Build
        env:
          GOOS: ${{ matrix.goos }}
          GOARCH: ${{ matrix.goarch }}
          CGO_ENABLED: '0'
        run: >-
          go-strip build -plan go-strip.yaml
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
      - run: go install github.com/shibukawa/go-strip/cmd/go-strip@latest
      - run: go-strip test -main ./cmd/app -plan go-strip.yaml ./...
```

Notes:

* The patched linker is built from the runner's GOROOT; the cache only saves those few seconds.
  go-strip keys the cached linker on the Go version and sources, so a stale cache is harmless.
* With `-plan`, the build follows the reviewed plan file; new removable initializers are still added
  with `action: remove`, so let a job fail on `git diff --exit-code go-strip.yaml` if you want every
  change reviewed.
* Pin a go-strip version (`@vX.Y.Z` instead of `@latest`) for release builds.

## What it removes

* **Unused package initialization.** Variable initializers and `func init` bodies whose results the
  program never uses and that have no observable side effect. A linker-based post-check reverts any
  removal whose variables are still referenced in the final binary.
* **Reflection's keep-all-methods fallback.** One `reflect.Value.MethodByName(name)` with a
  non-constant `name` (`text/template`, `net/rpc`, ...) makes the linker keep every exported method of
  every type that can be stored in an interface. go-strip keeps only what can actually be looked up.
* **Unreachable runtime subsystems.** The execution tracer and the CPU profiler stay linked through
  hooks in the scheduler and the signal handler even when nothing can enable them.
* **`fmt`**, when every use in your module can be replaced by direct code and nothing else needs it.

How each of these is decided is described in [docs/design.md](docs/design.md).

## Limitations

* Third-party modules in the module cache are not rewritten, because the go command refuses overlays
  of `GOMODCACHE` files; their initialization is kept. Vendored modules (`go mod vendor`) are rewritten.
* The runtime, `internal/runtime/*`, files processed by cgo and (unless `-fips-inits`) the FIPS 140
  module are never modified.
* Removing an initializer that would panic (for example `regexp.MustCompile` on an invalid constant)
  removes the panic. Such entries are marked `may panic` in the plan file; `go-strip test` verifies
  them when the initializer is deterministic.
* The reflection allowlist combines static analysis with run-time safety nets; see
  [docs/design.md](docs/design.md#reflection-allowlist--reflect).
* Run-time behavior is verified on Linux (ELF) and WebAssembly (Node.js); Windows (PE) and macOS
  (Mach-O) builds have been checked for size only so far.
* Developed and verified with Go 1.27.1. go-strip patches the linker and a few runtime and standard
  library files from your GOROOT at exact text anchors, and stops with an error if they changed.

## License

Apache License 2.0. See [LICENSE](LICENSE).

The patched linker that go-strip builds on your machine is compiled from your local Go source tree,
which is distributed under the Go project's BSD-style license.
