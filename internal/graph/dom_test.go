package graph

import "testing"

// testGraph builds:
//
//	main.main -> p.A -> q.C -> q.D
//	          -> p.B -> q.C
//	p.A -> p.E
//	p.B -(weak)-> p.W, p.W -> p.X (weak target: not kept by B)
//	main.main -> p.W
func testGraph() *Graph {
	g := &Graph{Syms: map[int]*Sym{}, ByName: map[string]*Sym{}}
	add := func(id int, name, pkg string, size int64) *Sym {
		s := &Sym{ID: id, Name: name, Pkg: pkg, Kind: "STEXT", Size: size}
		g.Syms[id] = s
		g.ByName[name] = s
		return s
	}
	m := add(1, "main.main", "main", 1)
	a := add(2, "p.A", "p", 10)
	b := add(3, "p.B", "p", 20)
	c := add(4, "q.C", "q", 100)
	d := add(5, "q.D", "q", 1000)
	e := add(6, "p.E", "p", 5)
	w := add(7, "p.W", "p", 7)
	x := add(8, "p.X", "p", 3)
	x.Kind = "SBSS" // takes no space in the file
	dw := &Sym{ID: 9, Name: "go:info.p.A", Kind: "SDWARFFCN", Size: 50000}
	g.Syms[9] = dw
	link := func(f, t *Sym, weak bool) {
		ed := Edge{From: f, To: t, Weak: weak}
		f.Out = append(f.Out, ed)
		t.In = append(t.In, ed)
	}
	link(m, a, false)
	link(m, b, false)
	link(a, c, false)
	link(b, c, false)
	link(c, d, false)
	link(a, e, false)
	link(b, w, true)
	link(m, w, false)
	link(w, x, false)
	link(dw, a, false)
	g.Roots = []*Sym{m}
	return g
}

func TestRetention(t *testing.T) {
	g := testGraph()
	r := g.NewRetention()
	want := map[string]int64{
		"main.main": 1143, "p.A": 15, "p.B": 20, "q.C": 1100, "q.D": 1000, "p.E": 5, "p.W": 7, "p.X": 0,
	}
	for n, v := range want {
		if got := r.Retained[g.ByName[n]]; got != v {
			t.Errorf("retained %s = %d, want %d", n, got, v)
		}
	}
	if r.Total != 1143 || r.Unreached != 0 {
		t.Errorf("total %d unreached %d", r.Total, r.Unreached)
	}
	if ds := r.Dominators(g.ByName["q.D"]); len(ds) != 2 || ds[0].Name != "q.C" || ds[1].Name != "main.main" {
		t.Errorf("dominators of q.D = %v", ds)
	}
	p := r.Path(func(s *Sym) bool { return s.Name == "q.D" })
	if len(p) != 4 || p[0].Name != "main.main" || p[3].Name != "q.D" {
		t.Errorf("path = %v", p)
	}
	// Package p: A, B, E, W, X go, and C, D with them (only p references C).
	byPkg := r.RetainedByPackage()
	if byPkg["p"] != 1142 || byPkg["q"] != 1100 || byPkg["main"] != 1143 {
		t.Errorf("by package = %v", byPkg)
	}
}

func TestPackageOf(t *testing.T) {
	for _, c := range []struct{ name, pkg, want string }{
		{"p.F", "p", "p"},
		{"p..inittask", "p", "p"},
		{`go:string."AE"`, "p", ""},
		{"$f64.3fac28f5c28f5c29", "p", ""},
		{"type:p.T", "p", "p"},
		{"type:*p.T", "p", "p"},
		{"type:map[uint16]uint16", "p", ""},
		{"type:*q.T", "p", ""},
	} {
		if got := PackageOf(&Sym{Name: c.name, Pkg: c.pkg}); got != c.want {
			t.Errorf("PackageOf(%s in %s) = %q, want %q", c.name, c.pkg, got, c.want)
		}
	}
}
