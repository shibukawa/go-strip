# Verification and results

[日本語](verification.ja.md) | [README](../README.md)

go-strip must make binaries smaller without changing what they do. This is checked in the following
ways; the scripts and tests are part of the repository.

| check | where | what |
|---|---|---|
| regression | `scripts/verify.sh` | builds each program in `testdata/` with `go build` and with go-strip, runs both and compares the output |
| cross builds | `scripts/cross.sh` | windows, darwin, js/wasm, wasip1: sizes; wasm builds are run under Node.js and their output compared |
| standard library sweep | `test/stdsweep` | a blank import of every standard library package: size and behavior |
| validation with tests | `go-strip test`, `testdata/apptests` | production removals applied to test binaries, reflection tracing, start-up system call comparison |
| unit tests | `go test ./...` | analyses, rewriting, file formats |

All numbers: go1.27.1, linux/amd64 unless noted.

## Release settings (`-ldflags="-s -w"`, default options)

The numbers shown in the README. Both builds use `-ldflags="-s -w"`; go-strip runs with its defaults.

| program | `go build` | `go-strip build` | behavior |
|---|---:|---:|---|
| hello (`testdata/hello`) | 1,511,584 | 1,183,904 (-21.7%) | identical |
| cli (`testdata/cli`) | 3,281,056 | 2,429,088 (-26.0%) | identical |
| `import _ "net/http"` + `print("hello")` | 3,600,647 | 1,806,599 (-49.8%) | identical |
| rpcdemo (`testdata/rpcdemo`) | 6,058,247 | 3,105,031 (-48.7%) | identical |
| httpjson (`testdata/httpjson`) | 7,172,359 | 6,971,655 (-2.8%) | identical |

With `-fips-inits` as well, `import _ "net/http"` becomes 1,392,903 bytes (-61.3%).

## Regression tests and cross builds

`scripts/verify.sh` (no `-s -w`; output compared with the original; all 27 cases identical). Each
row enables only the transformations named; "default" means no options.

| program | original | go-strip | change | output |
|---|---:|---:|---:|---|
| hello (default) | 2,342,612 | 1,856,046 | **-20.77%** | identical |
| cli (default; fmt skipped automatically) | 4,914,685 | 3,642,584 | **-25.88%** | identical |
| rpcdemo (default) | 8,910,053 | 4,591,843 | **-48.46%** | identical |
| tmpl (default) | 6,395,639 | 5,184,963 | **-18.93%** | identical |
| hello (initializer removal only) | 2,342,612 | 2,302,698 | -1.70% | identical |
| hello, fmt | 2,342,612 | 2,021,504 | **-13.71%** | identical |
| cli (flag, regexp, text/template, time, unicode), removal only | 4,914,685 | 4,642,079 | **-5.55%** | identical |
| httpjson (net/http server and client, JSON), removal only | 10,554,173 | 10,403,939 | -1.42% | identical |
| tlsdemo (x509 generation, TLS handshake), removal only | 7,679,797 | 7,624,561 | -0.72% | identical |
| imagedemo (png/gif/jpeg registration and decoding), removal only | 3,040,252 | 2,997,297 | -1.41% | identical |
| fmtcases (75 lines of fmt edge cases), fmt | 2,390,673 | 2,340,673 | -2.09% | identical |
| cli, template | 4,914,685 | 3,797,381 | **-22.73%** | identical |
| tmpl (methods called from templates, html/template, embed, ParseFS, Delims), template | 6,395,639 | 5,341,104 | **-16.49%** | identical |
| tmpldyn (template known only at run time), template | 4,350,206 | 4,073,344 | -6.36% | identical (specialization refused, with the reason) |
| tmpldyn, reflect | 4,350,206 | 3,656,277 | **-15.95%** | identical |
| rpcdemo (net/rpc server and client), removal only | 8,910,053 | 5,829,153 | **-34.58%** | identical |
| rpcdemo, reflect | 8,910,053 | 4,747,595 | **-46.72%** | identical |
| hello, runtime | 2,342,612 | 2,148,717 | -8.28% | identical |
| rpcdemo, all | 8,910,053 | 4,592,427 | **-48.46%** | identical |
| rpcmiss (service registered through `reflect.Value.Set`), reflect | 8,898,169 | 5,131,215 | -42.33% | identical (conservative allowlist) |

`scripts/cross.sh` (initializer removal only; these were measured before the later improvements):

| target | hello | cli | imagedemo | httpjson | tlsdemo |
|---|---:|---:|---:|---:|---:|
| windows/amd64 (PE) | -4.60% | -3.40% | -3.84% | -1.12% | -0.50% |
| darwin/arm64 (Mach-O) | -0.77% | -5.85% | -0.62% | -1.28% | -0.76% |
| js/wasm | -1.02% ✓ | -5.61% ✓ | -0.61% ✓ | -1.44% ✓ | -0.56% ✓ |
| wasip1/wasm | -0.61% ✓ | -5.68% ✓ | -0.51% ✓ | -1.45% ✓ | -0.56% ✓ |

With the template specialization (cli / tmpl): windows/amd64 -21.5% / -16.2%, darwin/arm64
-20.9% / -15.9%, js/wasm -23.9% ✓ / -17.6% ✓, wasip1/wasm -23.3% ✓ / -17.0% ✓.

With the reflection allowlist (rpcdemo / tmpldyn): windows/amd64 -29.6% / -14.5%, darwin/arm64
-29.4% / -13.8%, js/wasm -42.0% ✓ / -17.2% ✓, wasip1/wasm -41.4% ✓ / -17.2% ✓.

✓ = output identical to the original. PE and Mach-O binaries could not be run in the test environment;
only their sizes were checked.

Start-up cost goes down too (`go-strip inittrace`): cli performs 128 instead of 166 allocations during
initialization (21.7 KB instead of 23.2 KB), httpjson 258 instead of 315 (35.0 KB instead of 38.6 KB).

## Standard library blank-import sweep

For each importable standard library package (`go list std` without internal, vendor and cmd: 180
packages), a program with only `import _ "pkg"` and `func main() { print("hello") }` is built with
`go build` and with go-strip; both are run and must produce the same output and exit status
(`test/stdsweep`).

```
GOSTRIP_STD_SWEEP=1 go test ./test/stdsweep -timeout 2h -v                     # default options
GOSTRIP_STD_SWEEP=1 GOSTRIP_STD_SWEEP_FLAGS="-fips-inits" \
  GOSTRIP_STD_SWEEP_OUT=test/stdsweep/report-fips-inits go test ./test/stdsweep -timeout 2h -v
```

Full reports: `test/stdsweep/report*/stdsweep.md` (generated with `-reflect -template -runtime`, which
equals today's defaults). The empty program is 1,895,863 bytes, and 1,730,845 bytes through go-strip
with the same options (runtime pruning). *Overhead* is what the import adds to the empty program;
*remaining* is what it still adds to the empty program built through go-strip, so that only the cost
of the import is compared.

| | measured | identical behavior | total overhead | suppressed |
|---|---:|---:|---:|---:|
| default | 179 | 179 | 99.5 MB → 32.8 MB | **67.0%** |
| with `-fips-inits` | 179 | 179 | 99.5 MB → 24.0 MB | **75.8%** |

For the 116 packages adding more than 100 KB, the median suppression is 79.2%. `time/tzdata` is not
measured: a blank import of it alone fails to link (a Go limitation).

| package | original | default | with `-fips-inits` |
|---|---:|---:|---:|
| net/http | 5.36 MB | 2.73 MB (71.2% of the overhead removed) | 2.15 MB (87.9%) |
| expvar | 6.98 MB | 2.73 MB (80.4%) | 2.15 MB (91.7%) |
| net/http/pprof | 6.95 MB | 2.73 MB (80.3%) | 2.15 MB (91.7%) |
| net/rpc | 6.54 MB | 3.55 MB (60.8%) | 2.98 MB (73.1%) |
| crypto/tls | 4.11 MB | 2.72 MB (55.4%) | 2.30 MB (74.4%) |
| html/template | 3.42 MB | 1.76 MB (97.9%) | 1.76 MB (97.9%) |
| go/types | 3.05 MB | 2.72 MB (14.2%) | 2.72 MB (14.2%) |

cgo (the `net` resolver) is only a small part of what remains for net/http: with `CGO_ENABLED=0`
the stripped binary is 24 KB smaller (2,308,805 → 2,284,780). For go/types and go/importer, the
`func init` building `Universe` is kept; this is future work.

Problems found and fixed while building the sweep:

* **Variables that are not in the binary at all.** For `var DefaultTransport = &Transport{...}` the
  compiler emits static data plus init code storing some fields. Nothing references the variable, so
  it does not appear in the linker graph, but its init code and everything reachable from the static
  data (proxy functions, ...) stayed. Package variables absent from the graph are now treated as
  unused: the net/http blank import went from 5.36 MB to 2.95 MB.
* **FIPS module symbol kinds.** Since Go 1.24, `crypto/internal/fips140/...` uses separate kinds
  (`STEXTFIPS`, `SNOPTRDATAFIPS`). They were not recognized as init functions and variables, so FIPS
  init functions counted as roots and kept things alive. The FIPS module's own initializers (self-test
  registrations) are still left alone unless `-fips-inits` is given.
* **Inferred unexported types.** `var le = binary.LittleEndian` has an unexported type of another
  package and could not be rewritten. go-strip now adds `type Gostrip_littleEndian = littleEndian` next
  to the type. Units that cannot be rewritten are reverted instead of being proposed again.
* **Knowledge added:** lazy time zone loading (`time.Date` reading `/etc/localtime`) is not
  observable; `Error`/`String` called through interfaces by fmt are side-effect free by convention;
  calls of function values captured by closures are resolved where the closure is created
  (`http.HandleFunc` → `ServeMux.register` became analyzable; expvar went from 6.98 MB to 2.88 MB).
* **Never worse.** For packages with almost nothing to remove, section alignment sometimes made the
  result a few dozen bytes larger. go-strip now writes the original build in that case.

## Validation with tests and run-time observation (`go-strip test`)

```
go-strip plan ./cmd/app                                # write the decisions to the plan
go-strip test -main ./cmd/app -plan go-strip.yaml ./... # validate and write the results back
```

1. **Tests with production removals.** The removals decided for `-main` are applied to the test binary
   of each package (`go test -c`). Test binaries reach more than the program (test code reads
   variables the program does not use), so the linker post-check is run on the test binary as well and
   removals still referenced there are dropped for that test binary only. The original and the
   stripped test binaries are both run; tests that pass originally but fail stripped are regressions.
   The template specialization and the reflection allowlist are specific to the program and are not
   applied to test binaries.
2. **Reflection tracing.** The stripped test binaries record the receiver types of `Method` and
   `MethodByName` lookups. Types not in the program's allowlist are added to `reflect_extra_types`.
3. **Start-up comparison** (Linux, with `strace`). The original and the stripped program are started
   with a marker at the end of initialization (written to stderr only when `GOSTRIP_INIT_MARK=1`), and
   the system calls before `main` are compared. Calls caused by memory management and scheduling
   (mmap, futex, `prctl(PR_SET_VMA)`, ...) are ignored; differences in state-changing calls (`write`,
   `prlimit64 ... set`, `socket`, ...) are highlighted.
4. **Verifying `may panic` warnings.** A deterministic initializer (no environment, arguments, files,
   clock or randomness) cannot panic if the original program got through initialization once. Such
   plan entries get `verified:`.

Results for `testdata/apptests`:

* No test regression. 858 production removals were applied to the test binary; 661 that the test code
  needs were dropped for that binary only.
* `calc.Echo`, registered with net/rpc only by a test, was reported as missing from the allowlist and
  added to the plan.
* The only difference in system calls during initialization was `fcntl F_GETFL` (3 times originally,
  2 times stripped): the unused `os.Stdin` is no longer created; the call only reads.
* 10 `may panic` warnings were marked verified.

Run on go-strip itself, all tests of its 11 packages passed and the start-up system calls were the same.

One real problem was found this way. gob advances a counter (`nextId`) inside
`var tReserved1 = bootstrapType(...)`. In the program gob was unused and both could go. In the test
binary `nextId` was used but nothing referenced `tReserved1`, so the post-check, which looked only at
the variables an initializer names, missed it and gob's init panicked. The post-check now requires
**every unused variable an initializer writes** (counters and registries of other packages included)
to be gone from the binary, for programs as well as test binaries.

Caveats:

* Tests only cover the paths they run. They are used to validate decisions, never as the reason to
  remove something.
* The go command refuses overlays of files in the module cache (`GOMODCACHE`), so third-party
  dependencies cannot be rewritten; vendored dependencies can.
