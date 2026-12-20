package binfmt

import (
	"fmt"
	"strings"
)

// InitTask is a decoded runtime.initTask record:
//
//	type initTask struct {
//		state uint32
//		nfns  uint32
//		// followed by nfns pcs, uintptr sized, one per init function to run
//	}
type InitTask struct {
	Sym     *Sym
	Addr    uint64
	NFns    uint32
	FnAddrs []uint64
	Fns     []*Sym
}

// Pkg returns the package path of the task.
func (t *InitTask) Pkg() string { return strings.TrimSuffix(t.Sym.Name, "..inittask") }

// InitTasks decodes the runtime and main init task lists in execution
// order (runtime first). Not available for wasm, whose data has no symbols.
func (b *Binary) InitTasks() ([]*InitTask, error) {
	if b.Format == "wasm" {
		return nil, fmt.Errorf("init task decoding is not supported for wasm (no data symbols)")
	}
	var out []*InitTask
	found := false
	seen := map[uint64]bool{}
	for _, list := range []string{"go:runtime.inittasks", "go:main.inittasks"} {
		ls := b.Lookup(list)
		if ls == nil {
			continue
		}
		found = true
		for a := ls.Addr; ; a += uint64(b.PtrSize) {
			if ls.Size != 0 && a >= ls.Addr+ls.Size {
				break
			}
			p, err := b.Ptr(a)
			if err != nil {
				break
			}
			ts := b.SymAt(p)
			if ts == nil || ts.Addr != p || !strings.HasSuffix(ts.Name, "..inittask") {
				break
			}
			if seen[p] {
				continue
			}
			seen[p] = true
			t, err := b.decodeTask(ts)
			if err != nil {
				return nil, err
			}
			out = append(out, t)
		}
	}
	if !found {
		return nil, fmt.Errorf("no go:main.inittasks symbol (stripped binary?)")
	}
	return out, nil
}

func (b *Binary) decodeTask(s *Sym) (*InitTask, error) {
	hdr, err := b.Read(s.Addr, 8)
	if err != nil {
		return nil, err
	}
	t := &InitTask{Sym: s, Addr: s.Addr, NFns: b.Order.Uint32(hdr[4:])}
	if t.NFns > 1<<16 {
		return nil, fmt.Errorf("%s: implausible nfns %d", s.Name, t.NFns)
	}
	for i := uint32(0); i < t.NFns; i++ {
		pa := s.Addr + 8 + uint64(i)*uint64(b.PtrSize)
		pc, err := b.Ptr(pa)
		if err != nil {
			return nil, err
		}
		t.FnAddrs = append(t.FnAddrs, pc)
		t.Fns = append(t.Fns, b.SymAt(pc))
	}
	return t, nil
}
