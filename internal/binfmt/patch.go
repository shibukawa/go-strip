package binfmt

import (
	"bytes"
	"debug/elf"
	"debug/macho"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"strings"
)

// PatchInit rewrites an executable so that the named init functions are not
// run. Each disabled slot in its package's inittask is pointed at an existing
// empty function (a bare return), which preserves the order of the remaining
// init functions and every relocation.
//
// This changes run-time behavior only (skipped work, fewer allocations); the
// file does not get smaller because without relocation information the code
// and data cannot be moved. Use `go-treeshake build` for size reduction.
func PatchInit(in, out string, disable []string, log io.Writer) error {
	b, err := Open(in)
	if err != nil {
		return err
	}
	if b.Format == "wasm" {
		return fmt.Errorf("patching wasm is not supported")
	}
	if b.Format == "macho" {
		if err := checkNoChainedFixups(in); err != nil {
			return err
		}
	}
	tasks, err := b.InitTasks()
	if err != nil {
		return err
	}
	noop := b.findNoop()
	if noop == nil {
		return fmt.Errorf("no empty function found to use as replacement")
	}
	fmt.Fprintf(log, "replacement: %s at %#x\n", noop.Name, noop.Addr)
	data, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, d := range disable {
		want[strings.TrimSpace(d)] = true
	}
	n := 0
	for _, t := range tasks {
		for i, f := range t.Fns {
			if f == nil || !want[f.Name] {
				continue
			}
			slot := t.Addr + 8 + uint64(i)*uint64(b.PtrSize)
			if err := b.writePtr(data, slot, noop.Addr); err != nil {
				return err
			}
			fmt.Fprintf(log, "disabled %s (slot %#x in %s)\n", f.Name, slot, t.Sym.Name)
			delete(want, f.Name)
			n++
		}
	}
	for w := range want {
		return fmt.Errorf("init function %s not found in any init task", w)
	}
	if n == 0 {
		return fmt.Errorf("nothing patched")
	}
	return os.WriteFile(out, data, 0o755)
}

// findNoop returns a function whose first instruction is a return.
func (b *Binary) findNoop() *Sym {
	var ret []byte
	switch b.Arch {
	case "amd64", "386":
		ret = []byte{0xc3}
	case "arm64":
		ret = []byte{0xc0, 0x03, 0x5f, 0xd6}
	default:
		return nil
	}
	if s := b.Lookup("runtime.mapinitnoop"); s != nil {
		return s
	}
	for _, s := range b.Syms {
		if s.Kind != 'T' || s.Size == 0 {
			continue
		}
		code, err := b.Read(s.Addr, len(ret))
		if err == nil && bytes.Equal(code, ret) {
			return s
		}
	}
	return nil
}

func (b *Binary) fileOffset(addr uint64) (uint64, error) {
	s := b.SectionAt(addr)
	if s == nil || s.FileSize == 0 {
		return 0, fmt.Errorf("address %#x has no file data", addr)
	}
	return s.FileOff + addr - s.Addr, nil
}

// writePtr stores a pointer value. For PIE ELF the value lives in the
// R_*_RELATIVE addend; otherwise the absolute value is in the section data
// (PE base relocations and Mach-O rebase opcodes keep applying to the slot).
func (b *Binary) writePtr(data []byte, addr, val uint64) error {
	if _, ok := b.relocs[addr]; ok {
		return b.patchRelaAddend(data, addr, val)
	}
	off, err := b.fileOffset(addr)
	if err != nil {
		return err
	}
	if b.PtrSize == 8 {
		b.Order.PutUint64(data[off:], val)
	} else {
		b.Order.PutUint32(data[off:], uint32(val))
	}
	return nil
}

func (b *Binary) patchRelaAddend(data []byte, addr, val uint64) error {
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return err
	}
	for _, s := range f.Sections {
		if s.Type != elf.SHT_RELA {
			continue
		}
		for i := uint64(0); i+24 <= s.Size; i += 24 {
			o := s.Offset + i
			if f.ByteOrder.Uint64(data[o:]) == addr {
				f.ByteOrder.PutUint64(data[o+16:], val)
				return nil
			}
		}
	}
	return fmt.Errorf("relocation for %#x not found", addr)
}

func checkNoChainedFixups(path string) error {
	f, err := macho.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, l := range f.Loads {
		raw := l.Raw()
		if len(raw) >= 4 && binary.LittleEndian.Uint32(raw) == 0x80000034 { // LC_DYLD_CHAINED_FIXUPS
			return fmt.Errorf("Mach-O with chained fixups is not supported")
		}
	}
	return nil
}
