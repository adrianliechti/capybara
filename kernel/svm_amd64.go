//go:build baremetal

package main

import "unsafe"

// AMD64 APM vol. 2, ch. 15 and appendix B. One host save page per
// physical CPU. Respect a firmware lock that disabled SVM.
func enableSVM(host uintptr, virt *x86Virtualization) bool {
	a, _, _, _ := x86CPUID(0x80000000, 0)
	if a < 0x8000000a {
		return false
	}
	_, _, c, _ := x86CPUID(0x80000001, 0)
	_, asids, _, d := x86CPUID(0x8000000a, 0)
	if c&4 == 0 || d&1 == 0 || asids < 2 || readMSR(0xc0010114)&16 != 0 {
		return false
	}
	writeMSR(0xc0000080, readMSR(0xc0000080)|1<<12)
	writeMSR(0xc0010117, uint64(host))
	virt.flushASID = d&(1<<6) != 0
	return true
}

//go:noescape
func runSVM(vmcb uintptr, regs *x86Regs, fx uintptr)

type svmSegment struct {
	selector, attr uint16
	limit          uint32
	base           uint64
}

func (d *svmSegment) load(s *x86Segment) {
	attr := uint16(s.kind&15) | uint16(s.s&1)<<4 | uint16(s.dpl&3)<<5 | uint16(s.present&1)<<7 |
		uint16(s.avl&1)<<8 | uint16(s.l&1)<<9 | uint16(s.db&1)<<10 | uint16(s.g&1)<<11
	if s.unusable != 0 {
		attr = 0
	}
	*d = svmSegment{s.selector, attr, s.limit, s.base}
}

func (d *svmSegment) save(s *x86Segment) {
	a := d.attr
	*s = x86Segment{selector: d.selector, base: d.base, limit: d.limit, kind: uint8(a & 15),
		s: uint8(a >> 4 & 1), dpl: uint8(a >> 5 & 3), present: uint8(a >> 7 & 1), avl: uint8(a >> 8 & 1),
		l: uint8(a >> 9 & 1), db: uint8(a >> 10 & 1), g: uint8(a >> 11 & 1), unusable: uint8(a>>7&1) ^ 1}
}

type svmBlock struct {
	cr, dr, exceptions                                                              uint32
	intercept                                                                       [2]uint32
	_                                                                               [44]byte
	ports, msrs, offset                                                             uint64
	asid                                                                            uint32
	tlb                                                                             uint8
	_                                                                               [3]byte
	control, vector, shadow                                                         uint32
	_                                                                               [4]byte
	exit, info1, info2, exitEvent, nested                                           uint64
	_                                                                               [16]byte
	inject, root, lbr, clean, nextIP                                                uint64
	_                                                                               [0x400 - 0xd0]byte
	es, cs, ss, ds, fs, gs, gdtr, ldt, idtr, tr                                     svmSegment
	_                                                                               [43]byte
	cpl                                                                             uint8
	_                                                                               [4]byte
	efer                                                                            uint64
	_                                                                               [112]byte
	cr4, cr3, cr0, dr7, dr6, flags, ip                                              uint64
	_                                                                               [88]byte
	sp                                                                              uint64
	_                                                                               [24]byte
	ax, star, lstar, cstar, mask, kernelGS, sysenterCS, sysenterSP, sysenterIP, cr2 uint64
	_                                                                               [32]byte
	pat                                                                             uint64
}

var _ [0x70]byte = [unsafe.Offsetof(svmBlock{}.exit)]byte{}
var _ [0xb0]byte = [unsafe.Offsetof(svmBlock{}.root)]byte{}
var _ [0x400]byte = [unsafe.Offsetof(svmBlock{}.es)]byte{}
var _ [0x578]byte = [unsafe.Offsetof(svmBlock{}.ip)]byte{}
var _ [0x668]byte = [unsafe.Offsetof(svmBlock{}.pat)]byte{}

func (b *svmBlock) load(v *kvmCPU) {
	s, m := &v.s, &v.msr
	b.cs.load(&s.cs)
	b.ds.load(&s.ds)
	b.es.load(&s.es)
	b.fs.load(&s.fs)
	b.gs.load(&s.gs)
	b.ss.load(&s.ss)
	b.tr.load(&s.tr)
	b.ldt.load(&s.ldt)
	b.gdtr.base, b.gdtr.limit = s.gdt.base, uint32(s.gdt.limit)
	b.idtr.base, b.idtr.limit = s.idt.base, uint32(s.idt.limit)
	b.cpl = s.ss.dpl & 3
	b.cr0, b.cr2, b.cr3, b.cr4 = s.cr0, s.cr2, s.cr3, s.cr4
	b.efer = s.efer | 1<<12 // required by VMRUN, hidden on guest RDMSR
	b.dr6, b.dr7 = 0xffff0ff0, 0x400
	b.ip, b.flags, b.ax, b.sp = v.regs.ip, v.regs.flags, v.regs.ax, v.regs.sp
	b.star, b.lstar, b.cstar, b.mask, b.kernelGS = m.star, m.lstar, m.cstar, m.mask, m.kernelGS
	b.sysenterCS, b.sysenterSP, b.sysenterIP = m.sysenterCS, m.sysenterSP, m.sysenterIP
	b.pat, b.offset = m.pat, m.offset
	b.shadow = v.shadow
}

func (b *svmBlock) save(v *kvmCPU) {
	s, m := &v.s, &v.msr
	b.cs.save(&s.cs)
	b.ds.save(&s.ds)
	b.es.save(&s.es)
	b.fs.save(&s.fs)
	b.gs.save(&s.gs)
	b.ss.save(&s.ss)
	b.tr.save(&s.tr)
	b.ldt.save(&s.ldt)
	s.gdt.base, s.gdt.limit = b.gdtr.base, uint16(b.gdtr.limit)
	s.idt.base, s.idt.limit = b.idtr.base, uint16(b.idtr.limit)
	s.cr0, s.cr2, s.cr3, s.cr4 = b.cr0, b.cr2, b.cr3, b.cr4
	s.cr8 = uint64(b.control & 15)
	s.efer = b.efer &^ (1 << 12)
	v.regs.ip, v.regs.flags, v.regs.ax, v.regs.sp = b.ip, b.flags, b.ax, b.sp
	m.star, m.lstar, m.cstar, m.mask, m.kernelGS = b.star, b.lstar, b.cstar, b.mask, b.kernelGS
	m.sysenterCS, m.sysenterSP, m.sysenterIP = b.sysenterCS, b.sysenterSP, b.sysenterIP
	v.shadow = b.shadow & 1
}

func (v *kvmCPU) enterSVM(k *kvmVM, c *processor) x86Exit {
	b := (*svmBlock)(unsafe.Pointer(direct(v.area)))
	b.load(v)
	b.ports, b.msrs = uint64(k.base+pageSize), uint64(k.base+4*pageSize)
	b.root, b.nested, b.asid = uint64(k.base), 1, 1
	// INTR, NMI, SMI, INIT, RDPMC, CPUID, RSM, INVD, HLT, INVLPGA,
	// IOIO, MSR, shutdown. Trap virtualization and privileged cache ops.
	b.intercept[0] = 0xf | 1<<15 | 1<<18 | 1<<19 | 1<<22 | 1<<24 | 1<<26 | 1<<27 | 1<<28 | 1<<31
	b.intercept[1] = 0xff | 1<<9 | 1<<10 | 1<<11 | 1<<13
	b.dr = 0xffffffff // MOV DR reads and writes, including the unswitched DR0–3
	b.control = 1<<24 | uint32(v.s.cr8&15)
	b.inject = v.event
	if (v.pendingIRQ >= 0 || v.run.window != 0) && !v.canInject() {
		b.intercept[0] |= 1 << 4
		b.control |= 1<<8 | 1<<20 // request a VINTR exit once IF is set
		b.vector = 0
	}
	b.tlb = 0
	if v.switched(k, c) {
		b.tlb = 1
		if c.virt.flushASID {
			b.tlb = 3
		}
	}
	b.exit, b.info1, b.info2, b.exitEvent = 0, 0, 0, 0
	unlock()
	runSVM(v.area, &v.regs, v.fx())
	lock()
	b.save(v)
	v.event = 0
	if b.exitEvent&(1<<31) != 0 {
		v.event = b.exitEvent
	}
	if b.exit >= 0x20 && b.exit <= 0x37 {
		return v.svmDebug(k, b.exit)
	}
	switch b.exit {
	case 0x60, 0x61, 0x62, 0x63:
		return x86Exit{reason: x86IRQ}
	case 0x64:
		return x86Exit{reason: x86Window}
	case 0x72:
		return x86Exit{reason: x86CPUIDExit, length: 2}
	case 0x76, 0x89:
		return x86Exit{reason: x86Skip, length: 2}
	case 0x78:
		return x86Exit{reason: x86Halt, length: 1}
	case 0x7b:
		if b.info1&12 == 0 {
			return x86Exit{reason: x86Port, length: b.info2 - b.ip, port: uint16(b.info1 >> 16), width: uint8(b.info1 >> 4 & 7), write: b.info1&1 == 0}
		}
	case 0x7c:
		return x86Exit{reason: x86MSR, length: 2, write: b.info1&1 != 0}
	case 0x7f:
		return x86Exit{reason: x86Shutdown}
	case 0x80, 0x81, 0x82, 0x83, 0x84, 0x85, 0x86, 0x87, 0x8a, 0x8b, 0x8d:
		return x86Exit{reason: x86UD}
	case 0x400:
		// A guest page walk (GPT) and instruction fetch can fault in
		// ordinary RAM. Neither can be completed as a device access.
		const fetchOrGPT = 1<<4 | 1<<33
		return x86Exit{reason: x86Nested, detail: b.info2, write: b.info1&2 != 0, data: b.info1&fetchOrGPT == 0}
	case ^uint64(0), 0xffffffff:
		return x86Exit{reason: x86Invalid, detail: b.exit}
	}
	return x86Exit{detail: b.exit}
}

// MOV DR has no memory operand. Older CPUs lack decode assists, so
// obtain its register number from the saved instruction on all SVM CPUs.
func (v *kvmCPU) svmDebug(k *kvmVM, exit uint64) x86Exit {
	var code [15]byte
	n, mode := v.instruction(k, &code)
	i, reg := 0, byte(0)
	if n > 0 && mode == 64 && code[0]&0xf0 == 0x40 {
		i, reg = 1, (code[0]&1)<<3
	}
	if n < i+3 || code[i] != 15 || code[i+1]&0xfd != 0x21 || code[i+2] < 0xc0 {
		return x86Exit{reason: x86UD}
	}
	v.debugRegister(uint8(exit&7), reg|code[i+2]&7, exit >= 0x30)
	return x86Exit{reason: x86Skip, length: uint64(i + 3)}
}
