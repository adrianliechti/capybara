//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// The low bits of KVM_REG_ARM_CORE count 32-bit words in struct kvm_regs.
// A system register is identified by its architectural 16-bit encoding.
const (
	core32      = 0x6020000000100000
	core64      = 0x6030000000100000
	core128     = 0x6040000000100000
	sys64       = 0x6030000000130000
	psciReg     = 0x6030000000140000
	psciVersion = 0x10001
)

// Indexed like the EL1 context in saveEL1. Zero entries are represented
// by core registers or do not belong to the VMM.
var kvmEL1 = [...]uint16{
	0xc080, 0xc102, 0xc100, 0xc101, // SCTLR, TCR, TTBR0, TTBR1
	0xc510, 0xc518, 0xc600, 0xc082, // MAIR, AMAIR, VBAR, CPACR
	0, 0, 0, 0, // SP_EL0, SP_EL1, ELR, SPSR
	0xc300, 0xc290, 0xc681, 0xc3a0, // FAR, ESR, CONTEXTIDR, PAR
	0xde82, 0xde83, 0xc684, 0xc708, // TPIDR_EL0, TPIDRRO_EL0, TPIDR_EL1, CNTKCTL
	0xd000, 0, 0, 0, // CSSELR, debug, FPCR, FPSR
	0xc288, 0xc289, // AFSR0, AFSR1
}

// Linux's historical TIMER_CNT and TIMER_CVAL identifiers are reversed.
var kvmTimers = [...]uint16{0xdf19, 0xdf02, 0xdf11, 0xdf12, 0xdf1a}

func kvmRegList(out []uint64) int {
	n := 0
	for i := 0; i < 41; i++ {
		out[n] = core64 + uint64(i*2)
		n++
	}
	for i := 0; i < 32; i++ {
		out[n] = core128 + 84 + uint64(i*4)
		n++
	}
	out[n], out[n+1], out[n+2] = core32+212, core32+213, psciReg
	n += 3
	for _, code := range kvmEL1 {
		if code != 0 {
			out[n] = sys64 + uint64(code)
			n++
		}
	}
	for _, code := range kvmTimers {
		out[n] = sys64 + uint64(code)
		n++
	}
	for code := uint64(0xc000); code < 0xc040; code++ {
		if _, ok := cpuID(uint16(code), 0); ok {
			out[n] = sys64 + code
			n++
		}
	}
	return n
}

// Expose a conservative ARMv8 CPU, with AArch64 EL0/EL1, a GIC system
// register interface and no nested EL2, SVE or pointer authentication.
// In particular HVF does not implement hardware access flag updates
// for this guest, so ID_AA64MMFR1_EL1.HAFDBS must be zero.
func cpuID(code uint16, mpidr uint64) (uint64, bool) {
	switch code {
	case 0xc000:
		return 0x414fd0b1, true // MIDR
	case 0xc005:
		return mpidr, true
	case 0xc006:
		return 0, true // REVIDR
	case 0xc020:
		return 0x0000000001000011, true // ID_AA64PFR0_EL1
	case 0xc028:
		return 0x0000000010305408, true // ID_AA64DFR0_EL1
	case 0xc030:
		return 0x0000100010211120, true // ID_AA64ISAR0_EL1
	case 0xc031:
		return 0x0000000000100001, true // ID_AA64ISAR1_EL1
	case 0xc038:
		return 0x0000000000101122, true // ID_AA64MMFR0_EL1
	case 0xc039:
		return 0x0000000010212120, true
	case 0xc03a:
		return 0x0000000000001011, true
	}
	return 0, code >= 0xc008 && code < 0xc040
}

func (p *process) kvmRegister(k *kvmVM, id int, op uint32, arg uint64) uint64 {
	if op == kvmGetRegList {
		b := p.words(arg, 1, vm.Write)
		if b == nil {
			return badAddress
		}
		var list [192]uint64
		n := uint64(kvmRegList(list[:]))
		available := b[0]
		b[0] = n
		if available < n {
			return ^uint64(6) // E2BIG, return required count
		}
		regs := p.words(arg+8, n, vm.Write)
		if regs == nil {
			return badAddress
		}
		copy(regs, list[:n])
		return 0
	}
	b := p.words(arg, 2, vm.Read)
	if b == nil {
		return badAddress
	}
	reg, addr := b[0], b[1]
	f, v := k.frame(id), &k.cpu[id]
	var ro uint64
	var value *uint64
	var size uint64 = 8
	switch {
	case reg >= core64 && reg <= core64+80 && reg&1 == 0:
		i := (reg - core64) / 2
		switch {
		case i < 31:
			value = &f.x[i]
		case i == 31:
			value = &f.el1[8]
		case i == 32:
			value = &f.pc
		case i == 33:
			value = &f.psr
		case i <= 36:
			value = &f.el1[i-34+9]
		default:
			value = &v.spsr[i-37]
		}
	case reg >= core128+84 && reg < core128+212 && reg&3 == 0:
		value, size = &f.simd[(reg-core128-84)/4][0], 16
	case reg == core32+212 || reg == core32+213:
		value, size = &f.el1[23-(reg-core32-212)], 4
	case reg == psciReg:
		ro = psciVersion
	case reg&^0xffff == sys64:
		code := uint16(reg)
		if code == 0xdce0 && v.features&kvmPMU != 0 {
			ro = 0x41000000 | v.pmu.control
		} else if a, ok := cpuID(code, f.mpidr); ok {
			ro = a
			if code == 0xc028 && v.features&kvmPMU == 0 {
				ro &^= 0xf00
			}
		} else {
			switch code {
			case 0xdf19:
				value = &f.vctl
			case 0xdf02:
				value = &f.vcval
			case 0xdf11:
				value = &f.pctl
			case 0xdf12:
				value = &f.pcval
			case 0xdf1a, 0xdf01:
				ro = counter()
				if code == 0xdf1a {
					ro -= f.el1[26]
				}
			default:
				for i, c := range kvmEL1 {
					if c != 0 && c == code {
						value = &f.el1[i]
						break
					}
				}
				if value == nil {
					return noEntry
				}
			}
		}
	default:
		return noEntry
	}
	if op == kvmGetOneReg {
		dst := p.user(addr, size, vm.Write)
		if dst == nil {
			return badAddress
		}
		if value == nil {
			*(*uint64)(unsafe.Pointer(&dst[0])) = ro
		} else {
			copy(dst, unsafe.Slice((*byte)(unsafe.Pointer(value)), size))
		}
		return 0
	}
	src := p.user(addr, size, vm.Read)
	if src == nil {
		return badAddress
	}
	if size == 16 {
		copy(unsafe.Slice((*byte)(unsafe.Pointer(value)), 16), src)
		return 0
	}
	if size == 4 {
		*value = uint64(*(*uint32)(unsafe.Pointer(&src[0])))
		return 0
	}
	data := *(*uint64)(unsafe.Pointer(&src[0]))
	if value == nil {
		if reg == sys64+0xdf1a {
			f.el1[26] = counter() - data
			return 0
		}
		if reg == sys64+0xdf01 {
			return noOperation
		}
		if ro != data {
			return invalid
		}
		return 0
	}
	// No userspace input can select a return to EL2 or AArch32.
	if value == &f.psr {
		switch data & 31 {
		case 0, 4, 5:
		default:
			return invalid
		}
	}
	if value == &f.vctl || value == &f.pctl {
		data &= 3
	}
	*value = data
	return 0
}
