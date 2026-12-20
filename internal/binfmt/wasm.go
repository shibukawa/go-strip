package binfmt

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// WasmModule is the subset of a WebAssembly module go-treeshake needs.
type WasmModule struct {
	NumImportedFuncs int
	Funcs            []WasmFunc // defined functions, index = NumImportedFuncs + i
	DataSize         uint64     // total bytes of data segments
	DataSegs         []WasmData
	SectionSizes     map[string]uint64
}

// WasmFunc is a defined function.
type WasmFunc struct {
	Index int
	Name  string
	Body  []byte // code (locals + instructions)
	Calls []int  // function indices called directly
}

// WasmData is an active data segment placed at a constant address.
type WasmData struct {
	Addr uint64
	Data []byte
}

type wreader struct {
	b   []byte
	off int
	err error
}

func (r *wreader) byte1() byte {
	if r.off >= len(r.b) {
		r.err = errors.New("unexpected end of wasm data")
		return 0
	}
	c := r.b[r.off]
	r.off++
	return c
}

func (r *wreader) uleb() uint64 {
	var v uint64
	var shift uint
	for {
		c := r.byte1()
		if r.err != nil {
			return 0
		}
		v |= uint64(c&0x7f) << shift
		if c&0x80 == 0 {
			return v
		}
		shift += 7
	}
}

func (r *wreader) sleb() int64 {
	var v int64
	var shift uint
	var c byte
	for {
		c = r.byte1()
		if r.err != nil {
			return 0
		}
		v |= int64(c&0x7f) << shift
		shift += 7
		if c&0x80 == 0 {
			break
		}
	}
	if shift < 64 && c&0x40 != 0 {
		v |= -1 << shift
	}
	return v
}

func (r *wreader) bytes(n int) []byte {
	if r.off+n > len(r.b) {
		r.err = errors.New("unexpected end of wasm data")
		return nil
	}
	s := r.b[r.off : r.off+n]
	r.off += n
	return s
}

func (r *wreader) name() string { return string(r.bytes(int(r.uleb()))) }

// openWasm parses a module produced by the Go toolchain (GOARCH=wasm). Code
// symbols are the defined functions (named by the "name" custom section); the
// virtual address of function i is i<<16, matching Go's wasm PC encoding.
// Data symbols are not named in wasm output, so data is only reported in
// aggregate (per segment).
func (b *Binary) openWasm(data []byte) error {
	b.Format = "wasm"
	b.Arch = "wasm"
	b.PtrSize = 8
	b.Order = binary.LittleEndian
	m := &WasmModule{SectionSizes: map[string]uint64{}}
	b.Wasm = m
	r := &wreader{b: data, off: 8}
	var funcTypes int
	names := map[int]string{}
	for r.off < len(data) && r.err == nil {
		id := r.byte1()
		size := int(r.uleb())
		body := r.bytes(size)
		if r.err != nil {
			return r.err
		}
		sr := &wreader{b: body}
		secName := fmt.Sprintf("section-%d", id)
		switch id {
		case 0:
			n := sr.name()
			secName = "custom:" + n
			if n == "name" {
				for sr.off < len(sr.b) && sr.err == nil {
					sub := sr.byte1()
					sz := int(sr.uleb())
					sb := sr.bytes(sz)
					if sub != 1 {
						continue
					}
					nr := &wreader{b: sb}
					cnt := int(nr.uleb())
					for i := 0; i < cnt && nr.err == nil; i++ {
						idx := int(nr.uleb())
						names[idx] = nr.name()
					}
				}
			}
		case 1:
			secName = "type"
		case 2:
			secName = "import"
			cnt := int(sr.uleb())
			for i := 0; i < cnt && sr.err == nil; i++ {
				sr.name()
				sr.name()
				kind := sr.byte1()
				switch kind {
				case 0:
					sr.uleb()
					m.NumImportedFuncs++
				case 1:
					sr.byte1()
					skipLimits(sr)
				case 2:
					skipLimits(sr)
				case 3:
					sr.byte1()
					sr.byte1()
				}
			}
		case 3:
			secName = "function"
			funcTypes = int(sr.uleb())
		case 10:
			secName = "code"
			cnt := int(sr.uleb())
			for i := 0; i < cnt && sr.err == nil; i++ {
				sz := int(sr.uleb())
				fb := sr.bytes(sz)
				m.Funcs = append(m.Funcs, WasmFunc{Index: m.NumImportedFuncs + i, Body: fb})
			}
		case 11:
			secName = "data"
			cnt := int(sr.uleb())
			for i := 0; i < cnt && sr.err == nil; i++ {
				flags := sr.uleb()
				var addr uint64
				if flags == 2 {
					sr.uleb()
				}
				if flags == 0 || flags == 2 {
					// init expr: i32.const N end
					op := sr.byte1()
					if op == 0x41 || op == 0x42 {
						addr = uint64(sr.sleb())
					}
					for sr.byte1() != 0x0b && sr.err == nil {
					}
				}
				n := int(sr.uleb())
				d := sr.bytes(n)
				m.DataSegs = append(m.DataSegs, WasmData{Addr: addr, Data: d})
				m.DataSize += uint64(n)
			}
		}
		m.SectionSizes[secName] += uint64(size)
	}
	if r.err != nil {
		return r.err
	}
	_ = funcTypes
	for i := range m.Funcs {
		f := &m.Funcs[i]
		f.Name = names[f.Index]
		if f.Name == "" {
			f.Name = fmt.Sprintf("func%d", f.Index)
		}
		f.Calls = wasmCalls(f.Body)
		b.Syms = append(b.Syms, &Sym{Name: f.Name, Addr: uint64(f.Index) << 16, Size: uint64(len(f.Body)), Kind: 'T'})
	}
	b.Sections = append(b.Sections, &Section{Name: "code", Addr: 0, Size: uint64(len(m.Funcs)+m.NumImportedFuncs+1) << 16, Kind: 'T'})
	for i, d := range m.DataSegs {
		b.Sections = append(b.Sections, &Section{Name: fmt.Sprintf("data%d", i), Addr: d.Addr, Size: uint64(len(d.Data)), FileSize: uint64(len(d.Data)), Kind: 'D', data: d.Data})
	}
	return nil
}

func skipLimits(r *wreader) {
	if r.byte1()&1 != 0 {
		r.uleb()
		r.uleb()
	} else {
		r.uleb()
	}
}

// wasmCalls decodes a function body and returns direct call targets. It
// understands the MVP instruction set plus the extensions the Go compiler
// emits (sign extension, saturating conversion, bulk memory).
func wasmCalls(body []byte) []int {
	r := &wreader{b: body}
	nloc := int(r.uleb())
	for i := 0; i < nloc && r.err == nil; i++ {
		r.uleb()
		r.byte1()
	}
	var calls []int
	seen := map[int]bool{}
	for r.off < len(body) && r.err == nil {
		op := r.byte1()
		switch {
		case op == 0x10: // call
			idx := int(r.uleb())
			if !seen[idx] {
				seen[idx] = true
				calls = append(calls, idx)
			}
		case op == 0x11: // call_indirect
			r.uleb()
			r.uleb()
		case op == 0x02 || op == 0x03 || op == 0x04: // block/loop/if blocktype
			c := r.b[r.off]
			if c == 0x40 || c >= 0x7b && c <= 0x7f || c == 0x70 || c == 0x6f {
				r.off++
			} else {
				r.sleb()
			}
		case op == 0x0c || op == 0x0d: // br, br_if
			r.uleb()
		case op == 0x0e: // br_table
			n := int(r.uleb())
			for i := 0; i <= n && r.err == nil; i++ {
				r.uleb()
			}
		case op >= 0x20 && op <= 0x24: // local/global get/set/tee
			r.uleb()
		case op >= 0x28 && op <= 0x3e: // loads/stores: align, offset
			r.uleb()
			r.uleb()
		case op == 0x3f || op == 0x40: // memory.size/grow
			r.byte1()
		case op == 0x41: // i32.const
			r.sleb()
		case op == 0x42: // i64.const
			r.sleb()
		case op == 0x43:
			r.bytes(4)
		case op == 0x44:
			r.bytes(8)
		case op == 0xfc:
			sub := r.uleb()
			switch sub {
			case 8: // memory.init
				r.uleb()
				r.byte1()
			case 9: // data.drop
				r.uleb()
			case 10: // memory.copy
				r.byte1()
				r.byte1()
			case 11: // memory.fill
				r.byte1()
			}
		case op == 0x1c: // select t*
			n := int(r.uleb())
			r.bytes(n)
		default:
			// no immediates
		}
	}
	return calls
}
