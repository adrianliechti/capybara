//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// Linux x86 KVM ABI. Userspace supplies the interrupt controller.
// The second shared page holds the operand of a port I/O exit.
const (
	kvmMaxCPUs           = 1
	kvmRunBytes          = 2 * pageSize
	kvmGetRegs           = 0x8090ae81
	kvmSetRegs           = 0x4090ae82
	kvmGetSRegs          = 0x8138ae83
	kvmSetSRegs          = 0x4138ae84
	kvmInterrupt         = 0x4004ae86
	kvmGetMSRs           = 0xc008ae88
	kvmSetMSRs           = 0x4008ae89
	kvmGetMSRList        = 0xc004ae02
	kvmGetSupportedCPUID = 0xc008ae05
	kvmSetCPUID          = 0x4008ae90
	kvmGetCPUID          = 0xc008ae91
	kvmGetTSC            = 0xaea3
	exitIO               = 2
	exitHLT              = 5
	exitIRQWindow        = 7
	exitShutdown         = 8
	exitFailEntry        = 9
)

type x86Regs struct {
	ax, bx, cx, dx, si, di, sp, bp       uint64
	r8, r9, r10, r11, r12, r13, r14, r15 uint64
	ip, flags                            uint64
}

type x86Segment struct {
	base                                                uint64
	limit                                               uint32
	selector                                            uint16
	kind, present, dpl, db, s, l, g, avl, unusable, pad uint8
}

type x86Table struct {
	base  uint64
	limit uint16
	_     [3]uint16
}

type x86Special struct {
	cs, ds, es, fs, gs, ss, tr, ldt     x86Segment
	gdt, idt                            x86Table
	cr0, cr2, cr3, cr4, cr8, efer, apic uint64
	bitmap                              [4]uint64
}

var _ [144]byte = [unsafe.Sizeof(x86Regs{})]byte{}
var _ [312]byte = [unsafe.Sizeof(x86Special{})]byte{}

type kvmArchCPU struct {
	vmx         vmxCPU
	regs        x86Regs
	s           x86Special
	msr         x86MSRs
	cpuid       [64]x86ID
	nID         int
	area        uintptr
	fp          [832 + 63]byte
	port        *uint32
	pendingIO   uint8 // width of the private IN completion
	pendingMMIO vm.X86Move
	pendingIRQ  int
	shadow      uint32
	lastCPU     uint32
	event       uint64
	debug       [8]uint64
}

func (v *kvmCPU) fx() uintptr {
	return (uintptr(unsafe.Pointer(&v.fp[0])) + 63) &^ 63
}

func (k *kvmVM) checkCPU(id int) uint64 {
	k.cpu[id].area = k.base + uintptr(6+id*2)*pageSize
	return 0
}

func (v *kvmCPU) initRun(s *sharedMemory, limit uint64) bool {
	at := s.page(pageSize, limit)
	if at == 0 {
		return false
	}
	v.port = (*uint32)(unsafe.Pointer(direct(at)))
	v.pendingIRQ = -1
	v.regs.flags = 2
	v.regs.ip = 0xfff0
	data := x86Segment{limit: 0xffff, kind: 3, present: 1, s: 1}
	v.s = x86Special{cs: data, ds: data, ss: data, es: data, fs: data, gs: data, cr0: 0x60000010, apic: 0xfee00900}
	v.s.cs.selector, v.s.cs.base, v.s.cs.kind = 0xf000, 0xffff0000, 11
	v.s.tr = x86Segment{kind: 11, present: 1, limit: 0xffff}
	v.s.ldt = x86Segment{kind: 2, unusable: 1, limit: 0xffff}
	v.s.gdt.limit, v.s.idt.limit = 0xffff, 0xffff
	v.debug[6], v.debug[7] = 0xffff0ff0, 0x400
	v.msr.pat = 0x0007040600070406
	v.msr.miscEnable = 1 // fast strings
	*(*uint16)(unsafe.Pointer(v.fx())) = 0x37f
	*(*uint32)(unsafe.Pointer(v.fx() + 24)) = 0x1f80
	*(*uint64)(unsafe.Pointer(v.fx() + 512)) = 3
	v.nID = defaultCPUID(v.cpuid[:])
	v.ready = true
	return true
}

func kvmArchExtension(cap uint64) uint64 {
	switch cap {
	case 7, 61: // EXT_CPUID, GET_TSC_KHZ
		return 1
	}
	return 0
}

func (p *process) kvmSystemIoctl(op uint32, arg uint64) uint64 {
	switch op {
	case kvmGetSupportedCPUID:
		var entries [32]x86ID
		n := defaultCPUID(entries[:])
		return p.copyCPUID(arg, entries[:n])
	case kvmGetMSRList:
		return p.listMSRs(arg)
	}
	return kvmNotTTY
}

func (k *kvmVM) closeEvents()                                  {}
func (*hypervisor) irqEvent(*description) bool                 { return false }
func (*process) deviceAttr(*kvmVM, int, uint32, uint64) uint64 { return kvmNotTTY }
func (*process) deviceIoctl(*kvmVM, uint32, uint64) uint64     { return kvmNotTTY }

func (p *process) cpuIoctl(t *thread, k *kvmVM, id int, op uint32, arg uint64) uint64 {
	v := &k.cpu[id]
	if op == kvmInterrupt {
		buf := p.user(arg, 4, vm.Read)
		if buf == nil {
			return badAddress
		}
		irq := *(*uint32)(unsafe.Pointer(&buf[0]))
		if irq > 255 {
			return invalid
		}
		if v.pendingIRQ >= 0 {
			return exists
		}
		v.pendingIRQ = int(irq)
		v.kick()
		return 0
	}
	if v.running != 0 {
		return busy
	}
	switch op {
	case kvmGetRegs, kvmSetRegs, kvmGetSRegs, kvmSetSRegs:
		access := uint64(vm.Read)
		if op == kvmGetRegs || op == kvmGetSRegs {
			access = vm.Write
		}
		b := p.user(arg, uint64(op>>16&0x3fff), access)
		if b == nil {
			return badAddress
		}
		ptr := unsafe.Pointer(&b[0])
		switch op {
		case kvmGetRegs:
			*(*x86Regs)(ptr) = v.regs
		case kvmSetRegs:
			v.regs = *(*x86Regs)(ptr)
			v.regs.flags = v.regs.flags&0x3f7fd7 | 2
		case kvmGetSRegs:
			*(*x86Special)(ptr) = v.s
		case kvmSetSRegs:
			state := *(*x86Special)(ptr)
			if !state.valid() {
				return invalid
			}
			v.s = state
			v.lastCPU = 0
		}
		return 0
	case kvmGetTSC:
		return frequency() / 1000
	case kvmGetMSRs, kvmSetMSRs:
		if op == kvmSetMSRs {
			v.lastCPU = 0
		}
		return p.accessMSRs(v, arg, op == kvmSetMSRs)
	case kvmSetCPUID:
		b := p.words(arg, 1, vm.Read)
		if b == nil {
			return badAddress
		}
		n := int(uint32(b[0]))
		if n > len(v.cpuid) {
			return ^uint64(6)
		}
		if n != 0 {
			entries := p.user(arg+8, uint64(n)*40, vm.Read)
			if entries == nil {
				return badAddress
			}
			copy(bytesOf(uintptr(unsafe.Pointer(&v.cpuid[0])), uintptr(n)*40), entries)
		}
		v.nID = n
		return 0
	case kvmGetCPUID:
		return p.copyCPUID(arg, v.cpuid[:v.nID])
	case kvmRunCPU:
		if arg != 0 {
			return invalid
		}
		if thisCPU().virt.backend != k.backend {
			return unsupported
		}
		if k.backend == vmxBackend && !v.bindVMX(k, thisCPU()) {
			v.run.reason, v.run.addr = exitFailEntry, 0
			return 0
		}
		v.running = thisCPU().index + 1
		err := p.runX86(t, k, v)
		// Publish the final interrupt state once per return to userspace,
		// including a preempted run whose guest changed IF.
		v.reportIRQ()
		if k.backend == vmxBackend && !vmxClear(v.area) {
			panicText("could not release active VMCS")
		}
		v.running = 0
		return err
	}
	return kvmNotTTY
}

func canonicalX86(addr uint64) bool { return uint64(int64(addr<<16)>>16) == addr }
func (s *x86Special) valid() bool {
	// Only the legacy, PAE and four-level long-mode formats. Never
	// accept a host virtualization enable bit from the VMM.
	if s.cr0&^0xe005003f != 0 || s.cr4&^0x7ff != 0 || s.efer&^0xd01 != 0 ||
		s.cr8 > 15 || s.cr3>>48 != 0 || s.cr0>>31 != 0 && s.cr0&1 == 0 ||
		s.cr0&(1<<29) != 0 && s.cr0&(1<<30) == 0 {
		return false
	}
	if s.efer&0x400 != 0 && (s.efer&0x100 == 0 || s.cr0>>31 == 0 || s.cr4&32 == 0) {
		return false
	}
	return canonicalX86(s.fs.base) && canonicalX86(s.gs.base) && canonicalX86(s.gdt.base) &&
		canonicalX86(s.idt.base) && canonicalX86(s.tr.base) && canonicalX86(s.ldt.base)
}
