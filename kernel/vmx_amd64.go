//go:build baremetal

package main

import "unsafe"

// Intel SDM vol. 3C. VMXON is per physical CPU. Each vCPU's VMCS is
// current only during KVM_RUN and is cleared before it can migrate.
func vmxCRs() (cr0, cr3, cr4 uint64)
func vmxOn(addr uintptr) (ok bool)
func vmxClear(addr uintptr) (ok bool)
func vmxLoad(addr uintptr) (ok bool)
func vmxFlush(kind, ept, reserved uint64) (ok bool)
func vmxRead(field uint64) uint64
func vmxWrite(field, value uint64) (ok bool)

//go:noescape
func runVMX(regs *x86Regs, fx uintptr, cr2 *uint64, resume uint64) (ok bool)

type vmxCapabilities struct {
	revision                             uint32
	pin, primary, secondary, exit, entry uint64
	fixed0, fixed4, flush                uint64
}

func vmxControl(msr uint32, want uint64) uint64 {
	cap := readMSR(msr)
	if want&^(cap>>32) != 0 {
		return 0
	}
	return uint64(uint32(cap)) | want
}

func enableVMX(addr uintptr, a *vmxCapabilities) bool {
	_, _, ecx, _ := x86CPUID(1, 0)
	// Respect the firmware's IA32_FEATURE_CONTROL policy. Do not write
	// or lock that MSR on the user's behalf.
	if ecx&32 == 0 || readMSR(0x3a)&5 != 5 {
		return false
	}
	basic := readMSR(0x480)
	// One page per VMCS, write-back memory, 64-bit physical addresses and
	// true controls (in particular, no mandatory CR3 load/store exits).
	if basic>>32&0x1fff > pageSize || basic>>50&15 != 6 || basic&(1<<48) != 0 || basic&(1<<55) == 0 {
		return false
	}
	a.revision = uint32(basic) & 0x7fffffff
	cr0, _, cr4 := vmxCRs()
	cr4 |= 1 << 13
	a.fixed0, a.fixed4 = readMSR(0x486), readMSR(0x488)
	if cr0&a.fixed0 != a.fixed0 || cr0&^readMSR(0x487) != 0 ||
		cr4&a.fixed4 != a.fixed4 || cr4&^readMSR(0x489) != 0 {
		return false
	}
	a.fixed0 &^= 1<<31 | 1         // unrestricted guest allows PG and PE to clear
	a.pin = vmxControl(0x48d, 1|8) // external interrupt and NMI exits
	// TSC offset, HLT, MWAIT, RDPMC, CR8, DR, all ports, MONITOR,
	// secondary controls. With no MSR bitmap all MSRs exit by default.
	a.primary = vmxControl(0x48e, 1<<3|1<<7|1<<10|1<<11|3<<19|1<<23|1<<24|1<<29|1<<31)
	if a.pin == 0 || a.primary == 0 || a.primary&(3<<15) != 0 || readMSR(0x48e)>>32&4 == 0 {
		return false
	}
	a.secondary = vmxControl(0x48b, 1<<1|1<<6|1<<7) // EPT, WBINVD, unrestricted guest
	a.exit = vmxControl(0x48f, 1<<2|1<<9|15<<18)    // debug, 64-bit host, PAT and EFER
	a.entry = vmxControl(0x490, 1<<2|3<<14)
	if a.secondary == 0 || a.exit == 0 || a.entry == 0 || readMSR(0x490)>>32&(1<<9) == 0 {
		return false
	}
	ept := readMSR(0x48c)
	const need = 1<<6 | 1<<14 | 1<<16 | 1<<20 // four levels, WB, 2 MiB, INVEPT
	if ept&need != need || ept&(3<<25) == 0 {
		return false
	}
	a.flush = 1
	if ept&(1<<25) == 0 {
		a.flush = 2
	}
	*(*uint32)(unsafe.Pointer(addr)) = a.revision
	return vmxOn(addr)
}

type vmxCPU struct {
	initialized bool
	resume      uint64
}

type vmxMSR struct {
	index, value uint64
}

type vmxSwitch struct {
	guest, host [4]vmxMSR
}

type vmcs struct{ failed uint64 }

func (w *vmcs) set(field, value uint64) {
	if !vmxWrite(field, value) && w.failed == 0 {
		w.failed = field
	}
}

func (v *kvmCPU) vmxMSRs() *vmxSwitch {
	return (*vmxSwitch)(unsafe.Pointer(direct(v.area + pageSize)))
}

// SWAPGS changes KERNEL_GS_BASE without a WRMSR. Hardware swaps it, and
// the SYSCALL targets, before any guest or host instruction can use them.
// The lists themselves and all MSR indices are private kernel memory.
func (v *kvmCPU) loadSyscallMSRs() {
	m, a := &v.msr, v.vmxMSRs()
	a.guest = [4]vmxMSR{{0xc0000081, m.star}, {0xc0000082, m.lstar}, {0xc0000084, m.mask}, {0xc0000102, m.kernelGS}}
}

func (v *kvmCPU) bindVMX(k *kvmVM, c *processor) bool {
	a := &c.virt.vmx
	if !v.vmx.initialized {
		*(*uint32)(unsafe.Pointer(direct(v.area))) = a.revision
		if !vmxClear(v.area) {
			return false
		}
	}
	ept := uint64(k.base) | 3<<3 | 6
	if v.switched(k, c) && !vmxFlush(a.flush, ept, 0) {
		v.lastCPU = 0
		return false
	}
	if !vmxLoad(v.area) {
		return false
	}
	v.vmx.resume = 0
	w := vmcs{}
	if !v.vmx.initialized {
		w.set(0x4000, a.pin)
		w.set(0x401e, a.secondary)
		w.set(0x400c, a.exit)
		w.set(0x201a, ept)
		w.set(0x2800, ^uint64(0)) // no linked VMCS
		w.set(0x2802, 0)          // guest DEBUGCTL
		// No exception bitmap, page fault filter, CR3 targets, injected
		// software event, activity flags or pending debug conditions.
		for _, field := range [...]uint64{0x4004, 0x4006, 0x4008, 0x400a, 0x401a, 0x4826, 0x6822} {
			w.set(field, 0)
		}
		lists := uint64(v.area + pageSize)
		w.set(0x2006, lists)
		w.set(0x2008, lists+uint64(unsafe.Offsetof(vmxSwitch{}.host)))
		w.set(0x200a, lists)
		for _, field := range [...]uint64{0x400e, 0x4010, 0x4014} {
			w.set(field, uint64(len(vmxSwitch{}.guest)))
		}
	}
	cr0, cr3, cr4 := vmxCRs()
	w.set(0x6c00, cr0)
	w.set(0x6c02, cr3)
	w.set(0x6c04, cr4)
	// Segment selectors and bases from initCPUTables and loadG.
	for i, selector := range [...]uint64{16, 8, 16, 16, 0, 0, 40} {
		w.set(0x0c00+uint64(i)*2, selector)
	}
	w.set(0x6c06, readMSR(0xc0000100)) // Go TLS
	w.set(0x6c08, readMSR(0xc0000101))
	w.set(0x6c0a, uint64(uintptr(unsafe.Pointer(&c.tss))))
	w.set(0x6c0c, uint64(uintptr(unsafe.Pointer(&c.gdt))))
	w.set(0x6c0e, uint64(uintptr(unsafe.Pointer(&idt))))
	w.set(0x4c00, readMSR(0x174))
	w.set(0x6c10, readMSR(0x175))
	w.set(0x6c12, readMSR(0x176))
	w.set(0x2c00, readMSR(0x277))
	w.set(0x2c02, readMSR(0xc0000080))
	v.loadSyscallMSRs()
	lists := v.vmxMSRs()
	for i, e := range lists.guest {
		lists.host[i] = vmxMSR{e.index, readMSR(uint32(e.index))}
	}
	if w.failed != 0 {
		vmxClear(v.area)
		return false
	}
	v.vmx.initialized = true
	return true
}

// Segment order is ES, CS, SS, DS, FS, GS, LDTR, TR in the VMCS.
func (s *x86Special) segments() [8]*x86Segment {
	return [8]*x86Segment{&s.es, &s.cs, &s.ss, &s.ds, &s.fs, &s.gs, &s.ldt, &s.tr}
}

func (w *vmcs) segments(s *x86Special) {
	for i, seg := range s.segments() {
		j := uint64(2 * i)
		var entry svmSegment
		entry.load(seg)
		attr := uint64(entry.attr&255) | uint64(entry.attr&0xf00)<<4
		if seg.unusable != 0 {
			attr = 1 << 16
		}
		w.set(0x800+j, uint64(seg.selector))
		w.set(0x4800+j, uint64(seg.limit))
		w.set(0x4814+j, attr)
		w.set(0x6806+j, seg.base)
	}
	w.set(0x4810, uint64(s.gdt.limit))
	w.set(0x4812, uint64(s.idt.limit))
	w.set(0x6816, s.gdt.base)
	w.set(0x6818, s.idt.base)
}

func (s *x86Special) readSegments() {
	for i, seg := range s.segments() {
		j := uint64(2 * i)
		attr := vmxRead(0x4814 + j)
		entry := svmSegment{
			selector: uint16(vmxRead(0x800 + j)), limit: uint32(vmxRead(0x4800 + j)),
			base: vmxRead(0x6806 + j), attr: uint16(attr&255 | attr>>4&0xf00),
		}
		entry.save(seg)
		seg.unusable = uint8(attr >> 16 & 1)
	}
	s.gdt.limit, s.idt.limit = uint16(vmxRead(0x4810)), uint16(vmxRead(0x4812))
	s.gdt.base, s.idt.base = vmxRead(0x6816), vmxRead(0x6818)
}

func (v *kvmCPU) enterVMX(c *processor) x86Exit {
	s, a, m := &v.s, &c.virt.vmx, &v.msr
	control, entry := a.primary, a.entry
	if (v.pendingIRQ >= 0 || v.run.window != 0) && !v.canInject() {
		control |= 1 << 2
	}
	if s.efer&0x400 != 0 {
		entry |= 1 << 9
	}
	w := vmcs{}
	w.set(0x4002, control)
	w.set(0x4012, entry)
	w.set(0x4016, uint64(uint32(v.event)))
	w.set(0x4018, v.event>>32)
	w.set(0x4824, uint64(v.shadow))
	// The host uses CR0.NE and CR4.VMXE. Hide forced bits behind the
	// guest's read shadows and prevent the guest disabling host caching.
	mask0, mask4 := a.fixed0|3<<29, a.fixed4|0xfffff800
	if v.vmx.resume == 0 {
		w.segments(s)
		w.set(0x6000, mask0)
		w.set(0x6002, mask4)
		w.set(0x6004, s.cr0)
		w.set(0x6006, s.cr4)
		w.set(0x6800, s.cr0&^mask0|a.fixed0)
		w.set(0x6802, s.cr3)
		w.set(0x6804, s.cr4&^mask4|a.fixed4)
		w.set(0x681a, 0x400)
	}
	w.set(0x681c, v.regs.sp)
	w.set(0x681e, v.regs.ip)
	w.set(0x6820, v.regs.flags)
	w.set(0x2010, m.offset)
	w.set(0x2804, m.pat)
	w.set(0x2806, s.efer)
	w.set(0x482a, m.sysenterCS)
	w.set(0x6824, m.sysenterSP)
	w.set(0x6826, m.sysenterIP)
	// WRMSR exits can have changed FS, GS or the SYSCALL MSRs.
	w.set(0x680e, s.fs.base)
	w.set(0x6810, s.gs.base)
	v.loadSyscallMSRs()
	if w.failed != 0 {
		return x86Exit{reason: x86Invalid, detail: w.failed}
	}
	unlock()
	ok := runVMX(&v.regs, v.fx(), &s.cr2, v.vmx.resume)
	lock()
	if !ok {
		return x86Exit{reason: x86Invalid, detail: vmxRead(0x4400)}
	}
	reason := vmxRead(0x4402)
	if reason&(1<<31) != 0 {
		return x86Exit{reason: x86Invalid, detail: reason}
	}
	v.vmx.resume = 1
	v.regs.sp, v.regs.ip, v.regs.flags = vmxRead(0x681c), vmxRead(0x681e), vmxRead(0x6820)
	s.cr0, s.cr3 = vmxRead(0x6800)&^mask0|s.cr0&mask0, vmxRead(0x6802)
	s.cr4 = vmxRead(0x6804)&^mask4 | s.cr4&mask4
	s.efer = vmxRead(0x2806)
	s.readSegments()
	v.shadow = uint32(vmxRead(0x4824))
	m.kernelGS = v.vmxMSRs().guest[3].value
	m.sysenterSP, m.sysenterIP = vmxRead(0x6824), vmxRead(0x6826)
	v.event = 0
	if event := vmxRead(0x4408); event&(1<<31) != 0 {
		v.event = event &^ (1 << 12) // reinject after an EPT violation during delivery
		if event&(1<<11) != 0 {
			v.event |= vmxRead(0x440a) << 32
		}
	}
	length, info := vmxRead(0x440c), vmxRead(0x6400)
	switch reason & 0xffff {
	case 0, 1: // NMI, external interrupt
		return x86Exit{reason: x86IRQ}
	case 2:
		return x86Exit{reason: x86Shutdown}
	case 7:
		return x86Exit{reason: x86Window}
	case 10:
		return x86Exit{reason: x86CPUIDExit, length: length}
	case 12:
		return x86Exit{reason: x86Halt, length: length}
	case 13, 54:
		return x86Exit{reason: x86Skip, length: length}
	case 28: // MOV CR
		if info&0x3f == 0 {
			// Linux sets NE while enabling paging. Match the masked
			// bits in the read shadow, then retry so the CPU performs
			// the architectural transition to long mode itself.
			value := *v.regs.gpr(uint8(info >> 8 & 15))
			s.cr0 = s.cr0&^mask0 | value&mask0
			if vmxWrite(0x6004, s.cr0) {
				return x86Exit{reason: x86Window}
			}
		}
		if info&15 == 8 {
			reg := v.regs.gpr(uint8(info >> 8 & 15))
			if info&16 != 0 {
				*reg = s.cr8
			} else {
				s.cr8 = *reg & 15
			}
			return x86Exit{reason: x86Skip, length: length}
		}
		return x86Exit{detail: 0x1c00000000 | info}
	case 29: // MOV DR
		v.debugRegister(uint8(info&7), uint8(info>>8&15), info&16 == 0)
		return x86Exit{reason: x86Skip, length: length}
	case 30:
		if info&0x30 == 0 {
			return x86Exit{reason: x86Port, length: length, width: uint8(info&7) + 1, port: uint16(info >> 16), write: info&8 == 0}
		}
	case 31, 32:
		return x86Exit{reason: x86MSR, length: length, write: reason&1 == 0}
	case 48:
		// EPT qualification bits 7 and 8 distinguish a translated
		// operand from a fault on the guest's page tables.
		data := info&4 == 0 && info&0x180 == 0x180
		return x86Exit{reason: x86Nested, detail: vmxRead(0x2400), write: info&2 != 0, data: data}
	case 15, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 36, 39, 50, 53, 55, 59:
		return x86Exit{reason: x86UD}
	}
	return x86Exit{detail: reason}
}
