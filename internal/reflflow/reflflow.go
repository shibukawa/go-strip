// Package reflflow computes which concrete types can reach a reflective
// method lookup (reflect.Value.Method/MethodByName, reflect.Type.Method/
// MethodByName with a non-constant argument).
//
// When such a lookup is reachable, the linker keeps every exported method of
// every type that may be stored in an interface, because it cannot know which
// type the reflect.Value or reflect.Type will hold. This package answers that
// question with a whole-program, flow-insensitive type propagation over SSA,
// in the spirit of variable type analysis (VTA):
//
//   - every value whose type can carry a dynamic type (interfaces, reflect.
//     Value, and aggregates containing them) is a node holding a set of types
//   - MakeInterface(x) seeds the type of x
//   - assignments, calls (static, interface via CHA, function values by
//     signature), returns, channels and memory propagate sets
//   - memory is modeled per field (struct type + field), per element type,
//     per global, plus one cell per type for stores/loads through arbitrary
//     pointers; precise reads also see those type-based writes, and
//     type-based reads see everything of that type
//   - reflect is not analyzed; its functions are modeled: TypeOf/ValueOf/
//     Type/Interface pass types through, every other operation (Elem, Field,
//     Index, In, Out, New, ...) yields the structural closure of its inputs
//   - unsafe.Pointer conversions and functions without a Go body exchange
//     types through a single shared cell
//
// The result is the set of receiver types whose methods must be kept. It is
// an over-approximation in practice but not a proof (unsafe tricks or
// reflect.Value.Set into fields are not modeled), which is why go-treeshake lists
// the types in the plan file, lets the user add types, and offers a run-time
// trace to collect the types actually looked up.
package reflflow

import (
	"fmt"
	"go/types"
	"math/bits"
	"os"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
	"golang.org/x/tools/go/types/typeutil"
)

// Trigger is a function performing a reflective method lookup.
type Trigger struct {
	Func  string   // linker symbol name
	Types []string // receiver types whose methods must be kept ("main.T", "*main.T")
	Error string   // non-empty if the analysis could not handle this trigger
	// Precise is false when the provenance walk had to fall back to the
	// (conservative) forward flow result somewhere.
	Precise bool
	// Upper is the number of types found by the forward flow analysis
	// alone (an upper bound, for comparison).
	Upper int
}

// Analyzer holds the propagation state.
type Analyzer struct {
	prog *ssa.Program

	types typeutil.Map // types.Type -> int
	tlist []types.Type

	nodes []*node
	// parent is a union-find over nodes: the nodes of a cycle of flow
	// edges always hold the same types, so they are merged into one
	// (collapseCycles) and share one *node.
	parent       []int
	members      map[int][]int // representative -> other indices sharing its node
	vals         map[ssa.Value]int
	keys         map[string]int
	carrierCache typeutil.Map

	fnsBySig map[string][]*ssa.Function
	runtimeT []types.Type
	impls    map[string][]*ssa.Function
	done     map[*ssa.Function]bool
	unsafe   int
	closures map[int][]int
	// freeVarCell maps a closure's free variable to the local cell bound to
	// it, when every MakeClosure binds the same Alloc.
	freeVarCell map[*ssa.FreeVar]*ssa.Alloc
	// escaped marks precise memory cells whose address is used other than
	// for a direct load or store: they may be accessed through arbitrary
	// pointers, so they are connected to the type-based cells.
	escaped map[int]bool
	// codeEscaped is the subset whose address escapes in the code itself
	// (as opposed to cells reflection might write).
	codeEscaped map[int]bool
	// reflectArgs are nodes passed into package reflect.
	reflectArgs []int
	// invokes are interface calls keyed by receiver node.
	invokes map[int][]*invokeSite
	// setters are (receiver Value node, stored value node) of reflect setters.
	setters [][2]int
	linked  map[[2]int]bool
	// Def-use facts for the backward provenance search.
	argSrc   map[*ssa.Parameter][]ssa.Value
	retSrc   map[string][]ssa.Value // "fn:i" -> returned values
	storeSrc map[int][]ssa.Value    // precise cell -> stored values
	callees  map[*ssa.Call][]*ssa.Function
	subCache map[ssa.Value]*prov
	// recording collects sources of edges added during propagation so
	// their existing types can be re-sent.
	recording bool
	recorded  []recordedEdge
	// Budget limits the number of (node, type) facts the flow may derive
	// (0: DefaultBudget). Huge programs where interface values carry
	// thousands of types would otherwise need tens of GB; the caller then
	// does without the allowlist (stock linker behavior).
	Budget      int
	facts       int
	exceeded    bool
	labels      map[int]string // debugging (GOTREESHAKE_REFLFLOW_EXPLAIN)
	reportedEsc map[int]bool
}

type node struct {
	types   typeSet
	out     []int
	closure []int // targets receiving the structural closure of this node
	outSet  map[int]bool
	closSet map[int]bool
}

// recordedEdge is an edge (or invoke site) added while propagating; the
// types already at its source are sent along it once.
type recordedEdge struct {
	from, to int
	kind     byte // 'o' flow edge, 'c' closure edge, 'i' invoke site
}

// New creates an analyzer for prog (which must be built).
func New(prog *ssa.Program) *Analyzer {
	a := &Analyzer{prog: prog, vals: map[ssa.Value]int{}, keys: map[string]int{}, impls: map[string][]*ssa.Function{}, done: map[*ssa.Function]bool{}}
	if os.Getenv("GOTREESHAKE_REFLFLOW_EXPLAIN") != "" {
		a.labels = map[int]string{}
	}
	a.unsafe = a.key("unsafe")
	a.invokes = map[int][]*invokeSite{}
	a.argSrc = map[*ssa.Parameter][]ssa.Value{}
	a.retSrc = map[string][]ssa.Value{}
	a.storeSrc = map[int][]ssa.Value{}
	a.callees = map[*ssa.Call][]*ssa.Function{}
	return a
}

func (a *Analyzer) typeID(t types.Type) int {
	if v := a.types.At(t); v != nil {
		return v.(int)
	}
	id := len(a.tlist)
	a.tlist = append(a.tlist, t)
	a.types.Set(t, id)
	return id
}

func (a *Analyzer) newNode() int {
	a.nodes = append(a.nodes, &node{})
	a.parent = append(a.parent, len(a.nodes)-1)
	return len(a.nodes) - 1
}

// find returns the representative of n's merged node.
func (a *Analyzer) find(n int) int {
	r := n
	for a.parent[r] != r {
		r = a.parent[r]
	}
	for a.parent[n] != r {
		a.parent[n], n = r, a.parent[n]
	}
	return r
}

// collapseCycles merges the strongly connected components of the flow
// edges (Tarjan's algorithm, iteratively): at the fixed point every node of
// a cycle holds the same types, so one set suffices.
func (a *Analyzer) collapseCycles() {
	n := len(a.nodes)
	index := make([]int32, n)
	low := make([]int32, n)
	onStack := make([]bool, n)
	for i := range index {
		index[i] = -1
	}
	var stack []int
	type frame struct{ v, i int }
	var call []frame
	next := int32(0)
	var sccs [][]int
	for root := 0; root < n; root++ {
		if a.find(root) != root || index[root] >= 0 {
			continue
		}
		call = append(call[:0], frame{root, 0})
		index[root], low[root] = next, next
		next++
		stack = append(stack, root)
		onStack[root] = true
		for len(call) > 0 {
			f := &call[len(call)-1]
			out := a.nodes[f.v].out
			if f.i < len(out) {
				w := a.find(out[f.i])
				f.i++
				if index[w] < 0 {
					index[w], low[w] = next, next
					next++
					stack = append(stack, w)
					onStack[w] = true
					call = append(call, frame{w, 0})
				} else if onStack[w] && index[w] < low[f.v] {
					low[f.v] = index[w]
				}
				continue
			}
			v := f.v
			call = call[:len(call)-1]
			if len(call) > 0 {
				if p := call[len(call)-1].v; low[v] < low[p] {
					low[p] = low[v]
				}
			}
			if low[v] == index[v] {
				var scc []int
				for {
					w := stack[len(stack)-1]
					stack = stack[:len(stack)-1]
					onStack[w] = false
					scc = append(scc, w)
					if w == v {
						break
					}
				}
				if len(scc) > 1 {
					sccs = append(sccs, scc)
				}
			}
		}
	}
	for _, scc := range sccs {
		r := scc[0]
		for _, m := range scc[1:] {
			if m < r {
				r = m
			}
		}
		for _, m := range scc {
			if m != r {
				a.merge(m, r)
			}
		}
	}
}

// merge folds node m into r (both representatives).
func (a *Analyzer) merge(m, r int) {
	nm, nr := a.nodes[m], a.nodes[r]
	a.parent[m] = r
	if nm == nr {
		return
	}
	a.facts -= nm.types.len() + nr.types.len()
	nr.types.or(&nm.types)
	a.facts += nr.types.len() // shared now: counted once
	for _, to := range nm.out {
		if nr.outSet == nil {
			nr.outSet = map[int]bool{}
		}
		if !nr.outSet[to] {
			nr.outSet[to] = true
			nr.out = append(nr.out, to)
		}
	}
	for _, to := range nm.closure {
		if nr.closSet == nil {
			nr.closSet = map[int]bool{}
		}
		if !nr.closSet[to] {
			nr.closSet[to] = true
			nr.closure = append(nr.closure, to)
		}
	}
	if sites := a.invokes[m]; len(sites) > 0 {
		a.invokes[r] = append(a.invokes[r], sites...)
		delete(a.invokes, m)
	}
	// Every index of the merged node now shares the representative.
	if a.members == nil {
		a.members = map[int][]int{}
	}
	moved := append(a.members[m], m)
	delete(a.members, m)
	for _, i := range moved {
		a.nodes[i] = nr
	}
	a.members[r] = append(a.members[r], moved...)
}

func (a *Analyzer) key(k string) int {
	if id, ok := a.keys[k]; ok {
		return id
	}
	id := a.newNode()
	a.keys[k] = id
	if a.labels != nil {
		a.labels[id] = "cell " + k
	}
	return id
}

func (a *Analyzer) val(v ssa.Value) int {
	if id, ok := a.vals[v]; ok {
		return id
	}
	id := a.newNode()
	a.vals[v] = id
	if a.labels != nil {
		fn := ""
		if p := v.Parent(); p != nil {
			fn = p.String()
		}
		a.labels[id] = fmt.Sprintf("%s: %s = %s", fn, v.Name(), v)
	}
	return id
}

func (a *Analyzer) edge(from, to int) {
	if from == to {
		return
	}
	n := a.nodes[from]
	if n.outSet == nil {
		n.outSet = map[int]bool{}
	}
	if n.outSet[to] {
		return
	}
	n.outSet[to] = true
	n.out = append(n.out, to)
	if a.recording {
		a.recorded = append(a.recorded, recordedEdge{from, to, 'o'})
	}
}

func (a *Analyzer) closureEdge(from, to int) {
	n := a.nodes[from]
	if n.closSet == nil {
		n.closSet = map[int]bool{}
	}
	if n.closSet[to] {
		return
	}
	n.closSet[to] = true
	n.closure = append(n.closure, to)
	if a.recording {
		a.recorded = append(a.recorded, recordedEdge{from, to, 'c'})
	}
}

func (a *Analyzer) seed(n int, t types.Type) { a.nodes[n].types.add(a.typeID(t)) }

// carrier reports whether values of type t can hold dynamic types.
func (a *Analyzer) carrier(t types.Type) bool {
	if v := a.carrierCache.At(t); v != nil {
		return v.(bool)
	}
	a.carrierCache.Set(t, false) // break cycles
	r := false
	if isReflectType(t) {
		r = true
	} else {
		switch u := t.Underlying().(type) {
		case *types.Interface:
			r = true
		case *types.Basic:
			r = u.Kind() == types.UnsafePointer
		case *types.Pointer:
			r = a.carrier(u.Elem())
		case *types.Slice:
			r = a.carrier(u.Elem())
		case *types.Array:
			r = a.carrier(u.Elem())
		case *types.Map:
			r = a.carrier(u.Key()) || a.carrier(u.Elem())
		case *types.Chan:
			r = a.carrier(u.Elem())
		case *types.Struct:
			for i := 0; i < u.NumFields() && !r; i++ {
				r = a.carrier(u.Field(i).Type())
			}
		case *types.Tuple:
			for i := 0; i < u.Len() && !r; i++ {
				r = a.carrier(u.At(i).Type())
			}
		case *types.Signature:
			r = false
		case *types.TypeParam:
			r = true
		}
	}
	a.carrierCache.Set(t, r)
	return r
}

func isReflectType(t types.Type) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "reflect"
}

func isReflectFunc(fn *ssa.Function) bool {
	if fn.Pkg != nil && fn.Pkg.Pkg.Path() == "reflect" {
		return true
	}
	if o := fn.Origin(); o != nil && o.Pkg != nil && o.Pkg.Pkg.Path() == "reflect" {
		return true
	}
	return false
}

// Run analyzes the program. inBinary reports whether a function's code is in
// the final binary (by linker symbol); nil means every function. Functions
// whose symbol is absent but that are called statically from analyzed code
// (inlined everywhere) and closures of analyzed functions are included too.
func (a *Analyzer) Run(inBinary func(*ssa.Function) bool) {
	fns := allFunctions(a.prog)
	if inBinary != nil {
		fns = reachableFrom(fns, inBinary)
	}
	taken := addressTaken(fns)
	a.freeVarCell = map[*ssa.FreeVar]*ssa.Alloc{}
	conflict := map[*ssa.FreeVar]bool{}
	for _, fn := range fns {
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				mc, ok := instr.(*ssa.MakeClosure)
				if !ok {
					continue
				}
				cf := mc.Fn.(*ssa.Function)
				for i, bv := range mc.Bindings {
					fv := cf.FreeVars[i]
					al, ok := bv.(*ssa.Alloc)
					if !ok || (a.freeVarCell[fv] != nil && a.freeVarCell[fv] != al) {
						conflict[fv] = true
						continue
					}
					a.freeVarCell[fv] = al
				}
			}
		}
	}
	for fv := range conflict {
		delete(a.freeVarCell, fv)
	}
	a.computeEscapes(fns)
	a.codeEscaped = map[int]bool{}
	for k := range a.escaped {
		a.codeEscaped[k] = true
	}
	a.fnsBySig = map[string][]*ssa.Function{}
	for _, fn := range fns {
		if taken[fn] {
			k := types.TypeString(fn.Signature, nil)
			a.fnsBySig[k] = append(a.fnsBySig[k], fn)
		}
	}
	for _, fn := range fns {
		a.function(fn)
	}
	a.propagate()
	for i := 0; i < 20 && !a.exceeded; i++ {
		f := a.reflectReachableFields()
		s := a.linkSetters()
		if !f && !s {
			break
		}
		a.propagate()
	}
}

// DefaultBudget is the default limit of derived facts. A fact is one bit of
// a type set (about 2 bits with the work list), so 1e9 facts are about
// 250 MB; cmd/compile needs 9e7. GOTREESHAKE_REFLFLOW_BUDGET overrides it.
var DefaultBudget = func() int {
	if v, err := strconv.Atoi(os.Getenv("GOTREESHAKE_REFLFLOW_BUDGET")); err == nil && v > 0 {
		return v
	}
	return 1_000_000_000
}()

// Exceeded reports whether Run stopped because of the budget; its results
// are then incomplete and must not be used.
func (a *Analyzer) Exceeded() bool { return a.exceeded }

// Facts is the number of (node, type) facts derived.
func (a *Analyzer) Facts() int { return a.facts }

// Stats prints the distribution of types per node (debugging).
func (a *Analyzer) Stats() {
	seen := map[*node]bool{}
	type kv struct {
		n, c int
	}
	var big []kv
	hist := map[int]int{}
	total := 0
	reps := 0
	for i, nd := range a.nodes {
		if seen[nd] {
			continue
		}
		seen[nd] = true
		reps++
		c := nd.types.len()
		total += c
		b := 1
		for b < c {
			b *= 4
		}
		hist[b] += c
		big = append(big, kv{i, c})
	}
	sort.Slice(big, func(i, j int) bool { return big[i].c > big[j].c })
	fmt.Fprintf(os.Stderr, "reflflow: %d nodes (%d after merging), %d types, %d facts\n", len(a.nodes), reps, len(a.tlist), total)
	var bs []int
	for b := range hist {
		bs = append(bs, b)
	}
	sort.Ints(bs)
	for _, b := range bs {
		fmt.Fprintf(os.Stderr, "  facts in nodes with <=%d types: %d\n", b, hist[b])
	}
	for _, x := range big[:min(15, len(big))] {
		l := ""
		if a.labels != nil {
			l = a.labels[x.n]
		}
		fmt.Fprintf(os.Stderr, "  %7d types: node %d %s\n", x.c, x.n, l)
	}
}

func allFunctions(prog *ssa.Program) []*ssa.Function {
	var out []*ssa.Function
	seen := map[*ssa.Function]bool{}
	var add func(fn *ssa.Function)
	add = func(fn *ssa.Function) {
		if fn == nil || seen[fn] {
			return
		}
		seen[fn] = true
		out = append(out, fn)
		for _, an := range fn.AnonFuncs {
			add(an)
		}
	}
	for fn := range ssautil.AllFunctions(prog) {
		add(fn)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

func reachableFrom(all []*ssa.Function, inBinary func(*ssa.Function) bool) []*ssa.Function {
	seen := map[*ssa.Function]bool{}
	var stack []*ssa.Function
	push := func(fn *ssa.Function) {
		if fn != nil && !seen[fn] {
			seen[fn] = true
			stack = append(stack, fn)
		}
	}
	for _, fn := range all {
		if fn.Parent() == nil && (inBinary(fn) || len(fn.TypeArgs()) > 0) {
			push(fn)
		}
	}
	for len(stack) > 0 {
		fn := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, an := range fn.AnonFuncs {
			push(an)
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				if ci, ok := instr.(ssa.CallInstruction); ok {
					push(ci.Common().StaticCallee())
				}
			}
		}
	}
	var out []*ssa.Function
	for _, fn := range all {
		if seen[fn] {
			out = append(out, fn)
		}
	}
	return out
}

// addressTaken computes functions used as values (not only called).
func addressTaken(fns []*ssa.Function) map[*ssa.Function]bool {
	out := map[*ssa.Function]bool{}
	for _, fn := range fns {
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				var callee ssa.Value
				if ci, ok := instr.(ssa.CallInstruction); ok && !ci.Common().IsInvoke() {
					callee = ci.Common().Value
				}
				var ops []*ssa.Value
				for _, op := range instr.Operands(ops) {
					if op == nil || *op == nil || *op == callee {
						continue
					}
					switch v := (*op).(type) {
					case *ssa.Function:
						out[v] = true
					case *ssa.MakeClosure:
						out[v.Fn.(*ssa.Function)] = true
					}
				}
				if mc, ok := instr.(*ssa.MakeClosure); ok {
					out[mc.Fn.(*ssa.Function)] = true
				}
			}
		}
	}
	return out
}

func (a *Analyzer) function(fn *ssa.Function) {
	if a.done[fn] || isReflectFunc(fn) || fn.Blocks == nil {
		return
	}
	if fn.TypeParams().Len() > 0 && len(fn.TypeArgs()) == 0 {
		return // generic origin; its instantiations are analyzed instead
	}
	a.done[fn] = true
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			a.instr(fn, instr)
		}
	}
}

func (a *Analyzer) retNode(fn *ssa.Function, i int) int {
	return a.key(fmt.Sprintf("ret:%p:%d", fn, i))
}

// resultNodes returns the nodes receiving a call's results: one per tuple
// component for multi-value calls (read by Extract), else the value itself.
func (a *Analyzer) resultNodes(res ssa.Value) []int {
	if res == nil {
		return nil
	}
	if tup, ok := res.Type().(*types.Tuple); ok {
		var out []int
		for i := 0; i < tup.Len(); i++ {
			if a.carrier(tup.At(i).Type()) {
				out = append(out, a.key(fmt.Sprintf("tup:%p:%d", res, i)))
			} else {
				out = append(out, -1)
			}
		}
		return out
	}
	if !a.carrier(res.Type()) {
		return nil
	}
	return []int{a.val(res)}
}

func pointee(t types.Type) types.Type {
	if p, ok := t.Underlying().(*types.Pointer); ok {
		return p.Elem()
	}
	return nil
}

// memKey returns the memory cell addressed by addr and whether it is a
// precise (field/element/global) cell.
func (a *Analyzer) memKey(addr ssa.Value) (int, bool) {
	switch x := addr.(type) {
	case *ssa.FieldAddr:
		st := pointee(x.X.Type())
		return a.key(fmt.Sprintf("field:%d:%d", a.typeID(st), x.Field)), true
	case *ssa.IndexAddr:
		// Keyed by element type: arrays and the slices made from them
		// alias the same elements.
		return a.key(fmt.Sprintf("elem:%d", a.typeID(x.Type().(*types.Pointer).Elem()))), true
	case *ssa.Global:
		return a.key(fmt.Sprintf("global:%p", x)), true
	case *ssa.Alloc:
		return a.key(fmt.Sprintf("alloc:%p", x)), true
	case *ssa.FreeVar:
		// A captured variable: the cell allocated by the enclosing
		// function (when there is exactly one).
		if cell := a.freeVarCell[x]; cell != nil {
			return a.key(fmt.Sprintf("alloc:%p", cell)), true
		}
	}
	return -1, false
}

// computeEscapes finds precise cells whose address escapes.
func (a *Analyzer) computeEscapes(fns []*ssa.Function) {
	a.escaped = map[int]bool{}
	isAddr := func(v ssa.Value) bool {
		switch v.(type) {
		case *ssa.Global, *ssa.Alloc, *ssa.FieldAddr, *ssa.IndexAddr, *ssa.FreeVar:
			return true
		}
		return false
	}
	for _, fn := range fns {
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				var ops []*ssa.Value
				for _, op := range instr.Operands(ops) {
					if op == nil || *op == nil || !isAddr(*op) {
						continue
					}
					v := *op
					ok := false
					switch in := instr.(type) {
					case *ssa.Store:
						ok = in.Addr == v
					case *ssa.UnOp:
						ok = in.Op.String() == "*" && in.X == v
					case *ssa.FieldAddr:
						ok = in.X == v
					case *ssa.IndexAddr:
						ok = in.X == v
					case *ssa.DebugRef:
						ok = true
					case *ssa.MakeClosure:
						if al, isAlloc := v.(*ssa.Alloc); isAlloc {
							ok = true
							for i, bv := range in.Bindings {
								if bv == v && a.freeVarCell[in.Fn.(*ssa.Function).FreeVars[i]] != al {
									ok = false
								}
							}
						}
					}
					if ok {
						continue
					}
					if k, precise := a.memKey(v); precise {
						a.escaped[k] = true
					}
					// A FreeVar that escapes makes its cell escape too
					// (memKey maps it to the cell). Fields of an escaped
					// struct escape as well: handled because derived
					// FieldAddr of a pointer we cannot see are keyed by
					// type, not by object.
				}
			}
		}
	}
}

// escapeLate connects precise cell k (holding values of type t) to the
// type-based cells, after propagation found that reflection can reach it.
func (a *Analyzer) escapeLate(k int, t types.Type) bool {
	if a.escaped[k] || !a.carrier(t) {
		return false
	}
	a.escaped[k] = true
	d := a.derefKey(t)
	a.edge(d, k)
	a.edge(k, a.derefAllKey(t))
	return true
}

// reflectReachableFields marks memory that reflection can write as
// escaped: reflect.Value.Set needs an addressable Value, i.e. one obtained
// through a pointer (Elem of a pointer, elements of a slice) and then by
// Field/Index within that memory. Starting from the dynamic types actually
// passed to reflect, it follows pointers and slices (not the synthetic
// pointer-to closure), marking struct fields and slice elements. It
// returns whether anything changed.
func (a *Analyzer) reflectReachableFields() bool {
	changed := false
	seen := map[int]bool{}
	whyName := os.Getenv("GOTREESHAKE_REFLFLOW_WHYESC")
	curRoot := ""
	var addressable func(t types.Type) // t is memory reachable via a pointer
	var follow func(t types.Type)      // t is a value; follow its pointers
	follow = func(t types.Type) {
		id := a.typeID(t)
		if seen[id] {
			return
		}
		seen[id] = true
		switch u := t.Underlying().(type) {
		case *types.Pointer:
			addressable(u.Elem())
		case *types.Slice:
			addressable(u.Elem())
			if a.escapeLate(a.key(fmt.Sprintf("elem:%d", a.typeID(u.Elem()))), u.Elem()) {
				changed = true
			}
		case *types.Struct:
			for i := 0; i < u.NumFields(); i++ {
				follow(u.Field(i).Type())
			}
		case *types.Array:
			follow(u.Elem())
		case *types.Map:
			follow(u.Key())
			follow(u.Elem())
		}
	}
	addrSeen := map[int]bool{}
	addressable = func(t types.Type) {
		id := a.typeID(t)
		if addrSeen[id] {
			return
		}
		addrSeen[id] = true
		if whyName != "" && strings.Contains(TypeName(t), whyName) {
			fmt.Fprintf(os.Stderr, "whyesc %s: reached from reflect arg %s\n", TypeName(t), curRoot)
		}
		switch u := t.Underlying().(type) {
		case *types.Struct:
			for i := 0; i < u.NumFields(); i++ {
				if a.escapeLate(a.key(fmt.Sprintf("field:%d:%d", id, i)), u.Field(i).Type()) {
					changed = true
				}
				addressable(u.Field(i).Type())
			}
		case *types.Array:
			if a.escapeLate(a.key(fmt.Sprintf("elem:%d", a.typeID(u.Elem()))), u.Elem()) {
				changed = true
			}
			addressable(u.Elem())
		default:
			follow(t)
		}
	}
	for _, n := range a.reflectArgs {
		for _, tid := range a.nodes[n].types.items() {
			if whyName != "" && a.labels != nil {
				curRoot = a.labels[n] + " holding " + TypeName(a.tlist[tid])
			}
			follow(a.tlist[tid])
		}
	}
	return changed
}

func (a *Analyzer) derefKey(t types.Type) int { return a.key(fmt.Sprintf("deref:%d", a.typeID(t))) }
func (a *Analyzer) derefAllKey(t types.Type) int {
	return a.key(fmt.Sprintf("derefall:%d", a.typeID(t)))
}

func (a *Analyzer) store(addr, v ssa.Value) {
	t := v.Type()
	if !a.carrier(t) {
		return
	}
	if k, precise := a.memKey(addr); precise {
		a.storeSrc[k] = append(a.storeSrc[k], v)
		a.edge(a.val(v), k)
		if a.escaped[k] {
			a.edge(k, a.derefAllKey(t))
		}
	} else {
		d := a.derefKey(t)
		a.edge(a.val(v), d)
		a.edge(d, a.derefAllKey(t))
	}
}

func (a *Analyzer) load(addr ssa.Value, res ssa.Value) {
	t := res.Type()
	if !a.carrier(t) {
		return
	}
	if k, precise := a.memKey(addr); precise {
		a.edge(k, a.val(res))
		if a.escaped[k] {
			a.edge(a.derefKey(t), a.val(res))
		}
	} else {
		a.edge(a.derefAllKey(t), a.val(res))
	}
}

func (a *Analyzer) flow(from, to ssa.Value) {
	if from == nil || to == nil {
		return
	}
	if a.carrier(from.Type()) || a.carrier(to.Type()) {
		a.edge(a.val(from), a.val(to))
	}
}

func (a *Analyzer) instr(fn *ssa.Function, instr ssa.Instruction) {
	// Function values used other than as a direct callee are address-taken.
	switch in := instr.(type) {
	case *ssa.MakeInterface:
		a.seed(a.val(in), in.X.Type())
		a.flow(in.X, in)
	case *ssa.ChangeInterface:
		a.flow(in.X, in)
	case *ssa.ChangeType:
		a.flow(in.X, in)
	case *ssa.Convert:
		if b, ok := in.X.Type().Underlying().(*types.Basic); ok && b.Kind() == types.UnsafePointer {
			a.edge(a.unsafe, a.val(in))
		} else if b, ok := in.Type().Underlying().(*types.Basic); ok && b.Kind() == types.UnsafePointer {
			// The pointee's content escapes into the unsafe cell.
			if pt := pointee(in.X.Type()); pt != nil && a.carrier(pt) {
				a.edge(a.derefAllKey(pt), a.unsafe)
			}
			a.flow(in.X, in)
			a.edge(a.val(in), a.unsafe)
		} else {
			a.flow(in.X, in)
		}
	case *ssa.MultiConvert:
		a.flow(in.X, in)
	case *ssa.SliceToArrayPointer:
		a.flow(in.X, in)
	case *ssa.TypeAssert:
		a.flow(in.X, in)
	case *ssa.Phi:
		for _, e := range in.Edges {
			a.flow(e, in)
		}
	case *ssa.Extract:
		if _, isCall := in.Tuple.(*ssa.Call); isCall {
			if a.carrier(in.Type()) {
				a.edge(a.key(fmt.Sprintf("tup:%p:%d", in.Tuple, in.Index)), a.val(in))
			}
		} else {
			a.flow(in.Tuple, in)
		}
	case *ssa.Field:
		a.flow(in.X, in)
	case *ssa.Index:
		a.flow(in.X, in)
	case *ssa.Slice:
		a.flow(in.X, in)
	case *ssa.Lookup:
		if m, ok := in.X.Type().Underlying().(*types.Map); ok {
			a.edge(a.key(fmt.Sprintf("mapv:%d", a.typeID(m))), a.val(in))
		}
	case *ssa.MapUpdate:
		m, ok := in.Map.Type().Underlying().(*types.Map)
		if !ok {
			return
		}
		if a.carrier(m.Elem()) {
			a.edge(a.val(in.Value), a.key(fmt.Sprintf("mapv:%d", a.typeID(m))))
		}
		if a.carrier(m.Key()) {
			a.edge(a.val(in.Key), a.key(fmt.Sprintf("mapk:%d", a.typeID(m))))
		}
	case *ssa.MakeMap:
		// Composite literals are lowered to MapUpdate.
	case *ssa.Range:
		a.flow(in.X, in)
	case *ssa.Next:
		if !in.IsString {
			if rg, ok := in.Iter.(*ssa.Range); !ok {
			} else if m, ok := rg.X.Type().Underlying().(*types.Map); ok {
				a.edge(a.key(fmt.Sprintf("mapk:%d", a.typeID(m))), a.val(in))
				a.edge(a.key(fmt.Sprintf("mapv:%d", a.typeID(m))), a.val(in))
			}
		}
	case *ssa.Store:
		a.store(in.Addr, in.Val)
	case *ssa.UnOp:
		switch in.Op.String() {
		case "*":
			a.load(in.X, in)
		case "<-":
			if ch, ok := in.X.Type().Underlying().(*types.Chan); ok && a.carrier(ch.Elem()) {
				a.edge(a.key(fmt.Sprintf("chan:%d", a.typeID(ch.Elem()))), a.val(in))
			}
		}
	case *ssa.Send:
		if ch, ok := in.Chan.Type().Underlying().(*types.Chan); ok && a.carrier(ch.Elem()) {
			a.edge(a.val(in.X), a.key(fmt.Sprintf("chan:%d", a.typeID(ch.Elem()))))
		}
	case *ssa.Select:
		for _, st := range in.States {
			ch, ok := st.Chan.Type().Underlying().(*types.Chan)
			if !ok || !a.carrier(ch.Elem()) {
				continue
			}
			k := a.key(fmt.Sprintf("chan:%d", a.typeID(ch.Elem())))
			if st.Dir == types.SendOnly {
				a.edge(a.val(st.Send), k)
			} else {
				a.edge(k, a.val(in))
			}
		}
	case *ssa.MakeClosure:
		cf := in.Fn.(*ssa.Function)
		for i, b := range in.Bindings {
			a.flow(b, cf.FreeVars[i])
		}
	case *ssa.Return:
		for i, v := range in.Results {
			if a.carrier(v.Type()) {
				a.edge(a.val(v), a.retNode(fn, i))
				k := fmt.Sprintf("%p:%d", fn, i)
				a.retSrc[k] = append(a.retSrc[k], v)
			}
		}
	case *ssa.Panic:
		if a.carrier(in.X.Type()) {
			a.edge(a.val(in.X), a.key("panic"))
		}
	case ssa.CallInstruction:
		var res ssa.Value
		if c, ok := in.(*ssa.Call); ok {
			res = c
		}
		a.call(fn, in.Common(), res)
	}
}

func (a *Analyzer) call(caller *ssa.Function, c *ssa.CallCommon, res ssa.Value) {
	if b, ok := c.Value.(*ssa.Builtin); ok {
		switch b.Name() {
		case "append":
			for _, arg := range c.Args {
				a.flow(arg, res)
			}
		case "copy":
			if len(c.Args) == 2 && a.carrier(c.Args[1].Type()) {
				if sl, ok := c.Args[0].Type().Underlying().(*types.Slice); ok {
					a.edge(a.val(c.Args[1]), a.key(fmt.Sprintf("elem:%d", a.typeID(sl.Elem()))))
				}
			}
		case "recover":
			if res != nil {
				a.edge(a.key("panic"), a.val(res))
			}
		}
		return
	}
	var callees []*ssa.Function
	var args []ssa.Value
	if c.IsInvoke() {
		// Resolved on the fly from the receiver's types (see propagate).
		args = append([]ssa.Value{c.Value}, c.Args...)
		if isReflectType(c.Value.Type()) {
			// Methods of reflect.Type: modeled like reflect functions.
			a.reflectInvoke(c.Method.Name(), args, res)
			return
		}
		site := &invokeSite{method: c.Method, args: args, res: res, done: map[*ssa.Function]bool{}}
		rn := a.find(a.val(c.Value))
		a.invokes[rn] = append(a.invokes[rn], site)
		if a.recording {
			a.recorded = append(a.recorded, recordedEdge{rn, rn, 'i'})
		}
		return
	} else {
		args = c.Args
		if sc := c.StaticCallee(); sc != nil {
			callees = []*ssa.Function{sc}
		} else {
			callees = a.fnsBySig[types.TypeString(c.Signature(), nil)]
		}
	}
	for _, callee := range callees {
		a.applyCall(callee, args, res)
	}
}

func (a *Analyzer) applyCall(callee *ssa.Function, args []ssa.Value, res ssa.Value) {
	if isReflectFunc(callee) {
		a.reflectCall(callee, args, res)
		return
	}
	if callee.Blocks == nil {
		// Assembly or linkname: exchange through the unsafe cell.
		for _, arg := range args {
			if a.carrier(arg.Type()) {
				a.edge(a.val(arg), a.unsafe)
			}
		}
		for _, r := range a.resultNodes(res) {
			if r >= 0 {
				a.edge(a.unsafe, r)
			}
		}
		return
	}
	for i, arg := range args {
		if i < len(callee.Params) {
			a.flow(arg, callee.Params[i])
			a.argSrc[callee.Params[i]] = append(a.argSrc[callee.Params[i]], arg)
		}
	}
	for i, r := range a.resultNodes(res) {
		if r >= 0 {
			a.edge(a.retNode(callee, i), r)
		}
	}
	if c, ok := res.(*ssa.Call); ok {
		a.callees[c] = append(a.callees[c], callee)
	}
}

// invokeSite is an interface method call resolved during propagation.
type invokeSite struct {
	method *types.Func
	args   []ssa.Value // receiver first
	res    ssa.Value
	done   map[*ssa.Function]bool
}

// reflectInvoke models a call of a reflect.Type interface method.
func (a *Analyzer) reflectInvoke(name string, args []ssa.Value, res ssa.Value) {
	exact := name == "String" || name == "Name" || name == "PkgPath"
	for _, r := range a.resultNodes(res) {
		if r < 0 {
			continue
		}
		for _, arg := range args {
			if !a.carrier(arg.Type()) {
				continue
			}
			a.reflectArgs = append(a.reflectArgs, a.val(arg))
			if exact {
				a.edge(a.val(arg), r)
			} else {
				a.closureEdge(a.val(arg), r)
			}
		}
	}
}

// reflectSetters store their argument into memory designated by a Value.
var reflectSetters = map[string]bool{
	"Set": true, "SetIterKey": true, "SetIterValue": true, "SetMapIndex": true,
	"Send": true, "TrySend": true, "Append": true, "AppendSlice": true, "Copy": true,
}

// reflectCall models package reflect.
func (a *Analyzer) reflectCall(callee *ssa.Function, args []ssa.Value, res ssa.Value) {
	name := callee.Name()
	if reflectSetters[name] && len(args) > 1 {
		// v.Set(x): x is stored into memory whose static type is one of
		// the types v may hold; linked after propagation (linkSetters).
		for _, arg := range args[1:] {
			if a.carrier(arg.Type()) {
				a.setters = append(a.setters, [2]int{a.val(args[0]), a.val(arg)})
			}
		}
	}
	exact := name == "TypeOf" || name == "ValueOf" || name == "Type" || name == "Interface" ||
		name == "Indirect" || name == "TypeFor" || strings.HasPrefix(name, "TypeFor[")
	if res == nil {
		return
	}
	if name == "TypeFor" || strings.HasPrefix(name, "TypeFor[") {
		if targs := callee.TypeArgs(); len(targs) == 1 && a.carrier(res.Type()) {
			a.seed(a.val(res), targs[0])
		}
		return
	}
	for _, arg := range args {
		if !a.carrier(arg.Type()) {
			continue
		}
		a.reflectArgs = append(a.reflectArgs, a.val(arg))
		for _, r := range a.resultNodes(res) {
			if r < 0 {
				continue
			}
			if exact {
				a.edge(a.val(arg), r)
			} else {
				a.closureEdge(a.val(arg), r)
			}
		}
	}
}

// linkSetters connects reflect setter arguments to the type-based cells of
// the target types found so far. It reports whether edges were added.
func (a *Analyzer) linkSetters() bool {
	changed := false
	if a.linked == nil {
		a.linked = map[[2]int]bool{}
	}
	for _, st := range a.setters {
		for _, t := range a.nodes[st[0]].types.items() {
			ty := a.tlist[t]
			if !a.carrier(ty) {
				continue
			}
			k := [2]int{st[1], t}
			if a.linked[k] {
				continue
			}
			a.linked[k] = true
			a.edge(st[1], a.derefKey(ty))
			changed = true
		}
	}
	return changed
}

func (a *Analyzer) implementations(c *ssa.CallCommon) []*ssa.Function {
	iface, ok := c.Value.Type().Underlying().(*types.Interface)
	if !ok {
		return nil
	}
	k := types.TypeString(c.Value.Type(), nil) + "." + c.Method.Name()
	if fns, ok := a.impls[k]; ok {
		return fns
	}
	if a.runtimeT == nil {
		a.runtimeT = a.prog.RuntimeTypes()
	}
	var fns []*ssa.Function
	for _, t := range a.runtimeT {
		if types.IsInterface(t) || !types.Implements(t, iface) {
			continue
		}
		sel := a.prog.MethodSets.MethodSet(t).Lookup(c.Method.Pkg(), c.Method.Name())
		if sel == nil {
			continue
		}
		if fn := a.prog.MethodValue(sel); fn != nil {
			fns = append(fns, fn)
		}
	}
	a.impls[k] = fns
	return fns
}

// closureOf returns the types structurally reachable from type id (fields,
// elements, keys, parameters, results), plus pointers to each (reflect.New,
// Addr, PointerTo). Results are memoized per type.
func (a *Analyzer) closureOf(id int) []int {
	if a.closures == nil {
		a.closures = map[int][]int{}
	}
	if c, ok := a.closures[id]; ok {
		return c
	}
	seen := map[int]bool{}
	var out []int
	var walk func(t types.Type)
	walk = func(t types.Type) {
		tid := a.typeID(t)
		if seen[tid] {
			return
		}
		seen[tid] = true
		out = append(out, tid)
		if _, isPtr := t.(*types.Pointer); !isPtr {
			pid := a.typeID(types.NewPointer(t))
			if !seen[pid] {
				seen[pid] = true
				out = append(out, pid)
			}
		}
		switch u := t.Underlying().(type) {
		case *types.Pointer:
			walk(u.Elem())
		case *types.Slice:
			walk(u.Elem())
		case *types.Array:
			walk(u.Elem())
		case *types.Map:
			walk(u.Key())
			walk(u.Elem())
		case *types.Chan:
			walk(u.Elem())
		case *types.Struct:
			for i := 0; i < u.NumFields(); i++ {
				walk(u.Field(i).Type())
			}
		case *types.Signature:
			for i := 0; i < u.Params().Len(); i++ {
				walk(u.Params().At(i).Type())
			}
			for i := 0; i < u.Results().Len(); i++ {
				walk(u.Results().At(i).Type())
			}
		}
	}
	walk(a.tlist[id])
	a.closures[id] = out
	return out
}

// propagate runs difference propagation: each node forwards only the types
// it gained since it was last processed. Interface calls are resolved as
// receiver types arrive, adding call edges on the fly.
func (a *Analyzer) propagate() {
	a.collapseCycles()
	// Each node on the work list carries the types it received since it
	// was last processed (delta); they are sent along its edges word by
	// word.
	var delta []*typeSet
	var in []bool
	var work []int
	grow := func() {
		for len(delta) < len(a.nodes) {
			delta = append(delta, nil)
			in = append(in, false)
		}
	}
	grow()
	enqueue := func(n int) {
		if !in[n] {
			in[n] = true
			work = append(work, n)
		}
	}
	pushSet := func(n int, ts *typeSet) {
		grow()
		n = a.find(n)
		if delta[n] == nil {
			delta[n] = &typeSet{}
		}
		delta[n].or(ts)
		if delta[n].len() > 0 {
			enqueue(n)
		}
	}
	pushAll := func(n int) {
		if a.nodes[n].types.len() > 0 {
			pushSet(n, &a.nodes[n].types)
		}
	}
	for i := range a.nodes {
		if a.find(i) == i {
			pushAll(i)
		}
	}
	budget := a.Budget
	if budget == 0 {
		budget = DefaultBudget
	}
	var fresh typeSet
	addSet := func(to int, ts *typeSet) {
		if a.exceeded {
			return
		}
		dst := a.nodes[to]
		k := dst.types.orNew(ts, &fresh)
		if k == 0 {
			return
		}
		a.facts += k
		if a.facts > budget {
			a.exceeded = true
			return
		}
		pushSet(to, &fresh)
	}
	var one typeSet
	add := func(to, t int) {
		if a.nodes[to].types.has(t) {
			return
		}
		one.clear()
		one.add(t)
		addSet(to, &one)
	}
	for len(work) > 0 && !a.exceeded {
		n := work[len(work)-1]
		work = work[:len(work)-1]
		in[n] = false
		d := delta[n]
		delta[n] = nil
		if d == nil {
			continue
		}
		src := a.nodes[n]
		for _, to := range src.out {
			addSet(to, d)
		}
		ts := d.items()
		for _, to := range src.closure {
			for _, t := range ts {
				for _, ct := range a.closureOf(t) {
					add(to, ct)
				}
			}
		}
		for _, site := range a.invokes[n] {
			for _, t := range ts {
				callee := a.methodFor(a.tlist[t], site.method)
				if callee == nil || site.done[callee] {
					continue
				}
				site.done[callee] = true
				before := len(a.nodes)
				a.recording, a.recorded = true, a.recorded[:0]
				a.function(callee)
				a.applyCall(callee, site.args, site.res)
				a.recording = false
				grow()
				// Send what the sources of the new edges already
				// hold along those edges only, and seeds of nodes
				// created for a newly analyzed callee.
				recorded := append([]recordedEdge(nil), a.recorded...)
				for _, e := range recorded {
					switch e.kind {
					case 'o':
						addSet(e.to, &a.nodes[e.from].types)
					case 'c':
						for _, t := range a.nodes[e.from].types.items() {
							for _, ct := range a.closureOf(t) {
								add(e.to, ct)
							}
						}
					case 'i':
						// A new invoke site on an existing node:
						// its receiver types must reach it.
						pushAll(e.from)
					}
				}
				for id := before; id < len(a.nodes); id++ {
					pushAll(id)
				}
			}
		}
	}
}

// typeSet is a set of type ids (a bit set: the sets of large programs hold
// thousands of types, most of them shared by many nodes).
type typeSet struct {
	w []uint64
	n int
}

func (s *typeSet) has(t int) bool {
	i := t >> 6
	return i < len(s.w) && s.w[i]&(1<<(uint(t)&63)) != 0
}

func (s *typeSet) add(t int) bool {
	i := t >> 6
	for len(s.w) <= i {
		s.w = append(s.w, 0)
	}
	b := uint64(1) << (uint(t) & 63)
	if s.w[i]&b != 0 {
		return false
	}
	s.w[i] |= b
	s.n++
	return true
}

func (s *typeSet) len() int { return s.n }

func (s *typeSet) clear() {
	clear(s.w)
	s.n = 0
}

// items returns the members in increasing order.
func (s *typeSet) items() []int {
	out := make([]int, 0, s.n)
	for i, w := range s.w {
		for w != 0 {
			b := bits.TrailingZeros64(w)
			out = append(out, i<<6|b)
			w &= w - 1
		}
	}
	return out
}

// or adds the members of o.
func (s *typeSet) or(o *typeSet) {
	for len(s.w) < len(o.w) {
		s.w = append(s.w, 0)
	}
	for i, w := range o.w {
		if nw := w &^ s.w[i]; nw != 0 {
			s.w[i] |= nw
			s.n += bits.OnesCount64(nw)
		}
	}
}

// orNew adds the members of o and sets fresh to those that were new,
// returning how many.
func (s *typeSet) orNew(o, fresh *typeSet) int {
	fresh.w = fresh.w[:0]
	fresh.n = 0
	k := 0
	for i, w := range o.w {
		var cur uint64
		if i < len(s.w) {
			cur = s.w[i]
		}
		if nw := w &^ cur; nw != 0 {
			for len(s.w) <= i {
				s.w = append(s.w, 0)
			}
			s.w[i] |= nw
			for len(fresh.w) <= i {
				fresh.w = append(fresh.w, 0)
			}
			fresh.w[i] = nw
			k += bits.OnesCount64(nw)
		}
	}
	s.n += k
	fresh.n = k
	return k
}

func (a *Analyzer) methodFor(t types.Type, m *types.Func) *ssa.Function {
	if types.IsInterface(t) {
		return nil
	}
	sel := a.prog.MethodSets.MethodSet(t).Lookup(m.Pkg(), m.Name())
	if sel == nil {
		return nil
	}
	return a.prog.MethodValue(sel)
}

// Provenance returns the dynamic types a reflect.Type/reflect.Value v may
// describe, found by walking definitions backwards to the reflect.TypeOf/
// ValueOf calls (and reflect navigation such as PointerTo/Elem) that created
// it. Where the walk cannot continue precisely it falls back to the forward
// flow result. It does not consider writes through escaped pointers.
func (a *Analyzer) Provenance(v ssa.Value) (ts []types.Type, precise bool) {
	pv := &prov{a: a, seen: map[ssa.Value]bool{}, out: map[int]bool{}, precise: true}
	pv.value(v)
	pv.run()
	for t := range pv.out {
		ts = append(ts, a.tlist[t])
	}
	return ts, pv.precise
}

type prov struct {
	a       *Analyzer
	seen    map[ssa.Value]bool
	out     map[int]bool
	precise bool
	stack   []ssa.Value
	depth   int // nesting of Elem/PointerTo sub-walks
}

// value schedules v; run processes the worklist (no deep recursion).
func (p *prov) value(v ssa.Value) {
	if v != nil && !p.seen[v] {
		p.stack = append(p.stack, v)
	}
}

func (p *prov) run() {
	for len(p.stack) > 0 {
		v := p.stack[len(p.stack)-1]
		p.stack = p.stack[:len(p.stack)-1]
		if p.seen[v] {
			continue
		}
		p.seen[v] = true
		p.visit(v)
	}
}

func (p *prov) sub(v ssa.Value) *prov {
	if c, ok := p.a.subCache[v]; ok {
		p.precise = p.precise && c.precise
		return c
	}
	q := &prov{a: p.a, seen: map[ssa.Value]bool{}, out: map[int]bool{}, precise: true, depth: p.depth + 1}
	if q.depth > 8 {
		// Elem/PointerTo applied in a loop: give up precision here.
		q.fallback(v)
		p.precise = false
		return q
	}
	q.value(v)
	q.run()
	p.precise = p.precise && q.precise
	if p.a.subCache == nil {
		p.a.subCache = map[ssa.Value]*prov{}
	}
	p.a.subCache[v] = q
	return q
}

func (p *prov) fallback(v ssa.Value) {
	if os.Getenv("GOTREESHAKE_REFLFLOW_EXPLAIN") != "" {
		fn := ""
		if v.Parent() != nil {
			fn = v.Parent().String()
		}
		fmt.Fprintf(os.Stderr, "provenance fallback at %s: %s = %v\n", fn, v.Name(), v)
	}
	p.precise = false
	if id, ok := p.a.vals[v]; ok {
		for _, t := range p.a.nodes[id].types.items() {
			p.out[t] = true
		}
	}
}

func (p *prov) addTypesOf(v ssa.Value) {
	if id, ok := p.a.vals[v]; ok {
		for _, t := range p.a.nodes[id].types.items() {
			p.out[t] = true
		}
	}
}

// visit collects the types described by reflect value v.
func (p *prov) visit(v ssa.Value) {
	a := p.a
	switch x := v.(type) {
	case *ssa.Const:
		return
	case *ssa.Phi:
		for _, e := range x.Edges {
			p.value(e)
		}
	case *ssa.Parameter:
		// No recorded caller means the function is only called in ways
		// that do not pass values we track (or not at all).
		for _, s := range a.argSrc[x] {
			p.value(s)
		}
	case *ssa.Extract:
		if c, ok := x.Tuple.(*ssa.Call); ok {
			p.call(c, x.Index)
		} else {
			p.value(x.Tuple)
		}
	case *ssa.Call:
		p.call(x, 0)
	case *ssa.UnOp:
		if x.Op.String() != "*" {
			p.fallback(v)
			return
		}
		k, precise := a.memKey(x.X)
		if !precise {
			p.fallback(v)
			return
		}
		srcs := a.storeSrc[k]
		if len(srcs) == 0 || a.codeEscaped[k] {
			// Written through pointers we cannot follow (or never
			// written precisely): use the conservative flow result.
			p.fallback(v)
		}
		for _, s := range srcs {
			p.value(s)
		}
	case *ssa.MakeInterface:
		// The dynamic type is the static type of the boxed value.
		p.out[a.typeID(x.X.Type())] = true
	case *ssa.ChangeInterface, *ssa.ChangeType, *ssa.TypeAssert:
		var ops []*ssa.Value
		ops = x.(ssa.Instruction).Operands(ops)
		if len(ops) > 0 && ops[0] != nil {
			p.value(*ops[0])
		}
	default:
		p.fallback(v)
	}
}

func (p *prov) call(c *ssa.Call, idx int) {
	a := p.a
	callee := c.Call.StaticCallee()
	if callee != nil && isReflectFunc(callee) {
		args := c.Call.Args
		switch callee.Name() {
		case "TypeOf", "ValueOf":
			if len(args) == 1 {
				p.value(args[0]) // walk the interface value to its MakeInterface
			}
			return
		case "Type", "Indirect":
			if len(args) >= 1 {
				if callee.Name() == "Indirect" {
					p.elems(args[0], true)
				}
				p.value(args[0])
			}
			return
		case "PointerTo", "PtrTo":
			if len(args) == 1 {
				sub := p.sub(args[0])
				for t := range sub.out {
					p.out[a.typeID(types.NewPointer(a.tlist[t]))] = true
				}
			}
			return
		case "Elem":
			if len(args) >= 1 {
				p.elems(args[0], false)
			}
			return
		}
		p.fallback(c)
		return
	}
	if c.Call.IsInvoke() && isReflectType(c.Call.Value.Type()) {
		if c.Call.Method.Name() == "Elem" {
			p.elems(c.Call.Value, false)
			return
		}
		p.fallback(c)
		return
	}
	cs := a.callees[c]
	if len(cs) == 0 {
		p.fallback(c)
		return
	}
	for _, fn := range cs {
		srcs := a.retSrc[fmt.Sprintf("%p:%d", fn, idx)]
		if len(srcs) == 0 {
			p.fallback(c)
		}
		for _, s := range srcs {
			p.value(s)
		}
	}
}

// elems adds element types (pointer/slice/array/map/chan) of the types
// described by v; with keep, non-container types are kept as is.
func (p *prov) elems(v ssa.Value, keep bool) {
	a := p.a
	sub := p.sub(v)
	for t := range sub.out {
		ty := a.tlist[t]
		switch u := ty.Underlying().(type) {
		case *types.Pointer:
			p.out[a.typeID(u.Elem())] = true
		case *types.Slice:
			p.out[a.typeID(u.Elem())] = true
		case *types.Array:
			p.out[a.typeID(u.Elem())] = true
		case *types.Map:
			p.out[a.typeID(u.Elem())] = true
		case *types.Chan:
			p.out[a.typeID(u.Elem())] = true
		default:
			if keep {
				p.out[t] = true
			}
		}
	}
}

// ReceiverTypes returns the dynamic types that may be held by v.
func (a *Analyzer) ReceiverTypes(v ssa.Value) []types.Type {
	id, ok := a.vals[v]
	if !ok {
		return nil
	}
	var out []types.Type
	for _, t := range a.nodes[id].types.items() {
		out = append(out, a.tlist[t])
	}
	return out
}

// Explain prints how a type whose name contains substr reached v (debugging).
func (a *Analyzer) Explain(v ssa.Value, substr string) {
	start, ok := a.vals[v]
	if !ok || a.labels == nil {
		fmt.Fprintf(os.Stderr, "explain: receiver %v not tracked (ok=%v labels=%v)\n", v, ok, a.labels != nil)
		return
	}
	rev := map[int][]int{}
	for i, n := range a.nodes {
		for _, o := range n.out {
			rev[o] = append(rev[o], i)
		}
		for _, o := range n.closure {
			rev[o] = append(rev[o], i)
		}
	}
	var want int = -1
	for _, t := range a.nodes[start].types.items() {
		if strings.Contains(TypeName(a.tlist[t]), substr) {
			want = t
			break
		}
	}
	if want < 0 {
		fmt.Fprintf(os.Stderr, "explain: no type matching %q\n", substr)
		return
	}
	prev := map[int]int{start: -1}
	queue := []int{start}
	last := start
	defer func() {
		if last >= 0 {
			for x := last; x >= 0; x = prev[x] {
				fmt.Fprintf(os.Stderr, "explain(cycle) %s: %s\n", TypeName(a.tlist[want]), a.labels[x])
			}
		}
	}()
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		last = n
		if len(rev[n]) == 0 || !anyHas(a, rev[n], want) {
			// Seed (or closure origin) reached.
			for x := n; x >= 0; x = prev[x] {
				fmt.Fprintf(os.Stderr, "explain %s: %s\n", TypeName(a.tlist[want]), a.labels[x])
			}
			last = -1
			return
		}
		for _, p := range rev[n] {
			if _, seen := prev[p]; !seen && a.nodes[p].types.has(want) {
				prev[p] = n
				queue = append(queue, p)
			}
		}
	}
}

func anyHas(a *Analyzer, ns []int, t int) bool {
	for _, n := range ns {
		if a.nodes[n].types.has(t) {
			return true
		}
	}
	return false
}

// LookupCalls finds reflective method lookups with a non-constant argument
// in fn and returns their receivers.
func LookupCalls(fn *ssa.Function) []ssa.Value {
	var out []ssa.Value
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			ci, ok := instr.(ssa.CallInstruction)
			if !ok {
				continue
			}
			c := ci.Common()
			var name string
			var recv ssa.Value
			var arg ssa.Value
			if c.IsInvoke() {
				if !isReflectType(c.Value.Type()) {
					continue
				}
				name, recv = c.Method.Name(), c.Value
				if len(c.Args) > 0 {
					arg = c.Args[0]
				}
			} else if callee := c.StaticCallee(); callee != nil && isReflectFunc(callee) && callee.Signature.Recv() != nil {
				name = callee.Name()
				if len(c.Args) > 0 {
					recv = c.Args[0]
				}
				if len(c.Args) > 1 {
					arg = c.Args[1]
				}
			}
			if name != "Method" && name != "MethodByName" || recv == nil {
				continue
			}
			if k, ok := arg.(*ssa.Const); ok && name == "MethodByName" && k.Value != nil {
				continue // handled precisely by the linker
			}
			out = append(out, recv)
		}
	}
	return out
}

// MethodsIteratorCalls finds calls of reflect.Type.Methods and
// reflect.Value.Methods (Go 1.26 iterators that look up every method of
// their receiver) anywhere in fns, returning the receivers.
func MethodsIteratorCalls(prog *ssa.Program) []ssa.Value {
	var out []ssa.Value
	for fn := range ssautil.AllFunctions(prog) {
		if isReflectFunc(fn) {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				ci, ok := instr.(ssa.CallInstruction)
				if !ok {
					continue
				}
				c := ci.Common()
				if c.IsInvoke() {
					if isReflectType(c.Value.Type()) && c.Method.Name() == "Methods" {
						out = append(out, c.Value)
					}
				} else if callee := c.StaticCallee(); callee != nil && isReflectFunc(callee) && callee.Name() == "Methods" && callee.Signature.Recv() != nil && len(c.Args) > 0 {
					out = append(out, c.Args[0])
				}
			}
		}
	}
	return out
}

// TypeName renders t the way the linker names type symbols (without the
// "type:" prefix): "main.T", "*net/http.Request".
func TypeName(t types.Type) string {
	return types.TypeString(t, func(p *types.Package) string {
		if p.Name() == "main" {
			return "main"
		}
		return p.Path()
	})
}
