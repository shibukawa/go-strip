package binfmt

import (
	"fmt"
	"strings"

	"golang.org/x/arch/x86/x86asm"
)

// RefGraph is a symbol reference graph recovered from the binary alone, by
// disassembling code (amd64, arm64) and scanning data for pointers. wasm only
// has direct call edges.
//
// It is an approximation: references encoded as 32-bit offsets (method
// tables in type descriptors, pclntab) are not recovered. Use it for
// diagnostics; the source-based pipeline is what makes decisions.
type RefGraph struct {
	B   *Binary
	Out map[*Sym][]*Sym
}

// References builds the reference graph.
func (b *Binary) References() (*RefGraph, error) {
	g := &RefGraph{B: b, Out: map[*Sym][]*Sym{}}
	add := func(from *Sym, addr uint64) {
		to := b.SymAt(addr)
		if to != nil && to != from {
			g.Out[from] = append(g.Out[from], to)
		}
	}
	if b.Format == "wasm" {
		base := b.Wasm.NumImportedFuncs
		bySym := map[int]*Sym{}
		for _, s := range b.Syms {
			bySym[int(s.Addr>>16)] = s
		}
		for _, f := range b.Wasm.Funcs {
			from := bySym[f.Index]
			for _, c := range f.Calls {
				if c >= base {
					if to := bySym[c]; to != nil {
						g.Out[from] = append(g.Out[from], to)
					}
				}
			}
		}
		return g, nil
	}
	if b.Arch != "amd64" && b.Arch != "arm64" {
		return nil, fmt.Errorf("reference recovery not implemented for %s", b.Arch)
	}
	for _, s := range b.Syms {
		sec := b.SectionAt(s.Addr)
		if sec == nil || sec.data == nil || s.Size == 0 {
			continue
		}
		off := s.Addr - sec.Addr
		end := min(off+s.Size, uint64(len(sec.data)))
		if off >= end {
			continue
		}
		code := sec.data[off:end]
		switch sec.Kind {
		case 'T':
			if b.Arch == "amd64" {
				scanAMD64(s, code, add)
			} else {
				scanARM64(s, code, add, b.Order.Uint32)
			}
		case 'D', 'R':
			if skipDataScan(s.Name) {
				continue
			}
			ps := uint64(b.PtrSize)
			for a := (s.Addr + ps - 1) &^ (ps - 1); a+ps <= s.Addr+s.Size; a += ps {
				v, err := b.Ptr(a)
				if err != nil || v == 0 {
					continue
				}
				if b.SectionAt(v) != nil {
					add(s, v)
				}
			}
		}
	}
	return g, nil
}

func skipDataScan(name string) bool {
	// Large tables without pointers.
	return name == "runtime.pclntab" || strings.HasPrefix(name, "runtime.pclntab") ||
		name == "runtime.findfunctab" || name == "runtime.symtab" || strings.HasPrefix(name, "go:func.")
}

func scanAMD64(s *Sym, code []byte, add func(*Sym, uint64)) {
	pc := s.Addr
	for i := 0; i < len(code); {
		inst, err := x86asm.Decode(code[i:], 64)
		if err != nil || inst.Len == 0 {
			i++
			pc++
			continue
		}
		next := pc + uint64(inst.Len)
		for _, a := range inst.Args {
			switch a := a.(type) {
			case x86asm.Mem:
				if a.Base == x86asm.RIP {
					add(s, uint64(int64(next)+a.Disp))
				}
			case x86asm.Rel:
				add(s, uint64(int64(next)+int64(a)))
			}
		}
		i += inst.Len
		pc = next
	}
}

func sext(v uint64, bits uint) int64 {
	return int64(v<<(64-bits)) >> (64 - bits)
}

// scanARM64 recovers ADRP+ADD/LDR/STR pairs, ADR, literal loads and
// branches by decoding the raw encodings.
func scanARM64(s *Sym, code []byte, add func(*Sym, uint64), u32 func([]byte) uint32) {
	var page [32]uint64
	var valid [32]bool
	for i := 0; i+4 <= len(code); i += 4 {
		pc := s.Addr + uint64(i)
		enc := u32(code[i:])
		switch {
		case enc&0x9F000000 == 0x90000000: // ADRP
			rd := enc & 31
			imm := (uint64(enc>>5)&0x7FFFF)<<2 | uint64(enc>>29)&3
			page[rd] = uint64(int64(pc&^0xfff) + sext(imm, 21)<<12)
			valid[rd] = true
			continue
		case enc&0x9F000000 == 0x10000000: // ADR
			imm := (uint64(enc>>5)&0x7FFFF)<<2 | uint64(enc>>29)&3
			add(s, uint64(int64(pc)+sext(imm, 21)))
		case enc&0xFF800000 == 0x91000000: // ADD (immediate, 64-bit)
			rn := (enc >> 5) & 31
			if valid[rn] {
				imm := uint64(enc>>10) & 0xfff
				if enc>>22&1 == 1 {
					imm <<= 12
				}
				add(s, page[rn]+imm)
			}
		case enc&0x3B000000 == 0x39000000: // LDR/STR (unsigned immediate)
			rn := (enc >> 5) & 31
			if valid[rn] {
				scale := enc >> 30
				if enc&0x04800000 == 0x04800000 { // 128-bit SIMD
					scale = 4
				}
				add(s, page[rn]+uint64((enc>>10)&0xfff)<<scale)
			}
		case enc&0x3B000000 == 0x18000000: // LDR (literal)
			add(s, uint64(int64(pc)+sext(uint64(enc>>5)&0x7FFFF, 19)<<2))
		case enc&0x7C000000 == 0x14000000: // B, BL
			add(s, uint64(int64(pc)+sext(uint64(enc)&0x3FFFFFF, 26)<<2))
		}
		// Any other instruction may clobber registers; keep the ADRP
		// pages (Go emits ADRP immediately before its use).
	}
}

// InitOnly classifies symbols: live (reachable from the entry point without
// running init functions) versus reachable only through init functions.
type InitOnly struct {
	Live     map[*Sym]bool
	InitOnly map[*Sym]bool
	// Exclusive maps each init function to the init-only symbols it
	// reaches (a symbol may be attributed to several).
	Exclusive map[*Sym][]*Sym
}

// AnalyzeInitOnly runs the classification. tasks may be nil (wasm), in
// which case init functions are recognized by name.
func (g *RefGraph) AnalyzeInitOnly(tasks []*InitTask) *InitOnly {
	b := g.B
	var roots []*Sym
	if e := b.SymAt(b.Entry); e != nil && b.Entry != 0 {
		roots = append(roots, e)
	}
	for _, s := range b.Syms {
		if strings.HasPrefix(s.Name, "_rt0_") || s.Name == "runtime.main" || s.Name == "main.main" ||
			b.Format == "wasm" && (s.Name == "_rt0_wasm_js" || s.Name == "_rt0_wasm_wasip1" || s.Name == "wasm_export_run" || s.Name == "wasm_export_resume" || s.Name == "wasm_export_getsp") {
			roots = append(roots, s)
		}
	}
	var inits []*Sym
	isInit := map[*Sym]bool{}
	for _, t := range tasks {
		for _, f := range t.Fns {
			if f != nil && !isInit[f] {
				isInit[f] = true
				inits = append(inits, f)
			}
		}
	}
	if tasks == nil {
		for _, s := range b.Syms {
			if s.Kind == 'T' && isInitName(s.Name) {
				isInit[s] = true
				inits = append(inits, s)
			}
		}
	}
	walk := func(start []*Sym, stopAtInit bool) map[*Sym]bool {
		seen := map[*Sym]bool{}
		stack := append([]*Sym(nil), start...)
		for len(stack) > 0 {
			s := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[s] {
				continue
			}
			seen[s] = true
			task := strings.HasSuffix(s.Name, "..inittask")
			for _, t := range g.Out[s] {
				if stopAtInit && (task && t.Kind == 'T' || isInit[t]) {
					continue
				}
				if !stopAtInit && (isInit[t] || strings.HasSuffix(t.Name, "..inittask") || strings.HasSuffix(t.Name, ".inittasks") || t.Name == "runtime.firstmoduledata") {
					// Attribute to this init function only what it
					// reaches without going through other init code.
					continue
				}
				stack = append(stack, t)
			}
		}
		return seen
	}
	res := &InitOnly{Live: walk(roots, true), InitOnly: map[*Sym]bool{}, Exclusive: map[*Sym][]*Sym{}}
	for _, f := range inits {
		for s := range walk([]*Sym{f}, false) {
			if !res.Live[s] {
				res.InitOnly[s] = true
				res.Exclusive[f] = append(res.Exclusive[f], s)
			}
		}
	}
	return res
}

func isInitName(n string) bool {
	i := strings.LastIndex(n, "/")
	rest := n[i+1:]
	j := strings.IndexByte(rest, '.')
	if j < 0 {
		return false
	}
	rest = rest[j+1:]
	if rest == "init" {
		return true
	}
	for _, p := range []string{"init.", "map.init."} {
		if s, ok := strings.CutPrefix(rest, p); ok && s != "" && strings.Trim(s, "0123456789") == "" {
			return true
		}
	}
	return false
}
