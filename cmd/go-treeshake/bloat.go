package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/shibukawa/go-treeshake/internal/graph"
	"github.com/shibukawa/go-treeshake/internal/toolchain"
)

// runBloat explains what keeps the bytes of a binary, from the dominator tree
// of the linker graph (like twiggy's dominators and paths for wasm).
func runBloat(args []string) error {
	fs := flag.NewFlagSet("bloat", flag.ExitOnError)
	top := fs.Int("top", 20, "symbols and packages to list")
	why := fs.String("why", "", "symbol or package path: why it is in the binary")
	shaken := fs.Bool("shaken", false, "analyze the binary go-treeshake would produce (runs go-treeshake analyze first; other go-treeshake flags apply)")
	graphFile := fs.String("graph", "", "analyze this graph (from go-treeshake build -graph) instead of building")
	ours, goArgs, err := splitArgs(fs, args)
	if err != nil {
		return err
	}
	fs.Parse(ours)

	path := *graphFile
	var fileSize int64
	if path == "" {
		dir, err := os.MkdirTemp("", "go-treeshake-bloat-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		path = filepath.Join(dir, "final.graph")
		if *shaken {
			// The analysis prints its report; the bloat report follows.
			a := append([]string{"-graph", path, "-work", filepath.Join(dir, "work")}, goArgs...)
			if err := runBuild("analyze", a); err != nil {
				return err
			}
			if st, err := os.Stat(filepath.Join(dir, "work", "final"+toolchain.ExeSuffix())); err == nil {
				fileSize = st.Size()
			}
			fmt.Println()
		} else {
			buildArgs, pkgs := splitBuildArgs(goArgs)
			cwd, _ := os.Getwd()
			exe := filepath.Join(dir, "app"+toolchain.ExeSuffix())
			if err := toolchain.Build(toolchain.Config{Dir: cwd, Packages: pkgs, BuildArgs: buildArgs}, exe, path); err != nil {
				return err
			}
			if st, err := os.Stat(exe); err == nil {
				fileSize = st.Size()
			}
		}
	} else if len(goArgs) > 0 {
		return fmt.Errorf("-graph and packages are mutually exclusive")
	}
	g, err := graph.Load(path)
	if err != nil {
		return err
	}
	r := g.NewRetention()
	if *why != "" {
		return bloatWhy(os.Stdout, g, r, *why, *top)
	}
	bloatReport(os.Stdout, g, r, *top, fileSize)
	return nil
}

func bloatReport(w io.Writer, g *graph.Graph, r *graph.Retention, top int, fileSize int64) {
	fmt.Fprintf(w, "symbols: %d bytes", r.Total)
	if fileSize > 0 {
		fmt.Fprintf(w, " of a %d-byte binary", fileSize)
	}
	fmt.Fprintf(w, " (linker symbol sizes: code, data, and each function's pc tables and funcdata; not headers, symbol tables, debug information or bss)")
	fmt.Fprintln(w)
	if r.Unreached > 0 {
		fmt.Fprintf(w, "  %d bytes are kept by the linker without a recorded reference\n", r.Unreached)
	}
	if n := r.RetainedBy(func(s *graph.Sym) bool { return s.ReflectOnly }); n > 0 {
		fmt.Fprintf(w, "  %d bytes are kept only because reflection may call any exported method (see the note of go-treeshake build)\n", n)
	}

	// Symbols by retained size. Names of compiler-generated symbols are
	// listed too: a closure or a type descriptor can be what keeps a
	// subsystem.
	syms := make([]*graph.Sym, 0, len(r.Retained))
	for s := range r.Retained {
		syms = append(syms, s)
	}
	sort.Slice(syms, func(i, j int) bool {
		if r.Retained[syms[i]] != r.Retained[syms[j]] {
			return r.Retained[syms[i]] > r.Retained[syms[j]]
		}
		return syms[i].Name < syms[j].Name
	})
	isRoot := map[*graph.Sym]bool{}
	rootPkg := map[string]bool{}
	for _, s := range g.Roots {
		isRoot[s] = true
		rootPkg[s.Pkg] = true
	}
	fmt.Fprintf(w, "\nsymbols by retained size (the symbol and everything only reachable through it):\n")
	fmt.Fprintf(w, "  %10s %8s  %s\n", "retained", "self", "symbol")
	n := 0
	for _, s := range syms {
		if isRoot[s] {
			continue // a root retains what only it reaches; listed, but not removable
		}
		fmt.Fprintf(w, "  %10d %8d  %s\n", r.Retained[s], graph.FileSize(s), symLabel(s))
		if n++; n >= top {
			break
		}
	}

	byPkg := r.RetainedByPackage()
	own := map[string]int64{}
	for s := range r.Retained {
		own[graph.PackageOf(s)] += graph.FileSize(s)
	}
	var pkgs []string
	for p := range byPkg {
		if !rootPkg[p] && p != "" {
			pkgs = append(pkgs, p)
		}
	}
	sort.Slice(pkgs, func(i, j int) bool {
		if byPkg[pkgs[i]] != byPkg[pkgs[j]] {
			return byPkg[pkgs[i]] > byPkg[pkgs[j]]
		}
		return pkgs[i] < pkgs[j]
	})
	var roots []string
	for p := range rootPkg {
		if p != "" {
			roots = append(roots, p)
		}
	}
	sort.Strings(roots)
	fmt.Fprintf(w, "\npackages by retained size (what would go if nothing outside the package referenced it; not listed, because they hold the roots: %s):\n", strings.Join(roots, ", "))
	fmt.Fprintf(w, "  %10s %10s  %s\n", "retained", "own", "package")
	for i, p := range pkgs {
		if i >= top {
			break
		}
		fmt.Fprintf(w, "  %10d %10d  %s\n", byPkg[p], own[p], p)
	}
	fmt.Fprintf(w, "\ngo-treeshake bloat -why <symbol or package> shows what references it.\n")
}

func bloatWhy(w io.Writer, g *graph.Graph, r *graph.Retention, name string, top int) error {
	if s := g.ByName[name]; s != nil {
		if !r.Reachable(s) {
			fmt.Fprintf(w, "%s (%d bytes) is in the binary without a recorded reference (kept by the linker itself)\n", s.Name, graph.FileSize(s))
			return nil
		}
		fmt.Fprintf(w, "%s: %d bytes, retains %d bytes\n", s.Name, graph.FileSize(s), r.Retained[s])
		printPath(w, r.Path(func(x *graph.Sym) bool { return x == s }))
		if ds := r.Dominators(s); len(ds) > 0 {
			fmt.Fprintf(w, "\nevery reference chain passes through (nearest first; removing the references to one of these removes %s):\n", s.Name)
			for _, d := range ds {
				fmt.Fprintf(w, "  %10d  %s\n", r.Retained[d], symLabel(d))
			}
		} else {
			fmt.Fprintf(w, "\nno single symbol keeps it: it is referenced by several independent chains\n")
		}
		printReferrers(w, r, s.In, top)
		return nil
	}
	// A package.
	in := func(s *graph.Sym) bool { return graph.PackageOf(s) == name }
	var own int64
	var entries []graph.Edge
	found := false
	for s := range r.Retained {
		if !in(s) {
			continue
		}
		found = true
		own += graph.FileSize(s)
		for _, e := range s.In {
			if !in(e.From) && r.Reachable(e.From) && !e.Weak {
				entries = append(entries, e)
			}
		}
	}
	if !found {
		return fmt.Errorf("%s: no such symbol or package in the binary", name)
	}
	fmt.Fprintf(w, "package %s: %d bytes of its own, retains %d bytes\n", name, own, r.RetainedBy(in))
	printPath(w, r.Path(in))
	printReferrers(w, r, entries, top)
	return nil
}

func printPath(w io.Writer, path []*graph.Sym) {
	if len(path) == 0 {
		return
	}
	fmt.Fprintf(w, "\nshortest reference chain from a root:\n")
	for i, s := range path {
		fmt.Fprintf(w, "  %s%s\n", strings.Repeat("  ", i), symLabel(s))
	}
}

// printReferrers lists the references into a symbol or package, grouped by
// referring symbol.
func printReferrers(w io.Writer, r *graph.Retention, edges []graph.Edge, top int) {
	type ref struct {
		from    *graph.Sym
		targets []string
	}
	by := map[*graph.Sym]*ref{}
	for _, e := range edges {
		if e.Weak || !r.Reachable(e.From) {
			continue
		}
		x := by[e.From]
		if x == nil {
			x = &ref{from: e.From}
			by[e.From] = x
		}
		x.targets = append(x.targets, symLabel(e.To))
	}
	if len(by) == 0 {
		return
	}
	refs := make([]*ref, 0, len(by))
	for _, x := range by {
		refs = append(refs, x)
	}
	sort.Slice(refs, func(i, j int) bool {
		if len(refs[i].targets) != len(refs[j].targets) {
			return len(refs[i].targets) > len(refs[j].targets)
		}
		return refs[i].from.Name < refs[j].from.Name
	})
	fmt.Fprintf(w, "\nreferenced by %d symbol(s):\n", len(refs))
	for i, x := range refs {
		if i >= top {
			fmt.Fprintf(w, "  ... (%d more; -top raises the limit)\n", len(refs)-top)
			break
		}
		sort.Strings(x.targets)
		x.targets = slices.Compact(x.targets)
		t := x.targets
		if len(t) > 3 {
			t = append(t[:3:3], fmt.Sprintf("+%d more", len(x.targets)-3))
		}
		fmt.Fprintf(w, "  %s -> %s\n", symLabel(x.from), strings.Join(t, ", "))
	}
}

// symLabel names a symbol; compiler-generated ones (pc tables, ...) have
// no name.
func symLabel(s *graph.Sym) string {
	if s.Name != "" {
		return s.Name
	}
	if s.Pkg != "" {
		return fmt.Sprintf("(unnamed %s of %s)", s.Kind, s.Pkg)
	}
	return fmt.Sprintf("(unnamed %s)", s.Kind)
}
