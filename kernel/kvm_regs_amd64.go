//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// Linux's struct kvm_cpuid_entry2. Advertise one CPU, a legacy PIC,
// SSE2-compatible FPU state and four-level paging. No nested guest
// virtualization, APIC, performance counters, AVX or XCR0 interface.
type x86ID struct {
	leaf, index, flags, a, b, c, d uint32
	padding                        [3]uint32
}

func defaultCPUID(out []x86ID) int {
	_, b, c, d := x86CPUID(0, 0)
	out[0] = x86ID{a: 0x16, b: b, c: c, d: d}
	a, _, c, d := x86CPUID(1, 0)
	const basic = 1<<0 | 1<<1 | 1<<2 | 1<<3 | 1<<4 | 1<<5 | 1<<6 | 1<<8 | 1<<11 | 1<<13 | 1<<15 | 1<<16 | 1<<17 | 1<<19 | 1<<23 | 1<<24 | 1<<25 | 1<<26
	const ext = 1<<0 | 1<<1 | 1<<9 | 1<<13 | 1<<19 | 1<<20 | 1<<22 | 1<<23 | 1<<25
	out[1] = x86ID{leaf: 1, a: a, b: 1<<16 | 8<<8, c: c & ext, d: d & basic}
	out[2] = x86ID{leaf: 7, flags: 1}
	out[3] = x86ID{leaf: 0x15, a: 1, b: 1, c: uint32(frequency())}
	out[4] = x86ID{leaf: 0x16, a: uint32(frequency() / 1000000)}
	out[5] = x86ID{leaf: 0x80000000, a: 0x80000008}
	_, _, c, d = x86CPUID(0x80000001, 0)
	out[6] = x86ID{leaf: 0x80000001, a: a, c: c & 1, d: d & (basic | 1<<20 | 1<<29)}
	out[7] = x86ID{leaf: 0x80000007, d: 1 << 8}
	out[8] = x86ID{leaf: 0x80000008, a: 40 | 48<<8}
	return 9
}

func (v *kvmCPU) identify() {
	x := &v.regs
	a, c := uint32(x.ax), uint32(x.cx)
	x.ax, x.bx, x.cx, x.dx = 0, 0, 0, 0
	for i := 0; i < v.nID; i++ {
		e := &v.cpuid[i]
		if e.leaf == a && (e.flags&1 == 0 || e.index == c) {
			x.ax, x.bx, x.cx, x.dx = uint64(e.a), uint64(e.b), uint64(e.c), uint64(e.d)
			break
		}
	}
}

func (p *process) copyCPUID(arg uint64, entries []x86ID) uint64 {
	b := p.words(arg, 1, vm.Write)
	if b == nil {
		return badAddress
	}
	n := int(uint32(b[0]))
	b[0] = uint64(len(entries))
	if n < len(entries) {
		return ^uint64(6)
	}
	if len(entries) != 0 {
		buf := p.user(arg+8, uint64(len(entries))*40, vm.Write)
		if buf == nil {
			return badAddress
		}
		copy(buf, bytesOf(uintptr(unsafe.Pointer(&entries[0])), uintptr(len(buf))))
	}
	return 0
}

type x86MSRs struct {
	star, lstar, cstar, mask, kernelGS uint64
	sysenterCS, sysenterSP, sysenterIP uint64
	pat, offset, tscAux, miscEnable    uint64
}

var x86MSRList = [...]uint32{
	0x10, 0x1b, 0x174, 0x175, 0x176, 0x1a0, 0x277,
	0xc0000080, 0xc0000081, 0xc0000082, 0xc0000083, 0xc0000084,
	0xc0000100, 0xc0000101, 0xc0000102, 0xc0000103,
}

func (p *process) listMSRs(arg uint64) uint64 {
	buf := p.user(arg, 4, vm.Write)
	if buf == nil {
		return badAddress
	}
	n := (*uint32)(unsafe.Pointer(&buf[0]))
	old := *n
	*n = uint32(len(x86MSRList))
	if old < *n {
		return ^uint64(6)
	}
	buf = p.user(arg+4, 4*uint64(len(x86MSRList)), vm.Write)
	if buf == nil {
		return badAddress
	}
	copy(buf, bytesOf(uintptr(unsafe.Pointer(&x86MSRList[0])), uintptr(len(buf))))
	return 0
}

func (p *process) accessMSRs(v *kvmCPU, arg uint64, write bool) uint64 {
	head := p.words(arg, 1, vm.Read)
	if head == nil {
		return badAddress
	}
	n := uint64(uint32(head[0]))
	if n > 256 {
		return ^uint64(6)
	}
	access := uint64(vm.Write)
	if write {
		access = vm.Read
	}
	for i := uint64(0); i < n; i++ {
		pair := p.words(arg+8+i*16, 2, access)
		if pair == nil {
			return badAddress
		}
		val := pair[1]
		if !v.accessMSR(uint32(pair[0]), write, &val) {
			return i
		}
		if !write {
			pair[1] = val
		}
	}
	return n
}

// The guest and VMM only access virtual state. No guest MSR number is
// ever passed through to host RDMSR or WRMSR.
func (v *kvmCPU) accessMSR(index uint32, write bool, value *uint64) bool {
	s, m := &v.s, &v.msr
	var dest *uint64
	switch index {
	case 0x10:
		if write {
			m.offset = *value - counter()
		} else {
			*value = counter() + m.offset
		}
		return true
	case 0x1b:
		dest = &s.apic
	case 0x174:
		dest = &m.sysenterCS
	case 0x175:
		dest = &m.sysenterSP
	case 0x176:
		dest = &m.sysenterIP
	case 0x1a0: // IA32_MISC_ENABLE, read before Linux installs an IDT
		dest = &m.miscEnable
	case 0x277:
		if write {
			for i := uint(0); i < 64; i += 8 {
				if b := byte(*value >> i); b > 7 || b == 2 || b == 3 {
					return false
				}
			}
		}
		dest = &m.pat
	case 0xc0000080:
		if write {
			if *value&^0xd01 != 0 || (*value^s.efer)&0x100 != 0 && s.cr0>>31 != 0 {
				return false
			}
			*value = *value&^0x400 | s.efer&0x400
		}
		dest = &s.efer
	case 0xc0000081:
		dest = &m.star
	case 0xc0000082:
		dest = &m.lstar
	case 0xc0000083:
		dest = &m.cstar
	case 0xc0000084:
		dest = &m.mask
	case 0xc0000100:
		dest = &s.fs.base
	case 0xc0000101:
		dest = &s.gs.base
	case 0xc0000102:
		dest = &m.kernelGS
	case 0xc0000103:
		dest = &m.tscAux
	default:
		return false
	}
	if write {
		if (index >= 0xc0000100 && index <= 0xc0000102 || index == 0xc0000082 || index == 0xc0000083 || index == 0x175 || index == 0x176) && !canonicalX86(*value) {
			return false
		}
		*dest = *value
	} else {
		*value = *dest
	}
	return true
}
