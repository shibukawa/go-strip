// Package binfmt reads Go executables in ELF, PE, Mach-O and WebAssembly
// format into a common model (sections, symbols, virtual-address reads) so
// that init tasks can be decoded, references recovered by disassembly, and
// sizes attributed to packages.
package binfmt

import (
	"bytes"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/binary"
	"fmt"
	"os"
	"sort"
	"strings"
)

// Sym is a symbol of the executable.
type Sym struct {
	Name string
	Addr uint64
	Size uint64
	Kind byte // 'T' text, 'D' data, 'B' bss, 'R' read-only data
}

// Section is a loaded section.
type Section struct {
	Name     string
	Addr     uint64
	Size     uint64
	FileOff  uint64 // 0 if no file data (bss)
	FileSize uint64
	Kind     byte
	data     []byte
}

// Binary is a parsed executable.
type Binary struct {
	Path     string
	Format   string // "elf", "pe", "macho", "wasm"
	Arch     string // "amd64", "arm64", "386", "arm", "wasm", ...
	PtrSize  int
	Order    binary.ByteOrder
	Size     int64
	Sections []*Section
	Syms     []*Sym // sorted by address
	byName   map[string]*Sym
	relocs   map[uint64]uint64 // PIE: address -> relocated pointer value
	Entry    uint64
	// Wasm holds the WebAssembly specific model (nil otherwise).
	Wasm *WasmModule
}

// Lookup returns the symbol with the given name.
func (b *Binary) Lookup(name string) *Sym { return b.byName[name] }

// SymAt returns the symbol containing addr.
func (b *Binary) SymAt(addr uint64) *Sym {
	i := sort.Search(len(b.Syms), func(i int) bool { return b.Syms[i].Addr > addr })
	if i == 0 {
		return nil
	}
	s := b.Syms[i-1]
	if addr < s.Addr+max(s.Size, 1) {
		return s
	}
	return nil
}

// Section returns the section containing addr.
func (b *Binary) SectionAt(addr uint64) *Section {
	for _, s := range b.Sections {
		if addr >= s.Addr && addr < s.Addr+s.Size {
			return s
		}
	}
	return nil
}

// Read reads n bytes at virtual address addr (zeros for bss).
func (b *Binary) Read(addr uint64, n int) ([]byte, error) {
	s := b.SectionAt(addr)
	if s == nil {
		return nil, fmt.Errorf("address %#x not in any section", addr)
	}
	off := addr - s.Addr
	out := make([]byte, n)
	if off < uint64(len(s.data)) {
		copy(out, s.data[off:])
	}
	return out, nil
}

// Ptr reads a pointer at addr, applying load-time relocations for PIE.
func (b *Binary) Ptr(addr uint64) (uint64, error) {
	if v, ok := b.relocs[addr]; ok {
		return v, nil
	}
	d, err := b.Read(addr, b.PtrSize)
	if err != nil {
		return 0, err
	}
	if b.PtrSize == 8 {
		return b.Order.Uint64(d), nil
	}
	return uint64(b.Order.Uint32(d)), nil
}

// Open parses an executable.
func Open(path string) (*Binary, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b := &Binary{Path: path, Size: int64(len(data)), byName: map[string]*Sym{}}
	switch {
	case bytes.HasPrefix(data, []byte("\x7fELF")):
		err = b.openELF(data)
	case bytes.HasPrefix(data, []byte("MZ")):
		err = b.openPE(data)
	case bytes.HasPrefix(data, []byte{0xcf, 0xfa, 0xed, 0xfe}), bytes.HasPrefix(data, []byte{0xce, 0xfa, 0xed, 0xfe}):
		err = b.openMachO(data)
	case bytes.HasPrefix(data, []byte("\x00asm")):
		err = b.openWasm(data)
	default:
		return nil, fmt.Errorf("%s: unknown executable format", path)
	}
	if err != nil {
		return nil, err
	}
	b.finish()
	return b, nil
}

func (b *Binary) finish() {
	sort.Slice(b.Syms, func(i, j int) bool {
		if b.Syms[i].Addr != b.Syms[j].Addr {
			return b.Syms[i].Addr < b.Syms[j].Addr
		}
		return b.Syms[i].Size > b.Syms[j].Size
	})
	// Formats without symbol sizes: size up to the next symbol in the
	// same section.
	for i, s := range b.Syms {
		if s.Size != 0 {
			continue
		}
		sec := b.SectionAt(s.Addr)
		if sec == nil {
			continue
		}
		end := sec.Addr + sec.Size
		for j := i + 1; j < len(b.Syms); j++ {
			if b.Syms[j].Addr > s.Addr {
				end = min(end, b.Syms[j].Addr)
				break
			}
		}
		s.Size = end - s.Addr
	}
	for _, s := range b.Syms {
		if _, ok := b.byName[s.Name]; !ok {
			b.byName[s.Name] = s
		}
	}
}

func archFromELF(m elf.Machine) string {
	switch m {
	case elf.EM_X86_64:
		return "amd64"
	case elf.EM_AARCH64:
		return "arm64"
	case elf.EM_386:
		return "386"
	case elf.EM_ARM:
		return "arm"
	case elf.EM_RISCV:
		return "riscv64"
	case elf.EM_PPC64:
		return "ppc64"
	case elf.EM_S390:
		return "s390x"
	case elf.EM_LOONGARCH:
		return "loong64"
	}
	return m.String()
}

func (b *Binary) openELF(data []byte) error {
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return err
	}
	b.Format = "elf"
	b.Arch = archFromELF(f.Machine)
	b.Order = f.ByteOrder
	b.PtrSize = 8
	if f.Class == elf.ELFCLASS32 {
		b.PtrSize = 4
	}
	b.Entry = f.Entry
	for _, s := range f.Sections {
		if s.Flags&elf.SHF_ALLOC == 0 || s.Addr == 0 {
			continue
		}
		sec := &Section{Name: s.Name, Addr: s.Addr, Size: s.Size}
		switch {
		case s.Flags&elf.SHF_EXECINSTR != 0:
			sec.Kind = 'T'
		case s.Type == elf.SHT_NOBITS:
			sec.Kind = 'B'
		case s.Flags&elf.SHF_WRITE != 0:
			sec.Kind = 'D'
		default:
			sec.Kind = 'R'
		}
		if s.Type != elf.SHT_NOBITS {
			sec.FileOff, sec.FileSize = s.Offset, s.Size
			sec.data = data[s.Offset : s.Offset+s.Size]
		}
		b.Sections = append(b.Sections, sec)
	}
	syms, _ := f.Symbols()
	for _, s := range syms {
		if s.Section == elf.SHN_UNDEF || s.Value == 0 {
			continue
		}
		t := elf.ST_TYPE(s.Info)
		if t != elf.STT_FUNC && t != elf.STT_OBJECT && t != elf.STT_NOTYPE {
			continue
		}
		sym := &Sym{Name: s.Name, Addr: s.Value, Size: s.Size}
		if sec := b.SectionAt(s.Value); sec != nil {
			sym.Kind = sec.Kind
		}
		b.Syms = append(b.Syms, sym)
	}
	// PIE: R_*_RELATIVE relocations hold pointer values.
	if f.Type == elf.ET_DYN {
		b.relocs = map[uint64]uint64{}
		for _, s := range f.Sections {
			if s.Type != elf.SHT_RELA {
				continue
			}
			rd, err := s.Data()
			if err != nil {
				continue
			}
			for i := 0; i+24 <= len(rd) && b.PtrSize == 8; i += 24 {
				off := f.ByteOrder.Uint64(rd[i:])
				info := f.ByteOrder.Uint64(rd[i+8:])
				add := f.ByteOrder.Uint64(rd[i+16:])
				typ := uint32(info)
				if typ == uint32(elf.R_X86_64_RELATIVE) && f.Machine == elf.EM_X86_64 ||
					typ == uint32(elf.R_AARCH64_RELATIVE) && f.Machine == elf.EM_AARCH64 {
					b.relocs[off] = add
				}
			}
		}
	}
	return nil
}

func (b *Binary) openPE(data []byte) error {
	f, err := pe.NewFile(bytes.NewReader(data))
	if err != nil {
		return err
	}
	b.Format = "pe"
	b.Order = binary.LittleEndian
	var base uint64
	switch oh := f.OptionalHeader.(type) {
	case *pe.OptionalHeader64:
		base = oh.ImageBase
		b.PtrSize = 8
		b.Entry = base + uint64(oh.AddressOfEntryPoint)
	case *pe.OptionalHeader32:
		base = uint64(oh.ImageBase)
		b.PtrSize = 4
		b.Entry = base + uint64(oh.AddressOfEntryPoint)
	}
	switch f.Machine {
	case pe.IMAGE_FILE_MACHINE_AMD64:
		b.Arch = "amd64"
	case pe.IMAGE_FILE_MACHINE_ARM64:
		b.Arch = "arm64"
	case pe.IMAGE_FILE_MACHINE_I386:
		b.Arch = "386"
	default:
		b.Arch = fmt.Sprintf("pe-machine-%#x", f.Machine)
	}
	for _, s := range f.Sections {
		sec := &Section{Name: s.Name, Addr: base + uint64(s.VirtualAddress), Size: uint64(max(s.VirtualSize, s.Size))}
		switch {
		case s.Characteristics&pe.IMAGE_SCN_CNT_CODE != 0:
			sec.Kind = 'T'
		case s.Characteristics&pe.IMAGE_SCN_CNT_UNINITIALIZED_DATA != 0:
			sec.Kind = 'B'
		case s.Characteristics&pe.IMAGE_SCN_MEM_WRITE != 0:
			sec.Kind = 'D'
		default:
			sec.Kind = 'R'
		}
		if s.Offset != 0 && s.Size != 0 {
			sec.FileOff, sec.FileSize = uint64(s.Offset), uint64(s.Size)
			sec.data = data[s.Offset : s.Offset+s.Size]
		}
		b.Sections = append(b.Sections, sec)
	}
	for _, s := range f.Symbols {
		if s.SectionNumber <= 0 || int(s.SectionNumber) > len(f.Sections) {
			continue
		}
		sec := f.Sections[s.SectionNumber-1]
		addr := base + uint64(sec.VirtualAddress) + uint64(s.Value)
		sym := &Sym{Name: s.Name, Addr: addr}
		if bs := b.SectionAt(addr); bs != nil {
			sym.Kind = bs.Kind
		}
		b.Syms = append(b.Syms, sym)
	}
	return nil
}

func (b *Binary) openMachO(data []byte) error {
	f, err := macho.NewFile(bytes.NewReader(data))
	if err != nil {
		return err
	}
	b.Format = "macho"
	b.Order = f.ByteOrder
	b.PtrSize = 8
	switch f.Cpu {
	case macho.CpuAmd64:
		b.Arch = "amd64"
	case macho.CpuArm64:
		b.Arch = "arm64"
	default:
		b.Arch = f.Cpu.String()
	}
	for _, s := range f.Sections {
		sec := &Section{Name: s.Seg + "," + s.Name, Addr: s.Addr, Size: s.Size}
		switch {
		case s.Seg == "__TEXT" && s.Name == "__text":
			sec.Kind = 'T'
		case s.Name == "__bss" || s.Name == "__noptrbss" || s.Flags&0xff == 1 /* S_ZEROFILL */ :
			sec.Kind = 'B'
		case s.Seg == "__DATA" || s.Seg == "__DATA_CONST":
			sec.Kind = 'D'
		default:
			sec.Kind = 'R'
		}
		if sec.Kind != 'B' && s.Offset != 0 {
			sec.FileOff, sec.FileSize = uint64(s.Offset), s.Size
			sec.data = data[s.Offset : uint64(s.Offset)+s.Size]
		}
		b.Sections = append(b.Sections, sec)
	}
	if f.Symtab != nil {
		for _, s := range f.Symtab.Syms {
			if s.Sect == 0 || s.Value == 0 || s.Type&0x0e != 0x0e /* N_SECT */ {
				continue
			}
			name := strings.TrimPrefix(s.Name, "_")
			sym := &Sym{Name: name, Addr: s.Value}
			if bs := b.SectionAt(s.Value); bs != nil {
				sym.Kind = bs.Kind
			}
			b.Syms = append(b.Syms, sym)
		}
	}
	return nil
}

// PkgOf returns the Go package path of a symbol name (best effort).
func PkgOf(name string) string {
	switch {
	case strings.HasPrefix(name, "go:"), strings.HasPrefix(name, "type:"), strings.HasPrefix(name, "runtime."):
		if strings.HasPrefix(name, "runtime.") {
			return "runtime"
		}
		return "<" + strings.SplitN(name, ".", 2)[0] + ">"
	}
	// Package path ends at the first '.' after the last '/'.
	slash := strings.LastIndex(name, "/")
	if i := strings.IndexByte(name[slash+1:], '.'); i >= 0 {
		return name[:slash+1+i]
	}
	return "<other>"
}
