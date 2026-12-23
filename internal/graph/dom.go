package graph

import (
	"runtime"
	"sort"
	"strings"
	"sync"
)

// Retention answers "what keeps these bytes in the binary": the dominator
// tree of the symbol graph, rooted at a virtual node that references every
// root. A symbol d dominates s when every path from the roots to s passes
// through d, so removing all references to d would also remove s. The
// retained size of d is its own size plus that of every symbol it dominates.
//
// Edges are the relocations of the graph dump except weak ones (they do not
// keep their target) and those to DWARF (debug information follows the code
// it describes and is not counted). Sizes are FileSize: bss counts zero.
// Init functions are ordinary symbols here:
// they are in the binary, referenced from the package's inittask.
type Retention struct {
	g     *Graph
	nodes []*Sym       // index 1..n; 0 is the virtual root
	index map[*Sym]int // symbol -> index; absent: not reachable
	succ  [][]int32
	idom  []int32
	// Retained is the retained size of each reachable symbol.
	Retained map[*Sym]int64
	// Total is the size of all reachable, non-DWARF symbols.
	Total int64
	// Unreached is the size of non-DWARF symbols in the dump that are not
	// reachable from the roots through strong edges (kept by the linker
	// for reasons the graph does not record).
	Unreached int64
}

func countable(s *Sym) bool { return !IsDWARF(s) }

// FileSize is the number of bytes s occupies in the binary file: zero for
// uninitialized data (bss), which only takes memory at run time.
func FileSize(s *Sym) int64 {
	switch s.Kind {
	case "SBSS", "SNOPTRBSS", "STLSBSS", "SBSSFIPS", "SNOPTRBSSFIPS":
		return 0
	}
	return s.Size
}

// NewRetention computes the dominator tree (Cooper, Harvey and Kennedy's
// iterative algorithm over reverse postorder).
func (g *Graph) NewRetention() *Retention {
	r := &Retention{g: g, index: map[*Sym]int{}, Retained: map[*Sym]int64{}}
	r.nodes = []*Sym{nil}
	// Depth-first numbering from the virtual root, in postorder.
	type frame struct {
		n int
		i int
	}
	var post []int
	visit := func(s *Sym) int {
		if i, ok := r.index[s]; ok {
			return -i
		}
		r.nodes = append(r.nodes, s)
		i := len(r.nodes) - 1
		r.index[s] = i
		return i
	}
	roots := append([]*Sym(nil), g.Roots...)
	sort.Slice(roots, func(i, j int) bool { return roots[i].ID < roots[j].ID })
	r.succ = [][]int32{nil}
	var stack []frame
	push := func(i int) {
		for len(r.succ) <= i {
			r.succ = append(r.succ, nil)
		}
		stack = append(stack, frame{n: i})
	}
	for _, s := range roots {
		if !countable(s) {
			continue
		}
		i := visit(s)
		if i < 0 {
			continue
		}
		r.succ[0] = append(r.succ[0], int32(i))
		push(i)
		for len(stack) > 0 {
			top := &stack[len(stack)-1]
			s := r.nodes[top.n]
			if top.i < len(s.Out) {
				e := s.Out[top.i]
				top.i++
				if e.Weak || !countable(e.To) {
					continue
				}
				j := visit(e.To)
				if j < 0 {
					r.succ[top.n] = append(r.succ[top.n], int32(-j))
					continue
				}
				r.succ[top.n] = append(r.succ[top.n], int32(j))
				push(j)
				continue
			}
			post = append(post, top.n)
			stack = stack[:len(stack)-1]
		}
	}
	post = append(post, 0)
	n := len(r.nodes)
	for len(r.succ) < n {
		r.succ = append(r.succ, nil)
	}
	// Predecessors and postorder numbers.
	order := make([]int32, n) // node -> postorder number
	for k, v := range post {
		order[v] = int32(k)
	}
	preds := make([][]int32, n)
	for v, ss := range r.succ {
		for _, w := range ss {
			preds[w] = append(preds[w], int32(v))
		}
	}
	idom := make([]int32, n)
	for i := range idom {
		idom[i] = -1
	}
	idom[0] = 0
	intersect := func(a, b int32) int32 {
		for a != b {
			for order[a] < order[b] {
				a = idom[a]
			}
			for order[b] < order[a] {
				b = idom[b]
			}
		}
		return a
	}
	for changed := true; changed; {
		changed = false
		for k := len(post) - 2; k >= 0; k-- { // reverse postorder, root excluded
			v := post[k]
			nd := int32(-1)
			for _, p := range preds[v] {
				if idom[p] < 0 {
					continue
				}
				if nd < 0 {
					nd = p
				} else {
					nd = intersect(p, nd)
				}
			}
			if idom[v] != nd {
				idom[v] = nd
				changed = true
			}
		}
	}
	r.idom = idom
	// Retained sizes: children before parents (postorder).
	ret := make([]int64, n)
	for _, v := range post {
		if v != 0 {
			ret[v] += FileSize(r.nodes[v])
			ret[idom[v]] += ret[v]
		}
	}
	for i := 1; i < n; i++ {
		r.Retained[r.nodes[i]] = ret[i]
	}
	r.Total = ret[0]
	for _, s := range g.Syms {
		if countable(s) {
			if _, ok := r.index[s]; !ok {
				r.Unreached += FileSize(s)
			}
		}
	}
	return r
}

// Reachable reports whether s is reachable from the roots.
func (r *Retention) Reachable(s *Sym) bool { _, ok := r.index[s]; return ok }

// Dominators returns the symbols that dominate s, nearest first (empty for
// a symbol referenced directly from the roots by more than one path).
func (r *Retention) Dominators(s *Sym) []*Sym {
	i, ok := r.index[s]
	if !ok {
		return nil
	}
	var out []*Sym
	for d := r.idom[i]; d != 0; d = r.idom[d] {
		out = append(out, r.nodes[d])
	}
	return out
}

// Path returns a shortest chain of references from a root to a symbol for
// which target is true, root first, or nil.
func (r *Retention) Path(target func(*Sym) bool) []*Sym {
	n := len(r.nodes)
	parent := make([]int32, n)
	for i := range parent {
		parent[i] = -1
	}
	parent[0] = 0
	queue := []int32{0}
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		if v != 0 && target(r.nodes[v]) {
			var path []*Sym
			for ; v != 0; v = parent[v] {
				path = append(path, r.nodes[v])
			}
			for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
				path[i], path[j] = path[j], path[i]
			}
			return path
		}
		for _, w := range r.succ[v] {
			if parent[w] < 0 {
				parent[w] = v
				queue = append(queue, w)
			}
		}
	}
	return nil
}

// RetainedBy returns the size of the symbols that would no longer be
// reachable if no symbol outside the set referenced a symbol in the set:
// the set itself plus everything only reachable through it. Roots in the
// set count as removed too.
func (r *Retention) RetainedBy(in func(*Sym) bool) int64 {
	n := len(r.nodes)
	seen := make([]bool, n)
	return r.retainedBy(in, seen)
}

func (r *Retention) retainedBy(in func(*Sym) bool, seen []bool) int64 {
	clear(seen)
	stack := []int32{0}
	seen[0] = true
	var reach int64
	for len(stack) > 0 {
		v := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, w := range r.succ[v] {
			if seen[w] || in(r.nodes[w]) {
				continue
			}
			seen[w] = true
			reach += FileSize(r.nodes[w])
			stack = append(stack, w)
		}
	}
	return r.Total - reach
}

// PackageOf returns the package a symbol belongs to for retention, or "".
// Content-addressed symbols (go:string."...", $f64.<bits>, ...) are shared
// by every package using them, and so are type descriptors of unnamed types
// (type:map[uint16]uint16); the linker records whichever package defined
// them first, so they belong to none.
func PackageOf(s *Sym) string {
	if strings.HasPrefix(s.Name, "go:") || strings.HasPrefix(s.Name, "$") {
		return ""
	}
	// Type descriptors are shared too, except those of the package's
	// named types (type:p.T, type:*p.T).
	if t, ok := strings.CutPrefix(s.Name, "type:"); ok {
		if strings.HasPrefix(strings.TrimLeft(t, "*"), s.Pkg+".") {
			return s.Pkg
		}
		return ""
	}
	return s.Pkg
}

// RetainedByPackage computes RetainedBy for every package with a symbol in
// the binary (see PackageOf).
func (r *Retention) RetainedByPackage() map[string]int64 {
	pkgs := map[string]bool{}
	for _, s := range r.nodes[1:] {
		if p := PackageOf(s); p != "" {
			pkgs[p] = true
		}
	}
	list := make([]string, 0, len(pkgs))
	for p := range pkgs {
		list = append(list, p)
	}
	out := make(map[string]int64, len(list))
	var mu sync.Mutex
	var wg sync.WaitGroup
	work := make(chan string)
	for w := 0; w < runtime.GOMAXPROCS(0); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			seen := make([]bool, len(r.nodes))
			for p := range work {
				v := r.retainedBy(func(s *Sym) bool { return PackageOf(s) == p }, seen)
				mu.Lock()
				out[p] = v
				mu.Unlock()
			}
		}()
	}
	for _, p := range list {
		work <- p
	}
	close(work)
	wg.Wait()
	return out
}
