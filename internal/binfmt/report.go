package binfmt

import (
	"debug/buildinfo"
	"fmt"
	"io"
	"sort"
)

// PkgSizes sums symbol sizes per package, split into text and data.
func (b *Binary) PkgSizes() map[string][2]uint64 {
	out := map[string][2]uint64{}
	for _, s := range b.Syms {
		p := PkgOf(s.Name)
		v := out[p]
		if s.Kind == 'T' {
			v[0] += s.Size
		} else if s.Kind != 'B' {
			v[1] += s.Size
		}
		out[p] = v
	}
	return out
}

// Report prints a human readable analysis of b.
func Report(w io.Writer, b *Binary, top int) error {
	fmt.Fprintf(w, "file:    %s\nformat:  %s/%s, %d bytes\n", b.Path, b.Format, b.Arch, b.Size)
	if bi, err := buildinfo.ReadFile(b.Path); err == nil {
		fmt.Fprintf(w, "go:      %s (%s)\n", bi.GoVersion, bi.Path)
	}
	fmt.Fprintf(w, "symbols: %d\n\n", len(b.Syms))
	fmt.Fprintln(w, "sections:")
	for _, s := range b.Sections {
		if b.Format == "wasm" && s.Kind == 'D' {
			continue
		}
		fmt.Fprintf(w, "  %-24s %c %10d\n", s.Name, s.Kind, s.Size)
	}
	if b.Wasm != nil {
		fmt.Fprintf(w, "  %-24s %c %10d (%d segments)\n", "data segments", 'D', b.Wasm.DataSize, len(b.Wasm.DataSegs))
		var names []string
		for n := range b.Wasm.SectionSizes {
			names = append(names, n)
		}
		sort.Strings(names)
		fmt.Fprintln(w, "wasm sections:")
		for _, n := range names {
			fmt.Fprintf(w, "  %-24s %10d\n", n, b.Wasm.SectionSizes[n])
		}
	}

	type kv struct {
		k string
		v [2]uint64
	}
	var pk []kv
	for k, v := range b.PkgSizes() {
		pk = append(pk, kv{k, v})
	}
	sort.Slice(pk, func(i, j int) bool { return pk[i].v[0]+pk[i].v[1] > pk[j].v[0]+pk[j].v[1] })
	fmt.Fprintf(w, "\nlargest packages (text + data, symbol sizes):\n")
	for i, p := range pk {
		if i >= top {
			break
		}
		fmt.Fprintf(w, "  %-50s %9d text %9d data\n", p.k, p.v[0], p.v[1])
	}

	tasks, terr := b.InitTasks()
	if terr != nil {
		fmt.Fprintf(w, "\ninit tasks: %v\n", terr)
	} else {
		n := 0
		for _, t := range tasks {
			n += len(t.Fns)
		}
		fmt.Fprintf(w, "\ninit tasks (execution order): %d packages, %d init functions\n", len(tasks), n)
		for _, t := range tasks {
			fmt.Fprintf(w, "  %s\n", t.Pkg())
			for i, f := range t.Fns {
				if f == nil {
					fmt.Fprintf(w, "      %#x ?\n", t.FnAddrs[i])
					continue
				}
				fmt.Fprintf(w, "      %-56s %6d bytes\n", f.Name, f.Size)
			}
		}
	}

	g, err := b.References()
	if err != nil {
		fmt.Fprintf(w, "\ninit-only estimate: %v\n", err)
		return nil
	}
	res := g.AnalyzeInitOnly(tasks)
	var total uint64
	for s := range res.InitOnly {
		total += s.Size
	}
	fmt.Fprintf(w, "\ninit-only estimate (binary-only analysis, approximate): %d symbols, %d bytes\n", len(res.InitOnly), total)
	type fe struct {
		f    *Sym
		size uint64
		n    int
	}
	var fes []fe
	for f, syms := range res.Exclusive {
		var sz uint64
		for _, s := range syms {
			sz += s.Size
		}
		fes = append(fes, fe{f, sz, len(syms)})
	}
	sort.Slice(fes, func(i, j int) bool { return fes[i].size > fes[j].size })
	fmt.Fprintln(w, "  init functions by bytes reachable only through them:")
	for i, e := range fes {
		if i >= top {
			break
		}
		fmt.Fprintf(w, "    %-56s %8d bytes in %d symbols\n", e.f.Name, e.size, e.n)
	}
	return nil
}

// Diff prints per-package size changes between two binaries.
func Diff(w io.Writer, a, b *Binary) error {
	pa, pb := a.PkgSizes(), b.PkgSizes()
	keys := map[string]bool{}
	for k := range pa {
		keys[k] = true
	}
	for k := range pb {
		keys[k] = true
	}
	type row struct {
		k    string
		d    int64
		a, b uint64
	}
	var rows []row
	for k := range keys {
		x, y := pa[k][0]+pa[k][1], pb[k][0]+pb[k][1]
		if x != y {
			rows = append(rows, row{k, int64(y) - int64(x), x, y})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].d < rows[j].d })
	fmt.Fprintf(w, "file size: %d -> %d (%+d)\n", a.Size, b.Size, b.Size-a.Size)
	fmt.Fprintf(w, "%-50s %10s %10s %10s\n", "package", "before", "after", "delta")
	for _, r := range rows {
		fmt.Fprintf(w, "%-50s %10d %10d %+10d\n", r.k, r.a, r.b, r.d)
	}
	// Symbols that disappeared.
	var gone []*Sym
	for _, s := range a.Syms {
		if b.Lookup(s.Name) == nil {
			gone = append(gone, s)
		}
	}
	sort.Slice(gone, func(i, j int) bool { return gone[i].Size > gone[j].Size })
	fmt.Fprintf(w, "\n%d symbols removed; largest:\n", len(gone))
	for i, s := range gone {
		if i >= 25 {
			break
		}
		fmt.Fprintf(w, "  %c %8d %s\n", s.Kind, s.Size, s.Name)
	}
	return nil
}
