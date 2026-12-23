# How go-treeshake works

[日本語](design.ja.md) | [README](../README.md)

This document describes how go-treeshake decides what to remove. For usage see the [README](../README.md);
for verification methods and results see [verification.md](verification.md). All transformations are
on by default and can be turned off individually (`-no-fmt`, ...); only `-fips-inits` is opt-in. Below,
`-template`, `-reflect` and so on are used as the names of the transformations.

The sizes quoted here are illustrative measurements taken during development with Go 1.27.1 on
linux/amd64. Verified results per Go version (Go 1.27.5, Go 1.28rc1) are in
[verification.md](verification.md).

## Overview

```
             ┌──────────── 1. analysis link ────────────┐
go build ──▶ │ -toolexec replaces cmd/link with a       │──▶ complete reachability graph
             │ patched copy                             │    (symbols, sizes, all relocations, roots)
             └──────────────────────────────────────────┘
                                │
   2. live     = reachable from the roots without going through init functions
      dead var = a package variable that is reachable but not live (only init code touches it)
                 (never one named by //go:linkname: its linker symbol is the target name, and the
                 code reading it, such as runtime or syscall for purego's fakecgo hooks, is invisible)
                                │
   3. effect analysis on SSA per initialization unit (one var initializer / one func init):
      - every global it writes is a dead variable (or known to be harmless)
      - no system calls, no operations on channels it did not create, no unresolvable dynamic calls
      - nothing kept reads what it writes (fixpoint)
                                │
   4. rewrite through -overlay: `var X = expr` → `var X T`, `func init() {...}` → empty body
                                │
   5. relink and post-check (the soundness anchor):
      if an unused variable the removed initializer writes is still in the binary,
      something references it → revert
                                │
   6. repeat from 1 while new variables become unused; final build with the standard toolchain
```

### Why a patched linker

`-ldflags=-dumpdep` only prints the first parent through which each symbol was found (a spanning
tree), which cannot tell whether a symbol is reachable *only* through initialization. go-treeshake adds a
few hooks to `cmd/link/internal/ld/deadcode.go` that dump every edge after dead code elimination
(`internal/toolchain`). The linker is built from your GOROOT with `go build -overlay`, so it always
matches the toolchain and works for every output format (ELF, PE, Mach-O, wasm). Final binaries are
linked by the **standard linker** (except with the reflection allowlist, below).

The Go compiler does the same for large side-effect-free map initializers (a weak reference to
`map.init.N`, `cmd/compile/internal/staticinit`). go-treeshake generalizes this to initializers of any
type, including function calls, and to `func init`.

### Deterministic analysis and knowledge

Deterministic analysis alone is not enough, so the work is split:

* **Deterministic** (`internal/purity/effects.go`): a flow-insensitive points-to style effect
  analysis on SSA, field-sensitive for fresh objects and type-aware. Every function is summarized by
  the globals it reads and writes, the parameters it writes through and the function-valued
  parameters it calls. Closures, higher-order calls such as `sync.Once.Do(f)`, recursive closures and
  interface calls (class hierarchy analysis over run-time types) are handled, and so are:
  * functional options (`New(opts ...Option)` calling each `opt`): resolved at the call site from the
    variadic arguments, including options built by factories (`WithN(1)`)
  * iterators (`for x := range seq(t)`): the closure `seq` returns is analyzed with the arguments of
    that call
  * functions stored in unexported struct fields (`l.resolve()`): the callees are the values stored into
    that field by code that can run (functions in the binary and what they reference); reflection
    cannot set unexported fields
  * goroutines and channels: `go f()` has the effects of a call, and sending, receiving or closing
    changes the channel, so it is allowed on channels the unit creates (or unused state); values
    received may point anywhere
  * values that cannot hold pointers carry none (a `float64` taken from `(float64, error)` does not
    point to what the error does)
* **Knowledge base** (`internal/purity/knowledge.go`):
  * harmless globals: pools in `sync`, `fmt.ppFree`, caches of reflect, godebug and unique, runtime state
  * functions modeled instead of analyzed: runtime, atomics, reflect, mutexes, ...
  * entry points into the OS (`syscall.Syscall*`, `RawSyscall*`, `x/sys`, `syscall/js`, wasip1
    imports) are observable effects, except read-only ones (`Fstat`, `Getrlimit`, ...)
  * `os.NewFile` only wraps an existing descriptor; unobservable if the `*File` is unused
  * `sync.runtime_registerPoolCleanup` registers a GC hook and is kept
  * **fmt model**: for `Sprintf`/`Errorf` and friends the operands are recovered from the variadic
    argument at the call site, and only the `String`/`Error`/`Format` methods that can actually be
    called are analyzed; `Error`/`String` called through interfaces are side-effect free by convention
  * **lazy initialization**: writes to package state inside `once.Do(f)` on a package-level
    `sync.Once` are a cache and harmless (whoever needs it recomputes it through the same Once);
    I/O inside `f` still counts
  * effects in basic blocks that can only end in a panic are ignored (nothing observes them after a
    normal completion); initializers that validate something get a `may panic` warning instead
  * lazy time zone loading (`time.Date` reading `/etc/localtime`) is not observable
  * calls of function values captured by closures are resolved where the closure is created
* **Post-check** (`internal/analyze`): after a removal, every unused variable the initializer writes
  (its own and other packages' counters and registries) must be gone from the relinked binary.
  Whatever the predictive analysis missed, if the linker still sees a reference, the removal is
  reverted. In practice this catches decoders registered as function values
  (`image.RegisterFormat`), methods reachable through interfaces and reads inside modeled functions.

`go-treeshake analyze -v` or `-json report.json` show every decision, for example:

```
false syscall: func init #0 (rlimit.go) effects not analyzable: ... system call syscall.RawSyscall6
false sync: func init #0 (pool.go) effects not analyzable: calls sync.runtime_registerPoolCleanup: registers GC hook
false crypto/x509: var oidSignature... is read by kept initializer (crypto/x509: var signatureAlgorithmDetails)
revert image/gif: var errTooMuch: image/gif.errTooMuch still referenced by image/gif.(*blockReader).close
```

Variables that do not appear in the binary at all (the compiler split them into static data plus init
code, and nothing references them) are treated as unused too. FIPS 140 module symbols
(`STEXTFIPS`, `SNOPTRDATAFIPS`, ...) are recognized as code and data. Unexported types of other
packages that a rewritten declaration needs are named through an exported alias added next to the type
(`type Gotreeshake_littleEndian = littleEndian`).

## Runtime pruning (`-runtime`)

Even an empty program (`func main() { print("hello") }`) is 1.90 MB, mostly runtime (430 KB code,
474 KB data, and most of the 538 KB `.gopclntab`). Measuring what is reachable only through each
runtime subsystem shows parts that are useless unless enabled:

| subsystem | reachable only through it (symbols) | enabled by |
|---|---:|---|
| execution tracer | 53.6 KB | `runtime/trace` (`runtime.StartTrace`) |
| CPU profiler | 12.9 KB | `runtime/pprof` (`runtime.setcpuprofilerate`) |
| cgroup support | 12.2 KB | always on (GOMAXPROCS from the container CPU limit) |
| GODEBUG parsing | 4.8 KB | always on |
| debugger function calls | 4.6 KB | delve's `call` |

The tracer and the CPU profiler cannot run unless their enabling function is called, yet they stay
linked because the scheduler and the signal handler contain hooks such as `if traceEnabled() { ... }`.
When the final graph shows that the enabling functions are not in the binary, `-runtime` constant-folds
the hook conditions through an overlay (`false && trace.enabled`, and `true || ...` for the
`prof.hz == 0` check at the start of `sigprof`). The compiler then drops the hooks and the linker the
subsystems. Only unreachable code changes behavior.

| | original | `-runtime` |
|---|---:|---:|
| empty program | 1,895,823 | **1,730,805 (-8.7%)** |
| empty program (`-ldflags="-s -w"`) | 1,220,768 | **1,114,272 (-8.7%)** |
| `_ "net/http"` (`-runtime -fips-inits`, `-s -w`) | 3,600,647 | **1,392,903 (-61.3%)** |
| program using `runtime/trace` | 2,422,031 | 2,307,869 (tracer kept, CPU profiler removed; tracing works) |

Test binaries are not pruned (`go test -trace`). Removing cgroup support, GODEBUG parsing or debugger
calls would change run-time behavior (GOMAXPROCS in containers, `GODEBUG` settings, delve's `call`) for
about 20 KB together, so it is not done.

Environment variables: when the program does not read them, `syscall.envs` (the copy received from
the runtime), `syscall.copyenv` and `os.Args` are already removed by initializer removal. What stays
is the runtime's own `runtime.envs` (a copy of every variable made at start-up), which the runtime needs
for `GODEBUG`, `GOGC`, `GOMAXPROCS`, `GOMEMLIMIT` and `GOTRACEBACK`. Scanning the raw environment
lazily instead would save a few KB of copying at start-up but no binary size, so it is not done.

Also measured: `-ldflags="-s -w"` (DWARF and symbol table) removes 675 KB (35%) from the empty program
and combines with go-treeshake; `-trimpath` changes only 4 KB.

## fmt specialization and the Unicode tables

Measured on hello world:

* The unicode/strconv tables in it total only **about 4 KB**: fmt's `%U`/`%q` path
  (`fmt.(*fmt).fmtUnicode` → `strconv.IsPrint`) and the runtime's float printing for panics
  (`pow10Tab`). The large Unicode tables (`unicode.Categories`, ...) only come with `unicode.IsUpper`,
  `strings.ToUpper` or `regexp`.
* What weighs is **fmt + reflect + internal/fmtsort themselves: about 291 KB (12.4% of hello)**
  (compared with an equivalent program without fmt using `go-treeshake diff`).

fmt's printer handles every verb in one set of functions, so the linker cannot drop just the `%U`
path. The fmt specialization (`internal/fmtspec`) rewrites calls of the main module into direct
`strconv.Append*` code when:

* the format is constant and uses only `%v %s %d %t %q %%` (no flags, width or precision)
* the operands are basic types (named types allowed) without `String`/`Error`/`Format`/`GoString` methods
* `Print`/`Println`/`Printf`/`Fprint*` are statements whose results are unused; `Sprint*` and
  `Errorf` (without `%w`) may be used in expressions

Separators and `float32` formatting follow fmt's rules; `testdata/fmtcases` (NaN, ±Inf, -0, extreme
values, ...) produces byte-identical output. When fmt disappears from the program (hello), fmt,
reflect and the Unicode tables go together: **-13.6%**. When the standard library still uses fmt
(net/http, flag, ...), the helpers only add code (cli: -5.55% → -5.50%). So by default the rewrite is
applied only when fmt is expected to disappear entirely (all fmt references in the main module are
rewritten and no other package imports fmt); go-treeshake says why when it skips. `-fmt` forces it.

**Sharing the Unicode tables between programs in an external file**: the tables are statically
initialized `*RangeTable` values (pointer structures with slices) and cannot be moved into a shared
library as is. A realistic route would combine an overlay that makes `unicode`'s tables pointers
restored lazily from an mmapped file on first use (callers of `unicode.Is(tbl, r)` unchanged) with a
serialized format (sorted range arrays) installed at a path such as `/usr/share/go-unicode/<version>.bin`.
This fits go-treeshake's overlay mechanism but is only designed and measured, not implemented.
(`-linkshared` is practically unusable with current Go.)

## text/template specialization (`-template`)

When a little fmt appears to add megabytes, the unused features in fmt's switch are only tens of KB
(hello: `printValue` 23 KB, `%q`/`%U` 9.5 KB). The megabytes come from
**`reflect.Value.MethodByName(non-constant)`**: if one such call is reachable, the linker keeps every
exported method of every type that may be stored in an interface. text/template's `evalField` is such a
call; in the cli example it cost 898 KB (18%).

For `MethodByName("constant")` the compiler emits `R_USENAMEDMETHOD`, which keeps only methods with that
name. `-template` therefore examines every reachable way of creating a template and collects names:

* `Parse(constant)`, `Parse` of a `//go:embed` string or `[]byte`, `ParseFS(embed.FS, constant patterns)`
  and `Delims(constant, constant)` are understood
* `ParseFS(embed.FS, pattern)` with a pattern computed at run time (`path.Join("templates", name)`,
  `testdata/tmplfs`) too: the contents of an embed.FS variable that is never reassigned are fixed at
  build time, so every embedded file (with `"prefix/" + x`, every file under the prefix) is an upper
  bound of what the pattern can select. Extra files only add names. A file selected only this way that
  does not parse as a template is skipped, because `ParseFS` fails on it and defines nothing. Both are
  printed as `note:`
* `Parse(string(b))` where `b` is assigned once from `fsys.ReadFile(name)` or `fs.ReadFile(fsys, name)` of
  such an embed.FS (`testdata/tmplread`): that file if `name` is constant, every embedded file as an
  upper bound otherwise (files that are not templates are skipped the same way)
* `ParseFiles`, `ParseGlob`, `AddParseTree`, `Parse` of a run-time string, method values of `Parse`,
  ... make it refuse, with the reason (`testdata/tmpldyn`)

When it applies, the identifiers in field and method positions are collected with
`text/template/parse`, and `ptr.MethodByName(fieldName)` in `exec.go` is replaced by a `switch` over
those names (html/template executes through text/template). Names that do not occur in any template
become "no such method", but `evalField` is never called with such a name, so behavior is unchanged.
With a common name such as `.Error` or `.Name` the cost is small, because methods with those names are
usually kept anyway by ordinary interface calls; `go-treeshake plan` measures the cost per name
(`template_name_costs`).

## Reflection allowlist (`-reflect`)

When a non-constant `reflect.Value.Method(i)`, `MethodByName(name)` or `reflect.Type.Method(i)` is
reachable, the linker keeps every exported method of every type that may be stored in an interface.
`-template` removes that cause for text/template, but net/rpc (`rpc.Register` enumerates the methods of
the receiver with `Type.Method(i)`) and similar libraries cannot know the names statically. `-reflect`
computes the types that can reach such a call instead, and makes the linker keep methods only for them.

1. **Root causes.** The patched linker marks methods kept only by the keep-all fallback. Lookup sites
   reachable without those methods are the root causes; others (`reflect.Value.Method` itself,
   promoted wrappers in encoding/json/v2, ...) are consequences.
2. **Forward type flow** (`internal/reflflow`). A VTA-style propagation over the SSA program of the
   concrete types that can flow into interfaces, `reflect.Value` and `reflect.Type`. Memory is
   distinguished per field, element type, global and local cell; only cells whose address escapes are
   joined to per-type cells. Interface calls are resolved on the fly from the receiver's types, and
   results are tuple-sensitive. reflect itself is modeled, not analyzed (`TypeOf`/`ValueOf` pass types
   through; `Elem`, `Field`, `New`, ... yield the structural closure; `Set` and friends write to the
   cells of the receiver's types). Only functions present in the binary, plus functions they call
   statically (inlined everywhere), are analyzed. Type sets are bit sets, propagated a word at a time,
   and the nodes of each cycle of flow edges are merged into one before every propagation (they hold
   the same types at the fixed point); in large programs thousands of nodes hold almost every type
   (pointers to aggregates whose interface fields reach the shared cells). This made rpcdemo's
   analysis 7× faster with the same allowlist, and lets it finish for cmd/compile (8.6e7 facts, 8 s)
   and bacon with `-no-template` (3 min); before, both exceeded the budget of 3e7 facts, then about
   2 GB as maps. The budget is now 1e9 facts (a fact is about 2 bits).
3. **Backward provenance.** From the receiver at the lookup site, definitions are walked back through
   `reflect.TypeOf(x)` / `ValueOf(x)` to the `MakeInterface(x)` where the static type of `x` is known,
   through `PointerTo`/`Elem`/`Indirect`, parameters, results and field stores. Where the walk cannot
   continue precisely (a cell whose address escapes in the code), it falls back to step 2 and marks the
   result imprecise. For net/rpc the forward analysis alone yields 2,096 polluted types; provenance
   yields exactly 6 (`main.Arith`, `main.Echo` and their pointers).
4. **Link.** The final link uses the patched linker and restricts the keep-all fallback to the
   allowlisted types. For other types the method **type descriptors** are kept, so reflection never sees
   a malformed type.

Safety nets:

* If a method dropped because of a missing type is called, the runtime stops with
  `unreachable method called: the method was probably dropped by go-treeshake's reflection allowlist; add its receiver type to reflect_extra_types ...`
  (the message of `runtime.unreachableMethod` is replaced through the overlay).
* `go-treeshake reflect-trace ./cmd/app -- args` builds an instrumented binary (reflect's `Method` and
  `MethodByName` record their receiver type), runs it and adds types missing from the plan to
  `reflect_extra_types`. `go-treeshake test` does the same while running your tests.
* The plan lists, per root cause, the types found, whether the result is precise and the forward
  analysis' upper bound (`reflect_triggers`).

Known limits: the provenance walk does not consider reflection or unsafe writes into cells whose address
is not taken in the code (hence the safety nets). Iterators such as `reflect.Type.Methods()` are
attributed to the receivers at their call sites.

## Identical code folding (`-icf`)

The compiler emits many functions with the same machine code: a wrapper for each `defer`
(`F.deferwrap1`, 706 identical copies in a large program), generic functions instantiated for types of
the same shape, accessors and marshalling code generated per message type. The linker keeps every
one. In the patched linker, at the end of dead code elimination (`gotreeshakeICF`):

* **What must be equal.** Two functions fold when their code, their relocations (offset, size, type,
  addend), their argument and frame sizes, funcID and flags, the frame table (pcsp), the pcdata and
  funcdata the runtime uses (stack maps, stack objects, unsafe points, open-coded defers) are equal,
  and every relocation target is the same symbol or folds too. That last condition is reached by
  partition refinement: classes start from a hash of the content and are split until the targets'
  classes agree. Line tables, the inline tree and the argument information are not compared: they
  only change what tracebacks show.
* **What is excluded.** The runtime and its low-level packages (the linker and the runtime find some of
  their functions by name), the FIPS 140 module and functions it references (its code is checked as
  linked), special funcIDs, cgo exports. Only amd64 and arm64 executables (not shared libraries, plugins,
  dynamic linking). With external linking, the relocations handed to the host linker name symbols of
  the symbol table, where the copies have no entry: `extreloc` (cmd/link/internal/ld/data.go) is
  wrapped to name the function kept instead (same address).
* **How.** A copy stays reachable and references to it are not rewritten: rewriting means converting
  the referring symbols to external symbols, which loses the flags of the object file (an itab is no
  longer laid out as an itab, a type descriptor no longer in typelinks; the first version did this and
  `rpcdemo` failed with "*reflect.rtype, not *reflect.rtype (types from different scopes)"). Instead the
  copies leave the function lists after `linksetup` (so they get no code, no entry in the function
  table and no debug information) and take the address and section of the function kept after
  `textaddress` (`gotreeshakeICFAlias`), so every reference resolves there. Metadata only the copies
  use is not laid out. If the text is large enough for trampolines, a call to a copy, whose address is
  unknown at that point, gets a trampoline, which resolves to the function kept as well.

The final build always uses the patched linker for this; the analysis rounds do not fold. Measured
(darwin/arm64, Go 1.27.3, with and without `-no-icf`):

| program | binary (`-no-icf`) | functions folded | smaller by |
|---|---:|---:|---:|
| cli | 3.56 MB | 129 | 40 KB (1.1%) |
| rpcdemo | 4.37 MB | 157 | 75 KB (1.7%) |
| httpjson | 9.72 MB | 524 | 196 KB (2.0%) |

## Third-party modules

The go command refuses overlays of files beneath `GOMODCACHE`. Before the analysis, go-treeshake
lists the packages of the build (and, for `go-treeshake test`, of the tested packages) and copies
those that come from the module cache to `<user cache dir>/go-treeshake/mods/<module>@<version>/`
(shared by all runs, since module versions are immutable). A separate `go.mod` with version-specific
`replace` directives points the build at the copies (`-modfile`; your `go.mod` and `go.sum` are not
touched), and the copies can be rewritten like your own code. The `-toolexec` shim then removes the
traces of the copies:

* the compiler's and assembler's `-trimpath` rewrites map file names back to the module cache (or to
  `module@version` with `-trimpath`), so panics, `runtime.Caller` and DWARF show the usual paths
* the module information given to the linker (`modinfo` in its importcfg) is restored: each dependency
  appears with its version and the checksum from `go.sum`, without replacement

so `go version -m` and `runtime/debug.ReadBuildInfo` report exactly what a normal build reports
(checked by `scripts/verify-deps.sh`, which also compares the programs' output). The tool IDs of the
build cache include a hash of the go-treeshake executable, so these objects never mix with normal
builds. Workspaces, explicit `-mod`/`-modfile` and vendoring are left alone; `-no-deps` disables it.

The linker escapes package paths in symbol names (`gopkg.in/yaml.v3` is `gopkg.in/yaml%2ev3`).
go-treeshake decodes them when reading the graph; before that, variables of such packages looked absent
from the binary and could be removed although used (found by `go-treeshake test` on go-treeshake
itself, whose plan file writer uses yaml.v3).

## Plan file

```yaml
fmt: false                    # only explicit choices are stored
initializers:
  - id: 'main: var unusedRE'
    action: remove            # default; set keep to opt out
    file: main.go:68
    warnings:
      - 'may panic: calls regexp.MustCompile'
    targets: [js/wasm, linux/amd64]
  - id: 'os: var Stdin'
    action: remove
    file: $GOROOT/src/os/file.go:72
    targets: [js/wasm, linux/amd64]
not_removable:                # regenerated on every run: why others are kept
  - id: 'encoding/base32: var HexEncoding'
    reason: 'encoding/base32.HexEncoding is read by kept initializer (encoding/json/v2: var encodedLenBase32Hex)'
```

* `go-treeshake plan` writes it, `go-treeshake build -plan go-treeshake.yaml` follows it. New candidates are
  appended with `remove`; `keep` set by you is preserved. Entries are matched by id, so one file serves
  several targets.
* `fmt:`, `template:`, `reflect:` and `runtime:` are stored only when chosen explicitly. Precedence:
  flags given on the command line, then the plan, then the defaults.
* `//go-treeshake:keep` above a declaration opts it out in your own code.
* `warnings` mark initializers that validate something at start-up: an explicit `panic` in the
  initializer, or a call to a `Must*` helper (`template.Must`, `regexp.MustCompile`, ...). Removing them
  also removes the panic for invalid constants. Incidental panics deep in libraries (negative lengths,
  ...) are not reported. `go-treeshake test` adds `verified:` for deterministic initializers once the
  original program initialized successfully.
* With the reflection allowlist the plan also has `reflect_extra_types` (types you add) and
  `reflect_triggers` (regenerated).
* When the template specialization applies, `go-treeshake plan` measures the extra cost of each kept name
  by relinking without it (`template_name_costs`; a few hundred bytes of noise come from section alignment).

## What keeps the bytes (`bloat`)

The graph dump has every reachable symbol with its size and every relocation, so it answers "what
would go if this were not referenced" without building variants. `bloat` computes the dominator tree
(Cooper, Harvey and Kennedy's iterative algorithm) from a virtual root above the linker's roots:
the retained size of a symbol is its own size plus that of every symbol it dominates. A package's
retained size is what becomes unreachable when no symbol outside it references it (one reachability
pass per package, in parallel). Weak relocations do not keep their target and are not followed.
Function metadata (pc tables, funcdata such as `gclocals·…` and stack objects) is marked reachable by
the linker as auxiliary symbols of the function rather than through relocations; the dump records
these as `aux` edges, so that metadata is counted with its function (without them, 0.89 MB of
testdata/cli looked unreferenced). bss takes no space in the file and counts zero.

The keep-all-methods fallback of reflection is not an edge: `bloat` reports the methods kept only by
it (`R` in the dump) and what only they retain, and `go-treeshake plan` measures template names by
building (`template_name_costs`).

wasmshake's `bloat` command (twiggy-style dominators for wasm) suggested this. Its large reductions
come from removing code that profiling runs did not execute (fail-stop with a trap), which
go-treeshake does not do; its static techniques are already covered for Go binaries: indirect calls
are pruned by method name and signature by the linker, and the wasm data section already omits runs
of zeros.

The other ideas were measured with the graph (go-treeshake output, darwin/arm64; percentages of the
symbol bytes `bloat` counts):

| idea | hello | cli | httpjson | rpcdemo | bacon |
|---|---:|---:|---:|---:|---:|
| identical code folding (same code after masking pc-relative immediates, same relocation targets; with each function's exclusive metadata, function table entry and name) | 0.2% | 1.5% | 2.9% | 1.9% | 3.8% (1.1 MB) |
| build-time evaluation of initializers (removes init functions and what only they call; what they store stays referenced) | | 1.6% | 1.2% | 11.7% (before the fix below) | 2.9% |
| methods reachable only through method tables and not in the VTA call graph (x/tools `callgraph/vta`; reflection is not modeled, so an upper bound) | | 2.0% | 4.1% | 2.2% | 3.5% (1.0 MB) |

Folding mostly finds compiler-generated `deferwrap` functions (706 copies of one 112-byte body in bacon)
and protobuf accessors; it would change function names in tracebacks and `runtime.FuncForPC`. The large
rpcdemo figure for build-time evaluation was an analysis imprecision instead: `net/rpc: var debug`
(`template.Must(...Parse(debugText))`) was kept as "writes strconv.ErrSyntax", because the results of a
call returning `(*NumberNode, error)` were merged, so the node looked like it could point to the error.
Summaries now record what each result points to directly, per result (`RetParamAt`, `RetGlobalsAt`,
`RetGlobalsDeepAt`), and what a result reaches only through objects the callee created is represented
by a fresh object per result holding what the arguments reach. rpcdemo went from -48.6% to -54.0%.

## Working on binaries alone (`inspect`, `patch`)

Without the sources (`internal/binfmt`):

* ELF / PE / Mach-O: symbols (sizes derived from the next symbol where the format has none), and the
  **init order and functions** decoded from `go:main.inittasks` and `go:runtime.inittasks` (PIE
  through `R_*_RELATIVE`).
* Reference recovery: RIP-relative operands and calls on amd64 (x86asm); ADRP+ADD/LDR/STR, ADR, BL/B and
  literal loads on arm64; pointer scanning of data. From that, the bytes reachable only through each init
  function are estimated.
* wasm: function names from the name section, sizes from the code section, and a `call` graph from the
  decoded instructions (data has no symbols in wasm, so only totals).
* `patch`: points the inittask slot of the given init functions at an existing empty function
  (`runtime.mapinitnoop`, ...), keeping the order of the other init functions and all relocations (PE
  base relocations, ELF PIE RELA, Mach-O rebase). Verified by running ELF and PIE binaries; Mach-O with
  chained fixups and wasm are not supported.

**Making a file smaller from the binary alone is not possible**: without relocation information code
and data cannot be moved. `patch` only saves work and allocations at start-up. References encoded as
32-bit offsets (method tables of type descriptors) are not recovered, so `inspect`'s estimate is for
diagnosis only. To reduce size, use `go-treeshake build`. Assembly output (`-S`) is not used: the graph the
linker builds from the compiler's objects is more precise and simpler to obtain. Run-time profiles are
used through `GODEBUG=inittrace=1` (`go-treeshake inittrace`).

## Safety

* Two pillars: the **effect analysis** (may it go?) and the **linker post-check** (is everything it
  wrote really unreferenced?). The latter covers every reference that appears as a relocation: function
  values, interfaces, linkname, assembly.
* Remaining risks:
  * an assumption of the knowledge base ("modeled", "harmless") is wrong
  * an initializer that would panic no longer panics (a broken program would start; behavior changes)
  * code that reads memory at computed addresses through unsafe
* Never modified: the runtime, `internal/runtime/*`, files processed by cgo, the FIPS 140 module
  (unless `-fips-inits`), and, with `-no-deps`, dependencies in the module cache (the go command refuses such overlays;
  vendor them to include them). `-exclude` adds more.
* The final binary is linked by the standard toolchain, except with the reflection allowlist (including
  `-reflect-allow`), which uses the patched linker: built from your GOROOT, with one additional check in
  the method-marking condition.
* The generated overlay stays in the `-work` directory (`overlay.json` and the rewritten sources) for
  review.

## Repository layout

```
cmd/go-treeshake          CLI (also the toolexec shim)
internal/toolchain    building the patched linker, running go build
internal/graph        reachability graph, live / dead variables, dominator tree and retained sizes (bloat)
internal/purity       SSA effect analysis and the standard library knowledge base
internal/analyze      rounds, rewriting, post-check
internal/fmtspec      fmt specialization
internal/tmplspec     text/template MethodByName specialization
internal/reflflow     receiver types of reflective lookups (forward flow + backward provenance)
internal/reflecttrace reflect instrumentation and the run-time error message
internal/rtprune      runtime pruning (constant-folding hooks of features that cannot be enabled)
internal/startup      end-of-initialization marker, start-up system calls (strace)
internal/testrun      go-treeshake test
internal/plan         plan file (YAML)
internal/binfmt       ELF/PE/Mach-O/wasm reading, inittasks, disassembly, patching
internal/inittrace    GODEBUG=inittrace=1 summary
testdata/             programs used for verification (testdata/apptests for go-treeshake test)
test/stdsweep/        standard library blank-import sweep and its reports
scripts/verify.sh     builds and compares outputs on Linux
scripts/cross.sh      cross-target sizes and wasm runs (Node.js)
```
