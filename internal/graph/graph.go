// Package graph loads the linker reachability graph dumped by the patched
// linker and classifies symbols into "live" (reachable without running any
// package initializer) and "init-only" (kept in the binary solely because some
// package init function references them).
package graph

import (
	"bufio"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

// Sym is a linker symbol.
type Sym struct {
	ID   int
	Name string
	Kind string // linker symbol kind, e.g. STEXT, SDATA, SBSS, SRODATA
	Size int64
	Pkg  string
	// ReflectMethod is set when the symbol calls reflect's Method or
	// MethodByName with a non-constant argument. Its presence makes the
	// linker keep every exported method of every type used in interfaces.
	ReflectMethod bool
	// ReflectOnly marks method implementations kept only because
	// reflection may call any exported method.
	ReflectOnly bool
	Out         []Edge
	In          []Edge
}

// Edge is a relocation from one symbol to another.
type Edge struct {
	From, To *Sym
	Type     string
	Weak     bool
}

// Graph is the reachable part of the program as seen by the linker.
type Graph struct {
	Syms   map[int]*Sym
	ByName map[string]*Sym
	Roots  []*Sym

	Live map[*Sym]bool // reachable when init functions are not roots
}

// Load reads a graph dump.
func Load(path string) (*Graph, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	g := &Graph{Syms: map[int]*Sym{}, ByName: map[string]*Sym{}}
	type rel struct {
		from, to int
		typ      string
		weak     bool
	}
	var rels []rel
	var roots []int
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		fs := strings.Split(sc.Text(), "\t")
		switch fs[0] {
		case "S":
			if len(fs) < 6 {
				return nil, fmt.Errorf("bad line %q", sc.Text())
			}
			id, _ := strconv.Atoi(fs[1])
			size, _ := strconv.ParseInt(fs[4], 10, 64)
			// Names as Go spells them: the linker escapes package
			// paths ("gopkg.in/yaml.v3" is "gopkg.in/yaml%2ev3").
			s := &Sym{ID: id, Name: Unescape(fs[2]), Kind: fs[3], Size: size, Pkg: Unescape(fs[5])}
			s.ReflectMethod = len(fs) > 6 && strings.Contains(fs[6], "M")
			s.ReflectOnly = len(fs) > 6 && strings.Contains(fs[6], "R")
			g.Syms[id] = s
			if s.Name != "" {
				// Prefer the first (ABIInternal and ABI0 can share names;
				// both are kept in Syms).
				if _, ok := g.ByName[s.Name]; !ok {
					g.ByName[s.Name] = s
				}
			}
		case "R":
			from, _ := strconv.Atoi(fs[1])
			to, _ := strconv.Atoi(fs[2])
			rels = append(rels, rel{from, to, fs[3], len(fs) > 4 && fs[4] == "weak"})
		case "O":
			id, _ := strconv.Atoi(fs[1])
			roots = append(roots, id)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	for _, r := range rels {
		from, to := g.Syms[r.from], g.Syms[r.to]
		if from == nil || to == nil {
			continue
		}
		e := Edge{From: from, To: to, Type: r.typ, Weak: r.weak}
		from.Out = append(from.Out, e)
		to.In = append(to.In, e)
	}
	for _, id := range roots {
		if s := g.Syms[id]; s != nil {
			g.Roots = append(g.Roots, s)
		}
	}
	g.computeLive()
	return g, nil
}

// IsInitTask reports whether s is a package's inittask record.
func IsInitTask(s *Sym) bool { return strings.HasSuffix(s.Name, "..inittask") }

// IsInitFunc reports whether s is a package init function (pkg.init or
// pkg.init.N) or a compiler-outlined map initializer (pkg.map.init.N).
func IsInitFunc(s *Sym) bool {
	if !IsTextKind(s.Kind) {
		return false
	}
	n := s.Name
	if s.Pkg != "" && strings.HasPrefix(n, s.Pkg+".") {
		n = n[len(s.Pkg)+1:]
	} else if i := strings.LastIndex(n, "/"); i >= 0 {
		n = n[i+1:]
		if j := strings.Index(n, "."); j >= 0 {
			n = n[j+1:]
		}
	}
	if n == "init" {
		return true
	}
	if rest, ok := strings.CutPrefix(n, "init."); ok {
		_, err := strconv.Atoi(rest)
		return err == nil
	}
	if rest, ok := strings.CutPrefix(n, "map.init."); ok {
		_, err := strconv.Atoi(rest)
		return err == nil
	}
	return false
}

// IsDWARF reports whether the symbol is debug information.
func IsDWARF(s *Sym) bool { return strings.HasPrefix(s.Kind, "SDWARF") }

// IsTextKind reports whether kind is code. Go 1.24+ places the FIPS 140
// module in separate sections (STEXTFIPS, ...).
func IsTextKind(kind string) bool {
	return kind == "STEXT" || kind == "STEXTFIPS"
}

// IsDataKind reports whether kind is a writable data or bss kind (i.e. a
// candidate package-level variable).
func IsDataKind(kind string) bool {
	switch kind {
	case "SDATA", "SBSS", "SNOPTRDATA", "SNOPTRBSS", "SDATAFIPS", "SNOPTRDATAFIPS":
		return true
	}
	return false
}

func (g *Graph) computeLive() {
	g.Live = map[*Sym]bool{}
	stack := append([]*Sym(nil), g.Roots...)
	for len(stack) > 0 {
		s := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if g.Live[s] {
			continue
		}
		g.Live[s] = true
		task := IsInitTask(s)
		for _, e := range s.Out {
			if task && IsTextKind(e.To.Kind) {
				// Do not treat init functions as roots.
				continue
			}
			if IsDWARF(e.To) {
				continue
			}
			stack = append(stack, e.To)
		}
	}
	// DWARF follows the code it describes.
	for _, s := range g.Syms {
		if IsDWARF(s) {
			for _, e := range s.Out {
				if IsTextKind(e.To.Kind) && g.Live[e.To] {
					g.Live[s] = true
					break
				}
			}
		}
	}
}

// DeadVar is a package-level variable that no live code references; it is
// kept only because an init function stores into (or reads) it.
type DeadVar struct {
	Sym  *Sym
	Pkg  string
	Name string // unqualified Go name
	// Inits are the init functions referencing the variable.
	Inits []*Sym
}

// DeadVars returns package variables that are reachable only from init code.
func (g *Graph) DeadVars() []DeadVar {
	var out []DeadVar
	for _, s := range g.Syms {
		if g.Live[s] || !IsDataKind(s.Kind) || s.Pkg == "" {
			continue
		}
		name, ok := strings.CutPrefix(s.Name, s.Pkg+".")
		if !ok || name == "" || strings.ContainsAny(name, ".:·()[]*") {
			// Compiler-generated (e.g. pkg..stmp_1, pkg..dict) or not a Go identifier.
			continue
		}
		dv := DeadVar{Sym: s, Pkg: s.Pkg, Name: name}
		seen := map[*Sym]bool{}
		for _, e := range s.In {
			if IsInitFunc(e.From) && !seen[e.From] {
				seen[e.From] = true
				dv.Inits = append(dv.Inits, e.From)
			}
		}
		out = append(out, dv)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pkg != out[j].Pkg {
			return out[i].Pkg < out[j].Pkg
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// InitOnlySize sums the sizes of non-live symbols, grouped by package. It is an
// upper bound of what removing initializers could save.
func (g *Graph) InitOnlySize() (total int64, byPkg map[string]int64) {
	byPkg = map[string]int64{}
	for _, s := range g.Syms {
		if !g.Live[s] {
			total += s.Size
			byPkg[s.Pkg] += s.Size
		}
	}
	return
}

// TotalSize sums all reachable symbol sizes.
func (g *Graph) TotalSize() (total int64) {
	for _, s := range g.Syms {
		total += s.Size
	}
	return
}

// ReflectTriggers splits the symbols that call reflect Method/MethodByName
// with a non-constant argument into root causes (reachable without the
// keep-all-methods fallback) and consequences (only reachable because the
// fallback kept some method, e.g. reflect.Value.Method itself).
func (g *Graph) ReflectTriggers() (roots, consequences []*Sym) {
	seen := map[*Sym]bool{}
	stack := append([]*Sym(nil), g.Roots...)
	for len(stack) > 0 {
		s := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[s] {
			continue
		}
		seen[s] = true
		for _, e := range s.Out {
			if e.Weak || e.To.ReflectOnly && e.Type == "R_METHODOFF" {
				continue // the linker does not follow weak references either
			}
			stack = append(stack, e.To)
		}
	}
	for _, s := range g.ReflectMethodUsers() {
		if seen[s] {
			roots = append(roots, s)
		} else {
			consequences = append(consequences, s)
		}
	}
	return
}

// ReflectMethodUsers returns reachable symbols that disable method dead code
// elimination.
func (g *Graph) ReflectMethodUsers() []*Sym {
	var out []*Sym
	for _, s := range g.Syms {
		if s.ReflectMethod {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Unescape undoes the linker's escaping of package paths in symbol names
// (cmd/internal/objabi.PathToPrefix: control characters, '.' in the last
// path element, '%' and '"' become %xx). '%' is always escaped, so the
// result is unambiguous.
func Unescape(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b = append(b, byte(v))
				i += 2
				continue
			}
		}
		b = append(b, s[i])
	}
	return string(b)
}
