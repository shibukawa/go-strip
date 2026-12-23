// Package purity implements a flow-insensitive, field-insensitive effect
// analysis over SSA. For each function it computes which package-level
// variables it may read or write (transitively), which parameters it may write
// through, and whether it does something the analysis cannot model (channel
// operations, goroutines, unresolvable dynamic calls, I/O via unknown
// assembly, ...).
//
// The goal is to decide whether a package initializer can be deleted without
// observable change: it may only write variables that nothing else reads.
//
// Purely deterministic analysis is too conservative for real code (fmt writes
// to a sync.Pool, the runtime touches its own globals, reflection uses caches,
// assembly has no body). Those cases are covered by the hand-written models
// in knowledge.go.
package purity

import (
	"fmt"
	"go/types"
	"os"
	"sort"
	"strings"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

type objKind uint8

const (
	kFresh   objKind = iota // memory allocated by this function (or by a callee on its behalf)
	kParam                  // memory reachable from parameter i (fld 0: what it points to directly; 1: anything further)
	kFreeVar                // memory reachable from closure free variable i
	kGlobal                 // package-level variable g
	kUnknown                // anything
)

// obj is an abstract memory object.
type obj struct {
	k    objKind
	i    int
	g    *ssa.Global
	site any // allocation site for kFresh
	// fld distinguishes the top-level fields of fresh objects (0 = the
	// whole object). Deeper nesting is merged into the top-level field so
	// that the abstraction stays finite. For kParam, fld 1 is the memory
	// reachable from the parameter beyond the object it points to.
	fld int
}

func (o obj) base() obj { o.fld = 0; return o }

var unknownObj = obj{k: kUnknown}

type locset map[obj]struct{}

func (s locset) add(o obj) bool {
	if _, ok := s[o]; ok {
		return false
	}
	s[o] = struct{}{}
	return true
}

func (s locset) addAll(t locset) bool {
	changed := false
	for o := range t {
		if s.add(o) {
			changed = true
		}
	}
	return changed
}

// Summary describes the effects of calling a function.
type Summary struct {
	Fn *ssa.Function

	WritesGlobals map[*ssa.Global]bool
	ReadsGlobals  map[*ssa.Global]bool
	WritesParam   []bool // indexed like fn.Params (receiver first)
	// WritesParamDeep[i]: the writes through parameter i may reach beyond
	// the object it points to (p.next.x = 1, not only p.x = 1). Otherwise
	// the caller only has to consider the object it passed written, not
	// everything reachable from it.
	WritesParamDeep []bool
	WritesFreeVar   []bool
	CallsParam      []bool // invokes the function value passed as param i
	CallsFreeVar    []bool
	// RetParam[i]: the result may point directly into memory reachable
	// from param i (not only through objects the function created; those
	// hold what the arguments reach, see applyCallee).
	RetParam   []bool
	RetFreeVar []bool // result may point into memory reachable from free var i
	// RetGlobals: the result may point directly into the global's memory;
	// RetGlobalsDeep: memory reachable from the result may (a superset).
	RetGlobals     map[*ssa.Global]bool
	RetGlobalsDeep map[*ssa.Global]bool
	// RetParamAt and RetGlobalsAt are RetParam and RetGlobals per result,
	// for functions with several results: of (n *NumberNode, err error),
	// only err may be strconv.ErrSyntax. Nil for a single result.
	RetParamAt       [][]bool
	RetGlobalsAt     []map[*ssa.Global]bool
	RetGlobalsDeepAt []map[*ssa.Global]bool
	// Unknown, if non-empty, means the function may do anything; it is the
	// reason (for diagnostics).
	Unknown string
	// Opaque is set for summaries that come from the knowledge base rather
	// than from the body. Their global reads are not modeled.
	Opaque bool
	// OpaqueCalls lists opaque functions called (transitively). The caller
	// may use another source (the linker graph) to approximate their reads.
	OpaqueCalls map[*ssa.Function]bool
}

func newSummary(fn *ssa.Function) *Summary {
	s := &Summary{
		Fn:              fn,
		WritesGlobals:   map[*ssa.Global]bool{},
		ReadsGlobals:    map[*ssa.Global]bool{},
		RetGlobals:      map[*ssa.Global]bool{},
		RetGlobalsDeep:  map[*ssa.Global]bool{},
		OpaqueCalls:     map[*ssa.Function]bool{},
		WritesParam:     make([]bool, len(fn.Params)),
		WritesParamDeep: make([]bool, len(fn.Params)),
		CallsParam:      make([]bool, len(fn.Params)),
		RetParam:        make([]bool, len(fn.Params)),
		WritesFreeVar:   make([]bool, len(fn.FreeVars)),
		CallsFreeVar:    make([]bool, len(fn.FreeVars)),
		RetFreeVar:      make([]bool, len(fn.FreeVars)),
	}
	if n := fn.Signature.Results().Len(); n > 1 {
		for range n {
			s.RetParamAt = append(s.RetParamAt, make([]bool, len(fn.Params)))
			s.RetGlobalsAt = append(s.RetGlobalsAt, map[*ssa.Global]bool{})
			s.RetGlobalsDeepAt = append(s.RetGlobalsDeepAt, map[*ssa.Global]bool{})
		}
	}
	return s
}

// size is a monotone measure used to detect fixpoint convergence.
func (s *Summary) size() int {
	n := len(s.WritesGlobals) + len(s.ReadsGlobals) + len(s.RetGlobals) + len(s.RetGlobalsDeep) + len(s.OpaqueCalls)
	for _, m := range s.RetGlobalsAt {
		n += len(m)
	}
	for _, m := range s.RetGlobalsDeepAt {
		n += len(m)
	}
	for _, bs := range s.RetParamAt {
		for _, b := range bs {
			if b {
				n++
			}
		}
	}
	for _, bs := range [][]bool{s.WritesParam, s.WritesParamDeep, s.WritesFreeVar, s.CallsParam, s.CallsFreeVar, s.RetParam, s.RetFreeVar} {
		for _, b := range bs {
			if b {
				n++
			}
		}
	}
	if s.Unknown != "" {
		n += 1 << 20
	}
	return n
}

func (s *Summary) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s:", s.Fn)
	if s.Unknown != "" {
		fmt.Fprintf(&b, " UNKNOWN(%s)", s.Unknown)
	}
	b.WriteString(" writes=[")
	b.WriteString(globalNames(s.WritesGlobals))
	b.WriteString("] reads=[")
	b.WriteString(globalNames(s.ReadsGlobals))
	b.WriteString("]")
	return b.String()
}

func globalNames(m map[*ssa.Global]bool) string {
	var ns []string
	for g := range m {
		ns = append(ns, GlobalName(g))
	}
	sort.Strings(ns)
	return strings.Join(ns, " ")
}

// GlobalName returns "pkgpath.Name" for a global.
func GlobalName(g *ssa.Global) string {
	if g.Pkg == nil {
		return g.Name()
	}
	return g.Pkg.Pkg.Path() + "." + g.Name()
}

// FuncName returns a linker-style name for diagnostics and knowledge matching,
// e.g. "fmt.Sprintf" or "sync.(*Once).Do".
func FuncName(fn *ssa.Function) string {
	return fn.String()
}

// Analyzer computes and caches summaries.
type Analyzer struct {
	Prog *ssa.Program
	K    *Knowledge

	sums   map[*ssa.Function]*Summary
	inProg map[*ssa.Function]bool
	// users[f] are the functions whose summaries used f's; stack is the
	// chain of summaries being computed; provisional functions used a
	// partial summary (recursion) and must be recomputed.
	users       map[*ssa.Function]map[*ssa.Function]bool
	stack       []*ssa.Function
	provisional map[*ssa.Function]bool
	impls       map[string][]*ssa.Function
	runtimeTs   []types.Type

	// MayRun, if set, reports whether a function can run in the program
	// (it is in the binary or reachable from code that is). Stores in
	// functions that cannot run are ignored when resolving calls of
	// function-valued fields.
	MayRun      func(*ssa.Function) bool
	fieldFuncs  map[*types.Var][]ssa.Value
	fieldsBuilt bool
	// retFuncs caches returnedFuncs.
	retFuncs map[*ssa.Function]*retFuncsResult
}

type retFuncsResult struct {
	fns  []*ssa.Function
	ok   bool
	done bool // false while being computed (recursion: not resolved)
}

// NewAnalyzer creates an analyzer for prog.
func NewAnalyzer(prog *ssa.Program, k *Knowledge) *Analyzer {
	return &Analyzer{
		Prog:        prog,
		K:           k,
		sums:        map[*ssa.Function]*Summary{},
		inProg:      map[*ssa.Function]bool{},
		users:       map[*ssa.Function]map[*ssa.Function]bool{},
		provisional: map[*ssa.Function]bool{},
		impls:       map[string][]*ssa.Function{},
	}
}

// Summarize returns the (fixpoint) summary of fn.
//
// Summaries are computed depth first. A call that reaches a function still
// being computed (recursion) gets its partial summary; the functions that saw
// it are marked provisional and recomputed afterwards, and so are, when a
// summary grows, the callers that used it, until nothing changes. (This used
// to recompute every summary known so far, which was quadratic on large
// programs.)
func (a *Analyzer) Summarize(fn *ssa.Function) *Summary {
	s := a.summarize(fn)
	if len(a.provisional) == 0 {
		return s
	}
	work := make([]*ssa.Function, 0, len(a.provisional))
	queued := map[*ssa.Function]bool{}
	for f := range a.provisional {
		work = append(work, f)
		queued[f] = true
	}
	a.provisional = map[*ssa.Function]bool{}
	for steps := 0; len(work) > 0 && steps < 1_000_000; steps++ {
		f := work[len(work)-1]
		work = work[:len(work)-1]
		delete(queued, f)
		old := a.sums[f]
		if old.Unknown != "" || old.Fn.Blocks == nil {
			continue // final: nothing can be added
		}
		ns := a.computeTracked(f)
		a.sums[f] = ns
		if ns.size() != old.size() {
			for caller := range a.users[f] {
				if !queued[caller] {
					queued[caller] = true
					work = append(work, caller)
				}
			}
		}
	}
	a.provisional = map[*ssa.Function]bool{}
	return a.sums[fn]
}

func (a *Analyzer) summarize(fn *ssa.Function) *Summary {
	if n := len(a.stack); n > 0 {
		caller := a.stack[n-1]
		u := a.users[fn]
		if u == nil {
			u = map[*ssa.Function]bool{}
			a.users[fn] = u
		}
		u[caller] = true
	}
	if s, ok := a.sums[fn]; ok {
		if a.inProg[fn] {
			// Recursion: everything on the stack above fn used a
			// partial summary.
			for i := len(a.stack) - 1; i >= 0; i-- {
				a.provisional[a.stack[i]] = true
				if a.stack[i] == fn {
					break
				}
			}
		}
		return s
	}
	// Optimistic placeholder for recursion.
	a.sums[fn] = newSummary(fn)
	a.inProg[fn] = true
	s := a.computeTracked(fn)
	a.sums[fn] = s
	delete(a.inProg, fn)
	return s
}

// computeTracked computes fn's summary, recording which summaries it uses.
func (a *Analyzer) computeTracked(fn *ssa.Function) *Summary {
	a.stack = append(a.stack, fn)
	s := a.compute(fn)
	a.stack = a.stack[:len(a.stack)-1]
	return s
}

func (a *Analyzer) compute(fn *ssa.Function) *Summary {
	if m := a.K.Model(a, fn); m != nil {
		return m
	}
	if fn.Blocks == nil {
		return a.K.BodylessModel(fn)
	}
	fa := &funcAnalysis{a: a, fn: fn, s: newSummary(fn), locs: map[ssa.Value]locset{}, contents: map[obj]locset{}, fields: map[obj][]obj{}}
	fa.run()
	return fa.s
}

type funcAnalysis struct {
	a        *Analyzer
	fn       *ssa.Function
	s        *Summary
	locs     map[ssa.Value]locset
	contents map[obj]locset
	// parts: per-component locations of tuple-valued call results whose
	// callee summary has them (Summary.RetParamAt); Extract uses them.
	parts   map[ssa.Value][]locset
	fields  map[obj][]obj // base object -> field objects seen
	changed bool
	cur     ssa.Instruction
}

func (fa *funcAnalysis) unknown(format string, args ...any) {
	if fa.s.Unknown == "" {
		fa.s.Unknown = fmt.Sprintf(format, args...)
	}
}

func hasPointers(t types.Type) bool {
	switch t := t.Underlying().(type) {
	case *types.Basic:
		return t.Kind() == types.UnsafePointer
	case *types.Struct:
		for i := 0; i < t.NumFields(); i++ {
			if hasPointers(t.Field(i).Type()) {
				return true
			}
		}
		return false
	case *types.Array:
		return hasPointers(t.Elem())
	case *types.Tuple:
		for i := 0; i < t.Len(); i++ {
			if hasPointers(t.At(i).Type()) {
				return true
			}
		}
		return false
	case *types.TypeParam:
		return true
	}
	return true
}

// loc returns the abstract objects v may point to.
func (fa *funcAnalysis) loc(v ssa.Value) locset {
	if s, ok := fa.locs[v]; ok {
		return s
	}
	s := locset{}
	fa.locs[v] = s
	switch v := v.(type) {
	case *ssa.Parameter:
		if hasPointers(v.Type()) {
			for i, p := range fa.fn.Params {
				if p == v {
					s.add(obj{k: kParam, i: i})
				}
			}
		}
	case *ssa.FreeVar:
		for i, p := range fa.fn.FreeVars {
			if p == v {
				s.add(obj{k: kFreeVar, i: i})
			}
		}
	case *ssa.Global:
		s.add(obj{k: kGlobal, g: v})
	case *ssa.Alloc, *ssa.MakeSlice, *ssa.MakeMap, *ssa.MakeChan, *ssa.MakeClosure:
		s.add(obj{k: kFresh, site: v})
	case *ssa.Const, *ssa.Function, *ssa.Builtin:
		// no memory
	}
	return s
}

// contentsOf returns what may be stored inside o.
func (fa *funcAnalysis) contentsOf(o obj) locset {
	if o.k == kParam {
		o.fld = 1
		return locset{o: {}}
	}
	if o.k != kFresh {
		return locset{o: {}}
	}
	if o.fld == 0 {
		// The whole object: everything stored in any of its fields.
		out := locset{}
		out.addAll(fa.cell(o))
		for _, f := range fa.fields[o] {
			out.addAll(fa.cell(f))
		}
		return out
	}
	out := locset{}
	out.addAll(fa.cell(o))
	out.addAll(fa.cell(o.base()))
	return out
}

// cell returns the exact storage set for o (used for stores).
func (fa *funcAnalysis) cell(o obj) locset {
	c, ok := fa.contents[o]
	if !ok {
		c = locset{}
		fa.contents[o] = c
		if o.fld != 0 {
			b := o.base()
			fa.fields[b] = append(fa.fields[b], o)
		}
	}
	return c
}

// fieldOf returns the locations of field f of the objects in s.
func (fa *funcAnalysis) fieldOf(s locset, f int) locset {
	out := locset{}
	for o := range s {
		if o.k == kFresh && o.fld == 0 {
			o.fld = f + 1
		}
		out.add(o)
	}
	return out
}

// reach returns the transitive closure of objects reachable from s.
func (fa *funcAnalysis) reach(s locset) locset {
	out := locset{}
	var stack []obj
	for o := range s {
		if out.add(o) {
			stack = append(stack, o)
		}
	}
	for len(stack) > 0 {
		o := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for c := range fa.contentsOf(o) {
			if out.add(c) {
				stack = append(stack, c)
			}
		}
	}
	return out
}

func (fa *funcAnalysis) flow(dst ssa.Value, src locset) {
	if !mayCarryAddress(dst.Type()) {
		// A float extracted from (float64, error) does not point to
		// what the error does.
		return
	}
	if fa.loc(dst).addAll(src) {
		fa.changed = true
	}
}

func (fa *funcAnalysis) storeInto(objs locset, val locset) {
	for o := range objs {
		if o.k == kFresh {
			if fa.cell(o).addAll(val) {
				fa.changed = true
			}
		}
	}
}

func (fa *funcAnalysis) write(objs locset, what string) {
	for o := range objs {
		switch o.k {
		case kFresh:
		case kParam:
			fa.s.WritesParam[o.i] = true
			if o.fld != 0 {
				fa.s.WritesParamDeep[o.i] = true
			}
		case kFreeVar:
			fa.s.WritesFreeVar[o.i] = true
		case kGlobal:
			if !fa.s.WritesGlobals[o.g] && debugWrite != "" && strings.Contains(GlobalName(o.g), debugWrite) {
				fmt.Fprintf(os.Stderr, "go-treeshake debug: %s writes %s (%s) at %v: %v\n", fa.fn, GlobalName(o.g), what, fa.fn.Prog.Fset.Position(fa.cur.Pos()), fa.cur)
			}
			fa.s.WritesGlobals[o.g] = true
		case kUnknown:
			fa.unknown("%s through unknown pointer", what)
		}
	}
}

func (fa *funcAnalysis) read(objs locset) {
	for o := range objs {
		if o.k == kGlobal {
			fa.s.ReadsGlobals[o.g] = true
		}
	}
}

func (fa *funcAnalysis) load(addr locset) locset {
	fa.read(addr)
	out := locset{}
	for o := range addr {
		out.addAll(fa.contentsOf(o))
	}
	return out
}

// returningBlocks returns the blocks from which a normal return is
// reachable. Blocks that can only end in a panic are excluded: their effects
// cannot be observed by code that runs after the initializer completed
// normally (the program dies, barring recover). Initializers that may panic
// are flagged separately ("may panic" warnings) for the user to decide.
func returningBlocks(fn *ssa.Function) map[*ssa.BasicBlock]bool {
	ok := map[*ssa.BasicBlock]bool{}
	var stack []*ssa.BasicBlock
	for _, b := range fn.Blocks {
		if len(b.Instrs) > 0 {
			if _, isRet := b.Instrs[len(b.Instrs)-1].(*ssa.Return); isRet {
				ok[b] = true
				stack = append(stack, b)
			}
		}
	}
	for len(stack) > 0 {
		b := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, p := range b.Preds {
			if !ok[p] {
				ok[p] = true
				stack = append(stack, p)
			}
		}
	}
	// Deferred calls and recover blocks run on panics too; keep them.
	if fn.Recover != nil {
		ok[fn.Recover] = true
	}
	return ok
}

func (fa *funcAnalysis) run() {
	live := returningBlocks(fa.fn)
	if reach := fa.a.K.Reachable(fa.fn); reach != nil {
		for b := range live {
			if !reach[b] {
				delete(live, b)
			}
		}
	}
	for iter := 0; iter < 30; iter++ {
		fa.changed = false
		for _, b := range fa.fn.Blocks {
			if !live[b] {
				continue
			}
			for _, instr := range b.Instrs {
				fa.instr(instr)
				if fa.s.Unknown != "" {
					return
				}
			}
		}
		if !fa.changed {
			break
		}
	}
	// Results.
	for _, b := range fa.fn.Blocks {
		if !live[b] {
			continue
		}
		for _, instr := range b.Instrs {
			if r, ok := instr.(*ssa.Return); ok {
				for idx, v := range r.Results {
					// What the result points to directly. Memory
					// reachable only through objects this function
					// created (newChain returning &ChainNode{Node: n})
					// is covered at the call site: the result object
					// is fresh there and holds everything reachable
					// from the arguments, and RetGlobalsDeep.
					direct := fa.loc(v)
					for o := range direct {
						switch o.k {
						case kParam:
							fa.s.RetParam[o.i] = true
							if fa.s.RetParamAt != nil {
								fa.s.RetParamAt[idx][o.i] = true
							}
						case kGlobal:
							fa.s.RetGlobals[o.g] = true
							if fa.s.RetGlobalsAt != nil {
								fa.s.RetGlobalsAt[idx][o.g] = true
							}
						}
					}
					for o := range fa.reach(direct) {
						switch o.k {
						case kGlobal:
							fa.s.RetGlobalsDeep[o.g] = true
							if fa.s.RetGlobalsDeepAt != nil {
								fa.s.RetGlobalsDeepAt[idx][o.g] = true
							}
						case kFreeVar:
							fa.s.RetFreeVar[o.i] = true
						case kUnknown:
							fa.unknown("returns untracked memory")
						}
					}
				}
			}
		}
	}
}

// debugWrite (GOTREESHAKE_DEBUG_WRITE) prints where writes to matching globals
// originate.
var debugWrite = os.Getenv("GOTREESHAKE_DEBUG_WRITE")

func (fa *funcAnalysis) instr(instr ssa.Instruction) {
	fa.cur = instr
	switch in := instr.(type) {
	case *ssa.Store:
		addr := fa.loc(in.Addr)
		fa.write(addr, "store")
		fa.storeInto(addr, fa.loc(in.Val))
	case *ssa.MapUpdate:
		m := fa.loc(in.Map)
		fa.write(m, "map update")
		v := locset{}
		v.addAll(fa.loc(in.Key))
		v.addAll(fa.loc(in.Value))
		fa.storeInto(m, v)
	case *ssa.UnOp:
		switch in.Op.String() {
		case "*":
			fa.flow(in, fa.load(fa.loc(in.X)))
		case "<-":
			fa.chanOp(fa.loc(in.X), nil, in)
		}
	case *ssa.FieldAddr:
		fa.flow(in, fa.fieldOf(fa.loc(in.X), in.Field))
	case *ssa.IndexAddr:
		fa.flow(in, fa.loc(in.X))
	case *ssa.Field:
		fa.flow(in, fa.fieldOf(fa.loc(in.X), in.Field))
	case *ssa.Index:
		fa.flow(in, fa.loc(in.X))
	case *ssa.Slice:
		fa.flow(in, fa.loc(in.X))
	case *ssa.Lookup:
		if _, isMap := in.X.Type().Underlying().(*types.Map); isMap {
			fa.flow(in, fa.load(fa.loc(in.X)))
		}
	case *ssa.ChangeType:
		fa.flow(in, fa.loc(in.X))
	case *ssa.Convert:
		fa.flow(in, fa.loc(in.X))
	case *ssa.MultiConvert:
		fa.flow(in, fa.loc(in.X))
	case *ssa.ChangeInterface:
		fa.flow(in, fa.loc(in.X))
	case *ssa.SliceToArrayPointer:
		fa.flow(in, fa.loc(in.X))
	case *ssa.TypeAssert:
		fa.flow(in, fa.loc(in.X))
	case *ssa.Extract:
		if ps, ok := fa.parts[in.Tuple]; ok && in.Index < len(ps) {
			fa.flow(in, ps[in.Index])
		} else {
			fa.flow(in, fa.loc(in.Tuple))
		}
	case *ssa.MakeInterface:
		fa.flow(in, fa.loc(in.X))
		fa.flow(in, locset{obj{k: kFresh, site: in}: {}})
	case *ssa.MakeClosure:
		self := obj{k: kFresh, site: in}
		fa.loc(in).add(self)
		for _, b := range in.Bindings {
			if fa.cell(self).addAll(fa.loc(b)) {
				fa.changed = true
			}
		}
	case *ssa.Phi:
		for _, e := range in.Edges {
			fa.flow(in, fa.loc(e))
		}
	case *ssa.Range:
		fa.flow(in, fa.loc(in.X))
	case *ssa.Next:
		if !in.IsString {
			fa.flow(in, fa.load(fa.loc(in.Iter)))
		}
	case *ssa.Call:
		fa.call(in.Common(), in)
	case *ssa.Defer:
		fa.call(in.Common(), nil)
	case *ssa.Go:
		// The goroutine's effects are those of a call; whether it runs
		// before or after the unit returns does not matter when the
		// whole unit is removed.
		fa.call(in.Common(), nil)
	case *ssa.Send:
		fa.chanOp(fa.loc(in.Chan), fa.loc(in.X), nil)
	case *ssa.Select:
		for _, st := range in.States {
			var sent locset
			if st.Dir == types.SendOnly {
				sent = fa.loc(st.Send)
			}
			fa.chanOp(fa.loc(st.Chan), sent, nil)
		}
		fa.receivedValue(in)
	case *ssa.Alloc, *ssa.MakeSlice, *ssa.MakeMap, *ssa.MakeChan:
		fa.loc(in.(ssa.Value))
	case *ssa.Panic, *ssa.Return, *ssa.If, *ssa.Jump, *ssa.RunDefers, *ssa.DebugRef, *ssa.BinOp:
	}
}

// argLocs returns locs for each argument (receiver first for invokes).
func (fa *funcAnalysis) argLocs(c *ssa.CallCommon) []locset {
	var out []locset
	if c.IsInvoke() {
		out = append(out, fa.loc(c.Value))
	}
	for _, a := range c.Args {
		out = append(out, fa.loc(a))
	}
	return out
}

func (fa *funcAnalysis) call(c *ssa.CallCommon, result ssa.Value) {
	args := fa.argLocs(c)
	// Passing a global's address to a callee counts as reading it.
	for _, l := range args {
		fa.read(l)
	}
	if b, ok := c.Value.(*ssa.Builtin); ok {
		fa.builtin(b, c, args, result)
		return
	}
	if c.IsInvoke() {
		impls := fa.a.Implementations(c)
		if impls == nil {
			fa.unknown("unresolvable interface call %s.%s", c.Value.Type(), c.Method.Name())
			return
		}
		for _, callee := range impls {
			fa.applyCallee(callee, nil, c, args, result)
		}
		return
	}
	switch v := c.Value.(type) {
	case *ssa.Function:
		fa.applyCallee(v, nil, c, args, result)
	case *ssa.MakeClosure:
		fa.applyCallee(v.Fn.(*ssa.Function), v, c, args, result)
	case *ssa.Parameter:
		for i, p := range fa.fn.Params {
			if p == v {
				fa.s.CallsParam[i] = true
			}
		}
		fa.dynamicResult(args, result)
	case *ssa.FreeVar:
		for i, p := range fa.fn.FreeVars {
			if p == v {
				fa.s.CallsFreeVar[i] = true
			}
		}
		fa.dynamicResult(args, result)
	case *ssa.UnOp:
		// A captured function variable: resolved where the closure is
		// created (see applyCallee).
		if fv, ok := v.X.(*ssa.FreeVar); ok && v.Op.String() == "*" {
			if _, resolved := localFuncValues(v); !resolved {
				for i, p := range fa.fn.FreeVars {
					if p == fv {
						fa.s.CallsFreeVar[i] = true
					}
				}
				fa.dynamicResult(args, result)
				return
			}
		}
		// Calling an element of a slice parameter, e.g. functional
		// options: func New(opts ...Option) { for _, o := range opts { o(x) } }.
		// Resolved at the caller like a called parameter.
		if i, ok := paramSliceElem(fa.fn, v); ok {
			fa.s.CallsParam[i] = true
			fa.dynamicResult(args, result)
			return
		}
		if fa.callField(v.X, c, args, result) {
			return
		}
		// Calling a function value loaded from a local variable, e.g. a
		// recursive closure: var f func(); f = func() { ... f() ... }.
		if fns, ok := localFuncValues(v); ok {
			for _, fv := range fns {
				switch fv := fv.(type) {
				case *ssa.Function:
					fa.applyCallee(fv, nil, c, args, result)
				case *ssa.MakeClosure:
					fa.applyCallee(fv.Fn.(*ssa.Function), fv, c, args, result)
				}
			}
			return
		}
		fa.unknown("dynamic call of %s", c.Value)
	case *ssa.Field:
		if fa.callField(v, c, args, result) {
			return
		}
		fa.unknown("dynamic call of %s", c.Value)
	case *ssa.Call:
		if fa.callFactoryResult(v, c, args, result) {
			return
		}
		if fa.callFuncSet(v, c, args, result) {
			return
		}
		fa.unknown("dynamic call of %s", c.Value)
	case *ssa.Phi:
		if fa.callFuncSet(v, c, args, result) {
			return
		}
		fa.unknown("dynamic call of %s", c.Value)
	default:
		fa.unknown("dynamic call of %s", c.Value)
	}
}

// callFuncSet resolves a call of a function value that is one of a known
// set of functions (see funcSet).
func (fa *funcAnalysis) callFuncSet(v ssa.Value, c *ssa.CallCommon, args []locset, result ssa.Value) bool {
	fns, ok := fa.a.funcSet(v)
	if !ok {
		return false
	}
	for _, fn := range fns {
		fa.applyCallee(fn, nil, c, args, result)
	}
	return true
}

// funcSet returns the functions a function value can be, when it is built
// only from function constants, nil, phis, and calls returning such values:
// the state machine of text/template/parse,
//
//	state := lexText
//	for state != nil { state = state(l) }
//
// where every state function returns the next state (a function constant,
// nil, or the result of a helper returning nil). The results of dynamic
// calls are over-approximated by everything the candidates can return, until
// nothing changes. It returns false if any part of the value is something
// else (a closure, a load, a parameter...).
func (a *Analyzer) funcSet(v ssa.Value) ([]*ssa.Function, bool) {
	set := map[*ssa.Function]bool{}
	visited := map[ssa.Value]bool{}
	dynamic := false
	var walk func(v ssa.Value) bool
	walk = func(v ssa.Value) bool {
		switch v := v.(type) {
		case *ssa.Function:
			set[v] = true
			return true
		case *ssa.Const:
			return v.IsNil()
		case *ssa.ChangeType:
			return walk(v.X)
		case *ssa.Phi:
			if visited[v] {
				return true
			}
			visited[v] = true
			for _, e := range v.Edges {
				if !walk(e) {
					return false
				}
			}
			return true
		case *ssa.Call:
			if visited[v] {
				return true
			}
			visited[v] = true
			if v.Call.IsInvoke() {
				return false
			}
			if _, ok := v.Type().Underlying().(*types.Signature); !ok {
				return false
			}
			if callee, ok := v.Call.Value.(*ssa.Function); ok {
				fns, ok := a.returnedFuncs(callee)
				for _, f := range fns {
					set[f] = true
				}
				return ok
			}
			// A call of the function value itself: its results are
			// added below.
			dynamic = true
			return walk(v.Call.Value)
		}
		return false
	}
	if !walk(v) {
		return nil, false
	}
	for changed := dynamic; changed; {
		changed = false
		for f := range set {
			fns, ok := a.returnedFuncs(f)
			if !ok {
				return nil, false
			}
			for _, g := range fns {
				if !set[g] {
					set[g] = true
					changed = true
				}
			}
		}
	}
	out := make([]*ssa.Function, 0, len(set))
	for f := range set {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out, true
}

// returnedFuncs returns the functions fn can return (see funcSet); fn must
// return a single function value.
func (a *Analyzer) returnedFuncs(fn *ssa.Function) ([]*ssa.Function, bool) {
	if a.retFuncs == nil {
		a.retFuncs = map[*ssa.Function]*retFuncsResult{}
	}
	if r, ok := a.retFuncs[fn]; ok {
		return r.fns, r.ok && r.done
	}
	r := &retFuncsResult{}
	a.retFuncs[fn] = r
	if fn.Blocks == nil || fn.Signature.Results().Len() != 1 {
		r.done = true
		return nil, false
	}
	set := map[*ssa.Function]bool{}
	r.ok = true
	for _, b := range fn.Blocks {
		if len(b.Instrs) == 0 {
			continue
		}
		ret, isRet := b.Instrs[len(b.Instrs)-1].(*ssa.Return)
		if !isRet {
			continue
		}
		fns, ok := a.funcSet(ret.Results[0])
		if !ok {
			r.ok = false
			break
		}
		for _, f := range fns {
			set[f] = true
		}
	}
	if r.ok {
		for f := range set {
			r.fns = append(r.fns, f)
		}
		sort.Slice(r.fns, func(i, j int) bool { return r.fns[i].String() < r.fns[j].String() })
	}
	r.done = true
	return r.fns, r.ok
}

// callField resolves a call of a function stored in an unexported struct
// field (x.f() with f func()): the callees are the functions stored into that
// field anywhere in the program by code that can run. Unexported fields cannot
// be set through reflection. It returns false when the call is not of that
// form or a stored value is not a known function.
func (fa *funcAnalysis) callField(v ssa.Value, c *ssa.CallCommon, args []locset, result ssa.Value) bool {
	f := fieldVar(v)
	if f == nil || f.Exported() {
		return false
	}
	vals, ok := fa.a.fieldStores(f)
	if !ok {
		return false
	}
	var callees []*ssa.Function
	for _, sv := range vals {
		switch sv := sv.(type) {
		case *ssa.Function:
			callees = append(callees, sv)
		case *ssa.MakeClosure:
			// The closure was created elsewhere: allowed when it does
			// not touch what it captured.
			fn := sv.Fn.(*ssa.Function)
			s := fa.a.summarize(fn)
			if s.Unknown != "" {
				fa.unknown("calls %s (stored in field %s): %s", fn, f.Name(), s.Unknown)
				return true
			}
			for _, bs := range [][]bool{s.WritesFreeVar, s.CallsFreeVar, s.RetFreeVar} {
				for _, b := range bs {
					if b {
						return false
					}
				}
			}
			callees = append(callees, fn)
		case *ssa.Const:
			if !sv.IsNil() {
				return false
			}
		default:
			return false
		}
	}
	for _, fn := range callees {
		fa.applyCallee(fn, nil, c, args, result)
	}
	return true
}

// fieldVar returns the struct field a function value is loaded from:
// *(&x.f) or x.f.
func fieldVar(v ssa.Value) *types.Var {
	var st types.Type
	var idx int
	switch v := v.(type) {
	case *ssa.FieldAddr:
		p, ok := v.X.Type().Underlying().(*types.Pointer)
		if !ok {
			return nil
		}
		st, idx = p.Elem(), v.Field
	case *ssa.Field:
		st, idx = v.X.Type(), v.Field
	default:
		return nil
	}
	s, ok := st.Underlying().(*types.Struct)
	if !ok || idx >= s.NumFields() {
		return nil
	}
	return s.Field(idx).Origin()
}

// fieldStores returns the values stored into field f by functions that may
// run. The second result is false if f's address escapes (it could be
// written through a pointer the index does not see).
func (a *Analyzer) fieldStores(f *types.Var) ([]ssa.Value, bool) {
	if !a.fieldsBuilt {
		a.fieldsBuilt = true
		a.fieldFuncs = map[*types.Var][]ssa.Value{}
		for fn := range ssautil.AllFunctions(a.Prog) {
			if a.MayRun != nil && !a.MayRun(fn) {
				continue
			}
			for _, b := range fn.Blocks {
				for _, instr := range b.Instrs {
					fa, ok := instr.(*ssa.FieldAddr)
					if !ok {
						continue
					}
					fv := fieldVar(fa)
					if fv == nil {
						continue
					}
					if _, isFunc := fv.Type().Underlying().(*types.Signature); !isFunc {
						continue
					}
					for _, ref := range *fa.Referrers() {
						switch r := ref.(type) {
						case *ssa.Store:
							if r.Addr == fa {
								a.fieldFuncs[fv] = append(a.fieldFuncs[fv], r.Val)
							} else {
								a.fieldFuncs[fv] = append(a.fieldFuncs[fv], nil) // address stored
							}
						case *ssa.UnOp, *ssa.DebugRef:
						default:
							a.fieldFuncs[fv] = append(a.fieldFuncs[fv], nil) // address escapes
						}
					}
				}
			}
		}
	}
	vals := a.fieldFuncs[f]
	for _, v := range vals {
		if v == nil {
			return nil, false
		}
	}
	return vals, true
}

// localFuncValues resolves *p where p is a local variable cell (an Alloc,
// possibly captured by closures as a free variable) whose every store is a
// static function or a closure.
func localFuncValues(load *ssa.UnOp) ([]ssa.Value, bool) {
	if load.Op.String() != "*" {
		return nil, false
	}
	var cell *ssa.Alloc
	switch x := load.X.(type) {
	case *ssa.Alloc:
		cell = x
	case *ssa.FreeVar:
		// Find the binding in the parent's MakeClosure.
		fn := x.Parent()
		idx := -1
		for i, fv := range fn.FreeVars {
			if fv == x {
				idx = i
			}
		}
		if idx < 0 || fn.Parent() == nil {
			return nil, false
		}
		for _, b := range fn.Parent().Blocks {
			for _, instr := range b.Instrs {
				if mc, ok := instr.(*ssa.MakeClosure); ok && mc.Fn == fn {
					if a, ok := mc.Bindings[idx].(*ssa.Alloc); ok {
						if cell != nil && cell != a {
							return nil, false
						}
						cell = a
					}
				}
			}
		}
	}
	if cell == nil {
		return nil, false
	}
	var out []ssa.Value
	var visit func(v ssa.Value) bool
	visit = func(v ssa.Value) bool {
		for _, ref := range *v.Referrers() {
			switch r := ref.(type) {
			case *ssa.Store:
				if r.Addr != v {
					return false // the cell's address escapes
				}
				switch r.Val.(type) {
				case *ssa.Function, *ssa.MakeClosure:
					out = append(out, r.Val)
				default:
					if c, ok := r.Val.(*ssa.Const); !ok || !c.IsNil() {
						return false
					}
				}
			case *ssa.UnOp, *ssa.DebugRef:
			case *ssa.MakeClosure:
				// Captured: stores may happen inside the closure.
				for i, b := range r.Bindings {
					if b == v && !visit(r.Fn.(*ssa.Function).FreeVars[i]) {
						return false
					}
				}
			default:
				return false
			}
		}
		return true
	}
	if !visit(cell) || len(out) == 0 {
		return nil, false
	}
	return out, true
}

// dynamicResult handles the dataflow of a call whose callee is decided by the
// caller of this function (param/freevar call): effects are accounted for at
// the caller, here we only make the result conservative.
func (fa *funcAnalysis) dynamicResult(args []locset, result ssa.Value) {
	for _, l := range args {
		fa.write(fa.reach(l), "indirect call argument")
	}
	if result != nil {
		site := obj{k: kFresh, site: result}
		fa.flow(result, locset{site: {}})
		if canHoldPointers(result.Type()) {
			for _, l := range args {
				fa.storeInto(locset{site: {}}, fa.reach(l))
			}
		}
	}
}

// tupleSite is the allocation site standing for what a callee created and
// returned as component i of a tuple result.
type tupleSite struct {
	v ssa.Value
	i int
}

// canHoldPointers reports whether the memory referenced by a value of type t
// can contain pointers (e.g. false for []rune, *int, string).
func canHoldPointers(t types.Type) bool {
	switch u := t.Underlying().(type) {
	case *types.Slice:
		return hasPointers(u.Elem())
	case *types.Pointer:
		return hasPointers(u.Elem())
	case *types.Map:
		return hasPointers(u.Key()) || hasPointers(u.Elem())
	case *types.Chan:
		return hasPointers(u.Elem())
	case *types.Basic:
		return u.Kind() == types.UnsafePointer
	case *types.Tuple:
		for i := 0; i < u.Len(); i++ {
			if canHoldPointers(u.At(i).Type()) {
				return true
			}
		}
		return false
	case *types.Struct, *types.Array:
		return hasPointers(u)
	}
	return true
}

// applyCallee applies the summary of callee at a call site. closure is the
// MakeClosure the callee was created from, if any.
func (fa *funcAnalysis) applyCallee(callee *ssa.Function, closure *ssa.MakeClosure, c *ssa.CallCommon, args []locset, result ssa.Value) {
	if fa.a.K.CallSiteModel(fa, callee, c, args, result) {
		return
	}
	s := fa.a.summarize(callee)
	if s.Unknown != "" {
		fa.unknown("calls %s: %s", callee, s.Unknown)
		return
	}
	fa.mergeGlobals(s)
	all := locset{}
	for i, l := range args {
		r := fa.reach(l)
		all.addAll(r)
		if i < len(s.WritesParam) && s.WritesParam[i] {
			if s.WritesParamDeep[i] {
				fa.write(r, "callee write")
			} else {
				fa.write(l, "callee write")
			}
		}
	}
	// Free variables of a closure callee.
	var bind []locset
	if closure != nil {
		for i, b := range closure.Bindings {
			l := fa.reach(fa.loc(b))
			bind = append(bind, l)
			all.addAll(l)
			if i < len(s.WritesFreeVar) && s.WritesFreeVar[i] {
				fa.write(l, "closure write")
			}
		}
	}
	// Function values the callee invokes.
	callArg := func(v ssa.Value) {
		fa.invokeValue(v, all)
	}
	for i, called := range s.CallsParam {
		if !called {
			continue
		}
		var v ssa.Value
		if c.IsInvoke() {
			if i == 0 {
				fa.unknown("callee invokes its receiver")
				return
			}
			v = c.Args[i-1]
		} else if i < len(c.Args) {
			v = c.Args[i]
		}
		if v == nil {
			fa.unknown("callee calls missing param")
			return
		}
		callArg(v)
	}
	for i, called := range s.CallsFreeVar {
		if !called {
			continue
		}
		if closure == nil || i >= len(closure.Bindings) {
			fa.unknown("calls free variable of unknown closure")
			return
		}
		// The binding is a cell holding the function value: resolve the
		// values stored into it in this (the creating) function.
		if !fa.invokeCell(closure.Bindings[i], all) {
			fa.unknown("closure calls captured function value")
			return
		}
	}
	if result != nil {
		site := obj{k: kFresh, site: result}
		ret := locset{site: {}}
		inner := locset{}
		for i, rp := range s.RetParam {
			if rp && i < len(args) {
				ret.addAll(fa.reach(args[i]))
			}
		}
		for g := range s.RetGlobals {
			ret.add(obj{k: kGlobal, g: g})
		}
		for i, rf := range s.RetFreeVar {
			if !rf {
				continue
			}
			if closure == nil || i >= len(bind) {
				fa.unknown("returns state of an unknown closure")
				return
			}
			ret.addAll(bind[i])
		}
		inner.addAll(all)
		for g := range s.RetGlobals {
			inner.add(obj{k: kGlobal, g: g})
		}
		for g := range s.RetGlobalsDeep {
			inner.add(obj{k: kGlobal, g: g})
		}
		fa.flow(result, ret)
		if s.RetParamAt != nil {
			// Per component: an object of its own standing for what
			// the callee created (holding what the arguments reach and
			// the globals reachable from that result), and what the
			// component may point to directly.
			if fa.parts == nil {
				fa.parts = map[ssa.Value][]locset{}
			}
			ps := fa.parts[result]
			for len(ps) < len(s.RetParamAt) {
				ps = append(ps, locset{})
			}
			fa.parts[result] = ps
			tuple, _ := result.Type().(*types.Tuple)
			for idx := range s.RetParamAt {
				own := obj{k: kFresh, site: tupleSite{result, idx}}
				part := locset{own: {}}
				if tuple != nil && idx < tuple.Len() && canHoldPointers(tuple.At(idx).Type()) {
					contents := locset{}
					contents.addAll(all)
					for g := range s.RetGlobalsDeepAt[idx] {
						contents.add(obj{k: kGlobal, g: g})
					}
					fa.storeInto(locset{own: {}}, contents)
				}
				for i, rp := range s.RetParamAt[idx] {
					if rp && i < len(args) {
						part.addAll(fa.reach(args[i]))
					}
				}
				for g := range s.RetGlobalsAt[idx] {
					part.add(obj{k: kGlobal, g: g})
				}
				for i, rf := range s.RetFreeVar {
					if rf && i < len(bind) {
						part.addAll(bind[i])
					}
				}
				if ps[idx].addAll(part) {
					fa.changed = true
				}
			}
		}
		if canHoldPointers(result.Type()) {
			fa.storeInto(locset{site: {}}, inner)
		}
	}
}

func (fa *funcAnalysis) mergeGlobals(s *Summary) {
	for g := range s.WritesGlobals {
		fa.s.WritesGlobals[g] = true
	}
	for g := range s.ReadsGlobals {
		fa.s.ReadsGlobals[g] = true
	}
	if s.Opaque {
		fa.s.OpaqueCalls[s.Fn] = true
	}
	for f := range s.OpaqueCalls {
		fa.s.OpaqueCalls[f] = true
	}
}

// invokeCell accounts for calling the function stored in local cell v.
func (fa *funcAnalysis) invokeCell(v ssa.Value, argsReach locset) bool {
	cell, ok := v.(*ssa.Alloc)
	if !ok {
		return false
	}
	for _, ref := range *cell.Referrers() {
		switch r := ref.(type) {
		case *ssa.Store:
			if r.Addr != cell {
				return false
			}
			fa.invokeValue(r.Val, argsReach)
		case *ssa.UnOp, *ssa.DebugRef, *ssa.MakeClosure:
		default:
			return false
		}
	}
	return true
}

// invokeValue accounts for a callee invoking the function value v.
func (fa *funcAnalysis) invokeValue(v ssa.Value, argsReach locset) {
	switch fv := v.(type) {
	case *ssa.Function:
		fa.applyIndirect(fv, nil, argsReach)
	case *ssa.MakeClosure:
		fa.applyIndirect(fv.Fn.(*ssa.Function), fv, argsReach)
	case *ssa.Parameter:
		for i, p := range fa.fn.Params {
			if p == fv {
				fa.s.CallsParam[i] = true
			}
		}
	case *ssa.Const:
		if fv.IsNil() {
			return
		}
		fa.unknown("calls const func value")
	case *ssa.ChangeType:
		fa.invokeValue(fv.X, argsReach)
	case *ssa.Call:
		closures, ok := factoryClosures(fv)
		if !ok {
			fa.unknown("callee invokes untracked function value %s", v)
			return
		}
		for _, mc := range closures {
			fa.applyIndirect(mc.Fn.(*ssa.Function), mc, argsReach)
		}
	case *ssa.Slice:
		// Variadic arguments: a slice of a local array whose elements
		// are stored right before the call.
		elems, ok := arrayElems(fv)
		if !ok {
			fa.unknown("callee invokes elements of untracked slice %s", v)
			return
		}
		for _, e := range elems {
			fa.invokeValue(e, argsReach)
		}
	default:
		fa.unknown("callee invokes untracked function value %s", v)
	}
}

func (fa *funcAnalysis) applyIndirect(fn *ssa.Function, closure *ssa.MakeClosure, argsReach locset) {
	s := fa.a.summarize(fn)
	if s.Unknown != "" {
		fa.unknown("indirectly calls %s: %s", fn, s.Unknown)
		return
	}
	fa.mergeGlobals(s)
	for _, w := range s.WritesParam {
		if w {
			fa.write(argsReach, "indirect write")
			break
		}
	}
	if closure != nil {
		for i, b := range closure.Bindings {
			if i < len(s.WritesFreeVar) && s.WritesFreeVar[i] {
				fa.write(fa.reach(fa.loc(b)), "closure write")
			}
		}
	}
	for _, c := range s.CallsParam {
		if c {
			fa.unknown("indirect callee calls its parameter")
		}
	}
	for _, c := range s.CallsFreeVar {
		if c {
			fa.unknown("indirect callee calls captured function value")
		}
	}
}

func (fa *funcAnalysis) builtin(b *ssa.Builtin, c *ssa.CallCommon, args []locset, result ssa.Value) {
	switch b.Name() {
	case "append":
		// May write into the backing array of the first argument.
		fa.write(args[0], "append")
		if result != nil {
			fa.flow(result, args[0])
			fa.flow(result, locset{obj{k: kFresh, site: result}: {}})
			if canHoldPointers(result.Type()) {
				v := locset{}
				for _, l := range args[1:] {
					v.addAll(fa.load(l))
					v.addAll(l)
				}
				fa.storeInto(fa.loc(result), v)
			}
		}
	case "copy":
		fa.write(args[0], "copy")
		fa.storeInto(args[0], fa.load(args[1]))
	case "delete", "clear":
		fa.write(args[0], b.Name())
	case "close":
		fa.write(args[0], "close")
	case "print", "println":
		fa.unknown("print to stderr")
	case "recover":
		if result != nil {
			fa.flow(result, locset{unknownObj: {}})
		}
	case "ssa:wrapnilchk":
		if result != nil {
			fa.flow(result, args[0])
		}
	default:
		// len, cap, min, max, complex, real, imag, panic, unsafe.*
		if result != nil && len(args) > 0 {
			fa.flow(result, args[0])
		}
	}
}

// Implementations resolves an interface method call to all concrete methods
// of run-time types implementing the interface (class hierarchy analysis
// restricted to types that are converted to interfaces somewhere).
func (a *Analyzer) Implementations(c *ssa.CallCommon) []*ssa.Function {
	iface, ok := c.Value.Type().Underlying().(*types.Interface)
	if !ok {
		return nil
	}
	key := types.TypeString(c.Value.Type(), nil) + "." + c.Method.Name()
	if fns, ok := a.impls[key]; ok {
		return fns
	}
	if a.runtimeTs == nil {
		a.runtimeTs = a.Prog.RuntimeTypes()
	}
	fns := []*ssa.Function{}
	for _, t := range a.runtimeTs {
		if types.IsInterface(t) || !types.Implements(t, iface) {
			continue
		}
		sel := a.Prog.MethodSets.MethodSet(t).Lookup(c.Method.Pkg(), c.Method.Name())
		if sel == nil {
			continue
		}
		if fn := a.Prog.MethodValue(sel); fn != nil {
			fns = append(fns, fn)
		}
	}
	a.impls[key] = fns
	return fns
}

// mayCarryAddress reports whether a value of type t can hold an address:
// a pointer-like value, or a uintptr (unsafe pointer arithmetic).
func mayCarryAddress(t types.Type) bool {
	if b, ok := t.Underlying().(*types.Basic); ok && b.Kind() == types.Uintptr {
		return true
	}
	return hasPointers(t)
}

// paramSliceElem reports whether load is *p[i] of a slice parameter p that
// the function only reads elements of; it returns the parameter index.
func paramSliceElem(fn *ssa.Function, load *ssa.UnOp) (int, bool) {
	if load.Op.String() != "*" {
		return 0, false
	}
	ia, ok := load.X.(*ssa.IndexAddr)
	if !ok {
		return 0, false
	}
	p, ok := ia.X.(*ssa.Parameter)
	if !ok {
		return 0, false
	}
	if _, ok := p.Type().Underlying().(*types.Slice); !ok {
		return 0, false
	}
	for _, ref := range *p.Referrers() {
		switch r := ref.(type) {
		case *ssa.IndexAddr:
			for _, rr := range *r.Referrers() {
				if u, ok := rr.(*ssa.UnOp); !ok || u.Op.String() != "*" {
					if _, ok := rr.(*ssa.DebugRef); !ok {
						return 0, false // element stored or its address taken
					}
				}
			}
		case *ssa.Call:
			// len(p) and the like; passing p on lets the callee store.
			if b, ok := r.Call.Value.(*ssa.Builtin); !ok || b.Name() != "len" {
				return 0, false
			}
		case *ssa.DebugRef:
		default:
			return 0, false
		}
	}
	for i, q := range fn.Params {
		if q == p {
			return i, true
		}
	}
	return 0, false
}

// arrayElems returns the values stored into the elements of the local array
// a slice expression is taken of (how variadic arguments are passed).
func arrayElems(s *ssa.Slice) ([]ssa.Value, bool) {
	arr, ok := s.X.(*ssa.Alloc)
	if !ok {
		return nil, false
	}
	// The slice must only be passed to the one call (nobody else may
	// store into it).
	uses := 0
	for _, ref := range *s.Referrers() {
		if _, ok := ref.(*ssa.DebugRef); !ok {
			uses++
		}
	}
	if uses != 1 {
		return nil, false
	}
	var out []ssa.Value
	for _, ref := range *arr.Referrers() {
		switch r := ref.(type) {
		case *ssa.IndexAddr:
			for _, rr := range *r.Referrers() {
				switch st := rr.(type) {
				case *ssa.Store:
					if st.Addr != r {
						return nil, false
					}
					out = append(out, st.Val)
				case *ssa.DebugRef:
				default:
					return nil, false
				}
			}
		case *ssa.DebugRef:
		case *ssa.Slice:
			if r != s {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	return out, true
}

// chanOp accounts for a send (sent != nil) or a receive (recv != nil) on a
// channel. Both change the channel's state, so they are writes: allowed on
// channels created by the unit (or dead state), observable otherwise.
func (fa *funcAnalysis) chanOp(ch locset, sent locset, recv ssa.Value) {
	fa.write(ch, "channel operation")
	if sent != nil {
		fa.storeInto(ch, sent)
	}
	if recv != nil {
		fa.receivedValue(recv)
	}
}

// receivedValue makes a received value conservative: another goroutine may
// have sent anything, so pointers in it are unknown.
func (fa *funcAnalysis) receivedValue(v ssa.Value) {
	if mayCarryAddress(v.Type()) {
		fa.flow(v, locset{unknownObj: {}})
	}
}

// callFactoryResult resolves calling the result of a static call whose
// callee only returns closures over its own parameters, such as iterators:
// for x := range seq(t) { ... } calls seq(t)(yield). The closure's free
// variables are then the arguments of the factory call. (The factory call
// itself was analyzed where it happened.)
func (fa *funcAnalysis) callFactoryResult(fc *ssa.Call, c *ssa.CallCommon, args []locset, result ssa.Value) bool {
	closures, ok := factoryClosures(fc)
	if !ok {
		return false
	}
	for _, mc := range closures {
		fa.applyCallee(mc.Fn.(*ssa.Function), mc, c, args, result)
	}
	return true
}

// maxFactoryDepth bounds how many factories returning the result of another
// factory (strings.SplitSeq -> splitSeq -> func literal) are followed.
const maxFactoryDepth = 4

// factoryClosures returns the closures a call of a factory function can
// return, rebound to the arguments of that call.
func factoryClosures(fc *ssa.Call) ([]*ssa.MakeClosure, bool) {
	return factoryClosuresDepth(fc, 0)
}

func factoryClosuresDepth(fc *ssa.Call, depth int) ([]*ssa.MakeClosure, bool) {
	f := fc.Call.StaticCallee()
	if f == nil || f.Blocks == nil || fc.Call.IsInvoke() {
		return nil, false
	}
	// rebind maps a value of f (a parameter, or a constant) to the
	// corresponding value at the call fc.
	rebind := func(v ssa.Value) (ssa.Value, bool) {
		if c, ok := v.(*ssa.Const); ok {
			return c, true
		}
		p, ok := v.(*ssa.Parameter)
		if !ok {
			p, ok = boxedParam(v)
		}
		if !ok {
			return nil, false // captures the factory's own state
		}
		for i, q := range f.Params {
			if q == p && i < len(fc.Call.Args) {
				return fc.Call.Args[i], true
			}
		}
		return nil, false
	}
	var out []*ssa.MakeClosure
	for _, b := range f.Blocks {
		if len(b.Instrs) == 0 {
			continue
		}
		ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return)
		if !ok {
			continue
		}
		if len(ret.Results) != 1 {
			return nil, false
		}
		rv := ret.Results[0]
		if ct, ok := rv.(*ssa.ChangeType); ok {
			rv = ct.X // func literal converted to iter.Seq and the like
		}
		var mcs []*ssa.MakeClosure
		switch rv := rv.(type) {
		case *ssa.MakeClosure:
			mcs = []*ssa.MakeClosure{rv}
		case *ssa.Call:
			// The result of another factory, called with values of f.
			if depth >= maxFactoryDepth {
				return nil, false
			}
			inner, ok := factoryClosuresDepth(rv, depth+1)
			if !ok {
				return nil, false
			}
			mcs = inner
		default:
			return nil, false
		}
		for _, mc := range mcs {
			bound := &ssa.MakeClosure{Fn: mc.Fn}
			for _, b := range mc.Bindings {
				v, ok := rebind(b)
				if !ok {
					return nil, false
				}
				bound.Bindings = append(bound.Bindings, v)
			}
			out = append(out, bound)
		}
	}
	return out, len(out) > 0
}

// boxedParam recognizes the cell of a captured parameter, new(T) with the
// parameter stored once: effects through the cell are effects on what the
// parameter points to (the cell itself is fresh).
func boxedParam(v ssa.Value) (*ssa.Parameter, bool) {
	a, ok := v.(*ssa.Alloc)
	if !ok || !a.Heap {
		return nil, false
	}
	var p *ssa.Parameter
	for _, ref := range *a.Referrers() {
		switch r := ref.(type) {
		case *ssa.Store:
			q, ok := r.Val.(*ssa.Parameter)
			if r.Addr != a || !ok || p != nil {
				return nil, false
			}
			p = q
		case *ssa.MakeClosure, *ssa.DebugRef:
		default:
			return nil, false
		}
	}
	return p, p != nil
}
