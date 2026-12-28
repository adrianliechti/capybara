//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// Every translation, including guest page-table reads, is scoped to
// registered memory. Never interpret a guest entry as a host address.
func (k *kvmVM) guestPointer(ipa uint64) uintptr {
	slot := k.lookup(ipa)
	if slot == nil {
		return 0
	}
	return k.owner.physical(slot.va+ipa-slot.ipa, vm.Read)
}

// Translate only the instruction fetch. The CPU reported the faulting
// operand's physical address and direction on exit.
func (k *kvmVM) instructionPointer(s *x86Special, va uint64) uintptr {
	if s.cr0&(1<<31) == 0 {
		return k.guestPointer(va)
	}
	root, shift, mask := s.cr3&physMask, uint(39), uint64(511)
	if s.cr4&32 == 0 { // legacy 32-bit paging
		for n := uint(22); ; n -= 10 {
			p := k.guestPointer(root + (va>>n&1023)*4)
			if p == 0 {
				return 0
			}
			e := uint64(*(*uint32)(unsafe.Pointer(p)))
			if e&1 == 0 {
				return 0
			}
			if n == 12 || e&largePage != 0 {
				offset := uint64(1)<<n - 1
				return k.guestPointer(e&^offset | va&offset)
			}
			root = e & physMask
		}
	}
	if s.efer&0x400 == 0 { // PAE
		root, shift, mask = s.cr3&^31, 30, 3
	}
	for ; ; shift -= 9 {
		p := k.guestPointer(root + (va>>shift&mask)*8)
		if p == 0 {
			return 0
		}
		e := *(*uint64)(unsafe.Pointer(p))
		if e&1 == 0 {
			return 0
		}
		if shift == 12 || shift <= 30 && e&largePage != 0 {
			offset := uint64(1)<<shift - 1
			return k.guestPointer(e&physMask&^offset | va&offset)
		}
		root, mask = e&physMask, 511
	}
}

func (v *kvmCPU) instruction(k *kvmVM, code *[15]byte) (int, int) {
	va, mode := v.regs.ip, 64
	if v.s.cs.l == 0 {
		va, mode = uint64(uint32(va+v.s.cs.base)), 16
		if v.s.cs.db != 0 {
			mode = 32
		}
	}
	n := 0
	for n < len(code) {
		p := k.instructionPointer(&v.s, va)
		if p == 0 {
			break
		}
		count := min(len(code)-n, pageSize-int(va&pageMask))
		copy(code[n:], bytesOf(p, uintptr(count)))
		va += uint64(count)
		n += count
	}
	return n, mode
}

func (x *x86Regs) gpr(i uint8) *uint64 {
	switch i {
	case 0:
		return &x.ax
	case 1:
		return &x.cx
	case 2:
		return &x.dx
	case 3:
		return &x.bx
	case 4:
		return &x.sp
	case 5:
		return &x.bp
	case 6:
		return &x.si
	case 7:
		return &x.di
	}
	return &(*[8]uint64)(unsafe.Pointer(&x.r8))[i-8]
}

func (v *kvmCPU) mmio(k *kvmVM, addr uint64, write bool) bool {
	var code [15]byte
	n, mode := v.instruction(k, &code)
	m, ok := vm.DecodeX86Move(code[:n], mode)
	if !ok || m.Write != write || addr&pageMask+uint64(m.Width) > pageSize {
		return false
	}
	r := v.run
	r.reason, r.addr, r.data, r.length, r.write = exitMMIO, addr, 0, uint32(m.Width), 0
	if write {
		r.data = m.Store(*v.regs.gpr(m.Register))
		r.write = 1
	} else {
		v.pendingMMIO = m
	}
	v.regs.ip += uint64(m.Length)
	v.shadow = 0
	return true
}
