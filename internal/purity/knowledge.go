package purity

import (
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// Knowledge holds hand-written facts about the standard library that the
// deterministic analysis cannot derive (or derives too conservatively).
//
// Three kinds of facts exist:
//
//   - Benign globals: package state whose mutation is not observable as a
//     program behavior change (caches, pools, lazily-filled tables).
//   - Opaque functions: functions whose bodies are not analyzed; they are
//     assumed to only read/write memory reachable from their arguments.
//   - Call-site models: functions whose effect depends on the arguments at a
//     particular call site (fmt.Sprintf is pure when its operands have no
//     String/Error/Format methods with side effects).
type Knowledge struct {
	BenignGlobalPrefixes []string
	OpaquePrefixes       []string // function name prefixes
	UnknownFuncs         map[string]string
	OpaqueFuncs          map[string]bool
	// SyscallPrefixes are entry points into the OS (or the JS host); calling
	// them is an observable effect unless the wrapper is in ReadOnlyFuncs.
	SyscallPrefixes []string
	// ReadOnlyFuncs only query OS state (or have effects confined to a
	// newly created object nobody else can see). They are treated as
	// opaque: effects limited to their arguments.
	ReadOnlyFuncs map[string]string
	// AssumeFalse lists package-level bool variables ("pkg.Name") known to
	// be false whenever the program runs, by a promise the user made (for
	// example crypto/internal/fips140.Enabled with -fips-inits). Code only
	// reachable through a branch taken when one of them is true is not
	// analyzed.
	AssumeFalse map[string]string
}

// DefaultKnowledge returns the built-in knowledge base for the Go standard
// library.
func DefaultKnowledge() *Knowledge {
	return &Knowledge{
		BenignGlobalPrefixes: []string{
			"runtime.", "internal/runtime/", "internal/sync.", "sync.",
			"internal/godebug.", "reflect.", "unique.", "internal/abi.",
			"fmt.ppFree", "math/rand.", "math/rand/v2.",
			// Lazily computed caches that are refilled on demand.
			"encoding/json.fieldCache", "encoding/json.encoderCache",
		},
		OpaquePrefixes: []string{
			"runtime.", "(*runtime.", "(runtime.",
			"internal/runtime/", "(*internal/runtime/",
			"internal/abi.", "(*internal/abi.", "(internal/abi.",
			"internal/bytealg.", "internal/cpu.",
			"sync/atomic.", "(*sync/atomic.",
			"internal/sync.", "(*internal/sync.",
			"(*sync.Mutex).", "(*sync.RWMutex).", "(*sync.WaitGroup).",
			"(*sync.Pool).", "(*sync.Map).", "(*sync.Cond).",
			"sync.runtime_Sem", "sync.runtime_notifyList", "sync.runtime_canSpin", "sync.runtime_doSpin",
			"sync.runtime_nanotime", "sync.runtime_rand", "sync.throw", "sync.fatal",
			"reflect.", "(reflect.", "(*reflect.",
			"internal/reflectlite.", "(*internal/reflectlite.", "(internal/reflectlite.",
			"unique.Make", "internal/godebug.", "(*internal/godebug.",
			"syscall.Getenv", "syscall.Environ", "os.Getenv", "os.LookupEnv", "os.Environ",
			"syscall.runtime_envs", "os.runtime_args", "syscall.runtime_envs",
			"internal/chacha8rand.", "(*internal/chacha8rand.",
			"math/rand/v2.", "math/rand.",
			"time.Now", "time.runtimeNano", "time.now",
			// Location lookups may load the local zone lazily (reading
			// /etc/localtime or $ZONEINFO once, cached behind a sync.Once);
			// nothing observable happens.
			"(*time.Location).get", "time.initLocal",
		},
		UnknownFuncs: map[string]string{
			"runtime.GOMAXPROCS":               "changes scheduler",
			"runtime.GC":                       "forces GC",
			"runtime.LockOSThread":             "thread state",
			"runtime.UnlockOSThread":           "thread state",
			"runtime.Goexit":                   "goroutine exit",
			"runtime.Gosched":                  "scheduling",
			"runtime.Breakpoint":               "trap",
			"runtime.SetBlockProfileRate":      "profiling",
			"runtime.SetMutexProfileFraction":  "profiling",
			"runtime.SetCPUProfileRate":        "profiling",
			"(reflect.Value).Call":             "reflective call",
			"(reflect.Value).CallSlice":        "reflective call",
			"reflect.MakeFunc":                 "reflective call",
			"os.Exit":                          "exit",
			"syscall.Exit":                     "exit",
			"sync.runtime_registerPoolCleanup": "registers GC hook",
		},
		SyscallPrefixes: []string{
			"syscall.Syscall", "syscall.RawSyscall", "syscall.rawSyscall", "syscall.rawVforkSyscall",
			"syscall.syscall", "syscall.rawsyscall", "syscall.SyscallN", "syscall.runtime_entersyscall",
			"internal/runtime/syscall/", "internal/syscall/unix.syscall", "internal/syscall/windows.",
			// golang.org/x/sys enters the OS only through functions without
			// a Go body (assembly, or go:linkname to syscall and the
			// runtime), which BodylessModel treats as unknown; the rest of
			// the module is ordinary Go code and is analyzed.
			"syscall/js.", "(syscall/js.", "(*syscall/js.",
			"syscall.fd_", "syscall.path_", "syscall.proc_", "syscall.sock_", "syscall.random_get",
		},
		ReadOnlyFuncs: map[string]string{
			"syscall.Fstat":                     "fstat(2) only reads",
			"syscall.Stat":                      "stat(2) only reads",
			"syscall.Lstat":                     "lstat(2) only reads",
			"syscall.Statfs":                    "statfs(2) only reads",
			"syscall.Fstatfs":                   "fstatfs(2) only reads",
			"syscall.Uname":                     "uname(2) only reads",
			"golang.org/x/sys/unix.Stat":        "stat(2) only reads",
			"golang.org/x/sys/unix.Lstat":       "lstat(2) only reads",
			"golang.org/x/sys/unix.Fstat":       "fstat(2) only reads",
			"golang.org/x/sys/unix.Statfs":      "statfs(2) only reads",
			"golang.org/x/sys/unix.Fstatfs":     "fstatfs(2) only reads",
			"golang.org/x/sys/unix.Uname":       "uname(2) only reads",
			"golang.org/x/sys/unix.Getpagesize": "read only",
			"syscall.Getpid":                    "read only",
			"syscall.Getppid":                   "read only",
			"syscall.Getuid":                    "read only",
			"syscall.Geteuid":                   "read only",
			"syscall.Getgid":                    "read only",
			"syscall.Getegid":                   "read only",
			"syscall.Getpagesize":               "read only",
			"syscall.Getrlimit":                 "read only",
			"internal/syscall/unix.IsNonblock":  "fcntl(F_GETFL) only reads",
			"internal/syscall/unix.Fcntl":       "used for F_GETFL in os.NewFile",
			// os.NewFile wraps an existing descriptor: it fstat()s it,
			// may register it with the netpoller and sets a cleanup. None
			// of it is observable if the *File is never used.
			"os.NewFile": "wraps existing fd; effects confined to the new *File",
			// os.Getwd may stat "." and $PWD, call getcwd(2), or walk up
			// the tree opening directories read-only to find the name;
			// its only write is to its own cache of the result.
			"os.Getwd": "only reads the file system (and caches the result)",
		},
		AssumeFalse: map[string]string{},
	}
}

// AssumeFIPSDisabled records the -fips-inits promise: the program never
// runs in FIPS 140 mode, so crypto/internal/fips140.Enabled is always false.
// The FIPS self-tests (CAST, PCT) and the module integrity check all return
// early when it is.
func (k *Knowledge) AssumeFIPSDisabled() {
	k.AssumeFalse["crypto/internal/fips140.Enabled"] = "-fips-inits: never run with GODEBUG=fips140=on"
}

// Reachable returns the blocks of fn reachable from its entry when the
// variables of AssumeFalse are false, or nil if that is every block.
func (k *Knowledge) Reachable(fn *ssa.Function) map[*ssa.BasicBlock]bool {
	if len(k.AssumeFalse) == 0 || len(fn.Blocks) == 0 {
		return nil
	}
	// falseSucc returns the successor taken when b's condition is one
	// of the variables (possibly negated), or nil.
	falseSucc := func(b *ssa.BasicBlock) *ssa.BasicBlock {
		if len(b.Instrs) == 0 {
			return nil
		}
		ifi, ok := b.Instrs[len(b.Instrs)-1].(*ssa.If)
		if !ok {
			return nil
		}
		cond, neg := ifi.Cond, false
		for {
			u, ok := cond.(*ssa.UnOp)
			if !ok || u.Op != token.NOT {
				break
			}
			cond, neg = u.X, !neg
		}
		load, ok := cond.(*ssa.UnOp)
		if !ok || load.Op != token.MUL {
			return nil
		}
		g, ok := load.X.(*ssa.Global)
		if !ok {
			return nil
		}
		if _, ok := k.AssumeFalse[GlobalName(g)]; !ok {
			return nil
		}
		if neg {
			return b.Succs[0]
		}
		return b.Succs[1]
	}
	seen := map[*ssa.BasicBlock]bool{}
	pruned := false
	stack := []*ssa.BasicBlock{fn.Blocks[0]}
	if fn.Recover != nil {
		stack = append(stack, fn.Recover)
	}
	for len(stack) > 0 {
		b := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[b] {
			continue
		}
		seen[b] = true
		succs := b.Succs
		if s := falseSucc(b); s != nil {
			succs, pruned = []*ssa.BasicBlock{s}, true
		}
		stack = append(stack, succs...)
	}
	if !pruned {
		return nil
	}
	return seen
}

func hasPrefix(s string, ps []string) bool {
	for _, p := range ps {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// Benign reports whether writes to g are unobservable.
func (k *Knowledge) Benign(g *ssa.Global) bool {
	return hasPrefix(GlobalName(g), k.BenignGlobalPrefixes)
}

// BenignName is Benign for a "pkg.Name" string.
func (k *Knowledge) BenignName(name string) bool {
	return hasPrefix(name, k.BenignGlobalPrefixes)
}

func opaque(fn *ssa.Function) *Summary {
	s := newSummary(fn)
	s.Opaque = true
	for i, p := range fn.Params {
		if hasPointers(p.Type()) {
			s.WritesParam[i] = true
			s.WritesParamDeep[i] = true
			s.RetParam[i] = true
		}
	}
	return s
}

// Model returns a hand-written summary for fn, or nil to analyze its body.
func (k *Knowledge) Model(a *Analyzer, fn *ssa.Function) *Summary {
	name := FuncName(fn)
	if why, ok := k.UnknownFuncs[name]; ok {
		s := newSummary(fn)
		s.Unknown = why
		return s
	}
	switch name {
	case "(*sync.Once).Do":
		// Writes the Once, calls f once.
		s := newSummary(fn)
		s.WritesParam[0] = true
		s.WritesParamDeep[0] = true
		s.CallsParam[1] = true
		return s
	case "sync.OnceFunc", "sync.OnceValue", "sync.OnceValues":
		// Returns a closure; calling it is a dynamic call, analyzed at
		// that point (and normally impossible to resolve). Creating it is pure.
		s := newSummary(fn)
		s.RetParam[0] = true
		return s
	case "runtime.SetFinalizer", "runtime.AddCleanup", "runtime.KeepAlive":
		// Registering a finalizer on an object nobody can reach is
		// unobservable; registration only touches runtime tables.
		s := newSummary(fn)
		s.Opaque = true
		return s
	}
	if _, ok := k.ReadOnlyFuncs[name]; ok {
		return opaque(fn)
	}
	if hasPrefix(name, k.SyscallPrefixes) {
		s := newSummary(fn)
		s.Unknown = "system call " + name
		return s
	}
	if k.OpaqueFuncs[name] || hasPrefix(name, k.OpaquePrefixes) {
		return opaque(fn)
	}
	return nil
}

// BodylessModel summarizes a function without a Go body (assembly or
// go:linkname declarations).
func (k *Knowledge) BodylessModel(fn *ssa.Function) *Summary {
	name := FuncName(fn)
	pkg := ""
	if fn.Pkg != nil {
		pkg = fn.Pkg.Pkg.Path()
	} else if fn.Object() != nil && fn.Object().Pkg() != nil {
		pkg = fn.Object().Pkg().Path()
	}
	lname := strings.ToLower(name)
	switch {
	case pkg == "syscall" || strings.HasPrefix(pkg, "internal/syscall") || strings.HasPrefix(pkg, "golang.org/x/sys") || strings.HasPrefix(pkg, "vendor/golang.org/x/sys"),
		strings.Contains(lname, "register"), strings.Contains(lname, "hook"),
		strings.Contains(lname, "poll"), strings.Contains(lname, "signal"):
		s := newSummary(fn)
		s.Unknown = "bodyless function " + name
		return s
	}
	return opaque(fn)
}

// CallSiteModel lets the knowledge base handle a call specially. It returns
// true if the call has been fully accounted for.
func (k *Knowledge) CallSiteModel(fa *funcAnalysis, callee *ssa.Function, c *ssa.CallCommon, args []locset, result ssa.Value) bool {
	switch FuncName(callee) {
	case "(*sync.Once).Do":
		return lazyInitModel(fa, c, args)
	case "fmt.Sprintf", "fmt.Sprint", "fmt.Sprintln", "fmt.Errorf",
		"fmt.Appendf", "fmt.Append", "fmt.Appendln":
		return fmtModel(fa, c, args, result)
	case "fmt.Sscan", "fmt.Sscanln", "fmt.Sscanf":
		return sscanModel(fa, c, args, result)
	}
	return false
}

// sscanModel: scanning a string reads only the string (and the format) and
// writes through the operands, calling their Scan methods if they have one.
// Operands of interface type (dynamic type unknown) are not modeled.
func sscanModel(fa *funcAnalysis, c *ssa.CallCommon, args []locset, result ssa.Value) bool {
	if len(c.Args) == 0 {
		return false
	}
	operands, ok := varargsOperands(c.Args[len(c.Args)-1])
	if !ok {
		return false
	}
	for _, op := range operands {
		if types.IsInterface(op.Type()) {
			return false
		}
	}
	all := locset{}
	for _, l := range args {
		all.addAll(fa.reach(l))
	}
	for _, op := range operands {
		fa.write(fa.reach(fa.loc(op)), "scan")
		if fn := fa.a.lookupMethod(op.Type(), "Scan"); fn != nil {
			fa.applyIndirect(fn, nil, all)
		}
	}
	if result != nil {
		// (n int, err error): the error is new.
		fa.flow(result, locset{obj{k: kFresh, site: result}: {}})
	}
	return true
}

// fmtModel: formatting into a fresh buffer is pure except for the methods
// fmt may call on its operands (Error, String, Format, GoString) and the
// internal printer pool (benign). We find the operands by tracing the
// variadic []any argument to the stores that filled it.
func fmtModel(fa *funcAnalysis, c *ssa.CallCommon, args []locset, result ssa.Value) bool {
	if len(c.Args) == 0 {
		return false
	}
	va := c.Args[len(c.Args)-1]
	operands, ok := varargsOperands(va)
	if !ok {
		// A forwarded []any (fmt.Sprintf(format, args...)): every operand
		// is an interface of unknown dynamic type, treated below like any
		// interface operand.
		if !isAnySlice(va.Type()) {
			return false
		}
		operands = nil
	}
	all := locset{}
	for _, l := range args {
		all.addAll(fa.reach(l))
	}
	for _, op := range operands {
		t := op.Type()
		if types.IsInterface(t) {
			// Dynamic type unknown. By convention Error/String/Format
			// methods do not have side effects (they may cache their own
			// result); resolving them over every implementation in the
			// program would make any Errorf("%w", err) unanalyzable.
			continue
		}
		for _, m := range []string{"Error", "String", "Format", "GoString"} {
			if fn := fa.a.lookupMethod(t, m); fn != nil {
				fa.applyIndirect(fn, nil, all)
			}
		}
	}
	if result != nil {
		site := obj{k: kFresh, site: result}
		fa.flow(result, locset{site: {}})
		fa.storeInto(locset{site: {}}, all) // Errorf("%w") keeps the operand
	}
	return true
}

func isAnySlice(t types.Type) bool {
	sl, ok := t.Underlying().(*types.Slice)
	if !ok {
		return false
	}
	it, ok := sl.Elem().Underlying().(*types.Interface)
	return ok && it.Empty()
}

// varargsOperands recovers the values boxed into a variadic []any argument.
func varargsOperands(v ssa.Value) ([]ssa.Value, bool) {
	if c, ok := v.(*ssa.Const); ok && c.IsNil() {
		return nil, true
	}
	sl, ok := v.(*ssa.Slice)
	if !ok {
		return nil, false
	}
	alloc, ok := sl.X.(*ssa.Alloc)
	if !ok {
		return nil, false
	}
	var out []ssa.Value
	for _, ref := range *alloc.Referrers() {
		if ref == sl {
			continue
		}
		ia, ok := ref.(*ssa.IndexAddr)
		if !ok {
			return nil, false
		}
		for _, r2 := range *ia.Referrers() {
			st, ok := r2.(*ssa.Store)
			if !ok || st.Addr != ia {
				return nil, false
			}
			if mi, ok := st.Val.(*ssa.MakeInterface); ok {
				out = append(out, mi.X)
			} else {
				out = append(out, st.Val) // already an interface
			}
		}
	}
	return out, true
}

func (a *Analyzer) methodImpls(t types.Type, name string) []*ssa.Function {
	iface, ok := t.Underlying().(*types.Interface)
	if !ok {
		return nil
	}
	if a.runtimeTs == nil {
		a.runtimeTs = a.Prog.RuntimeTypes()
	}
	key := "fmt:" + types.TypeString(t, nil) + "." + name
	if fns, ok := a.impls[key]; ok {
		return fns
	}
	var fns []*ssa.Function
	for _, rt := range a.runtimeTs {
		if types.IsInterface(rt) || !types.Implements(rt, iface) {
			continue
		}
		if fn := a.lookupMethod(rt, name); fn != nil {
			fns = append(fns, fn)
		}
	}
	a.impls[key] = fns
	return fns
}

// lookupMethod returns the concrete method name of t, or nil.
func (a *Analyzer) lookupMethod(t types.Type, name string) *ssa.Function {
	sel := a.Prog.MethodSets.MethodSet(t).Lookup(nil, name)
	if sel == nil {
		return nil
	}
	return a.Prog.MethodValue(sel)
}

// lazyInitModel: once.Do(f) on a Once stored in package state is lazy
// initialization of a cache. Its writes to package state are benign: any
// code that needs the cache goes through the same Once and recomputes it.
// Other effects of f (I/O, unknown calls) still count.
func lazyInitModel(fa *funcAnalysis, c *ssa.CallCommon, args []locset) bool {
	if len(args) != 2 || len(args[0]) == 0 {
		return false
	}
	for o := range args[0] {
		if o.k != kGlobal {
			return false
		}
	}
	saved := map[*ssa.Global]bool{}
	for g := range fa.s.WritesGlobals {
		saved[g] = true
	}
	fa.invokeValue(c.Args[1], locset{})
	fa.s.WritesGlobals = saved
	return true
}
