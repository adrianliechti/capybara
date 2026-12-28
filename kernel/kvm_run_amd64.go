//go:build baremetal

package main

// Hardware-specific exit encodings stay in the SVM and VMX backends.
const (
	x86Unknown = iota
	x86IRQ
	x86Window
	x86CPUIDExit
	x86Skip
	x86Halt
	x86Port
	x86MSR
	x86Shutdown
	x86UD
	x86Nested
	x86Invalid
)

type x86Exit struct {
	reason         int
	length, detail uint64
	port           uint16
	width          uint8
	write          bool
	data           bool // nested fault on an operand rather than code or a page walk
}

func (v *kvmCPU) canInject() bool { return v.regs.flags&512 != 0 && v.shadow&3 == 0 && v.event == 0 }

func (v *kvmCPU) debugRegister(id, reg uint8, write bool) {
	gpr := v.regs.gpr(reg)
	if write {
		v.debug[id] = *gpr
	} else {
		*gpr = v.debug[id]
	}
}

func (v *kvmCPU) reportIRQ() {
	v.run.iflag = uint8(v.regs.flags >> 9 & 1)
	v.run.ready = 0
	if v.canInject() && v.pendingIRQ < 0 {
		v.run.ready = 1
	}
	v.run.cr8, v.run.apicBase = v.s.cr8, v.s.apic
}

func (v *kvmCPU) completeIO() {
	// Trust only the input data, never the VMM's copy of the exit metadata.
	if m := &v.pendingMMIO; m.Length != 0 {
		reg := v.regs.gpr(m.Register)
		*reg = m.Load(*reg, v.run.data)
		m.Length = 0
	}
	switch v.pendingIO {
	case 1:
		v.regs.ax = v.regs.ax&^255 | uint64(byte(*v.port))
	case 2:
		v.regs.ax = v.regs.ax&^65535 | uint64(uint16(*v.port))
	case 4:
		v.regs.ax = uint64(*v.port)
	}
	v.pendingIO = 0
}

func (p *process) runX86(t *thread, k *kvmVM, v *kvmCPU) uint64 {
	c, r, x := thisCPU(), v.run, &v.regs
	v.completeIO()
	showCPUID()
	v.s.cr8 = r.cr8 & 15
	r.reason = exitIntr
	deadline := min(c.nextTimer, counter()+p.hz/500)
	armTimer(deadline)
	for {
		if r.immediate != 0 || k.changing || p.exited || p.execing || (t.pending.bits|p.pending.bits)&^t.mask != 0 {
			return interrupted
		}
		if counter() >= deadline {
			c.yield = true
			return interrupted
		}
		if v.canInject() {
			if v.pendingIRQ >= 0 {
				v.event = 1<<31 | uint64(v.pendingIRQ)
				v.pendingIRQ = -1
			} else if r.window != 0 {
				r.reason = exitIRQWindow
				return 0
			}
		}
		var e x86Exit
		if k.backend == vmxBackend {
			e = v.enterVMX(c)
		} else {
			e = v.enterSVM(k, c)
		}
		timerFired()
		if p.exited || p.execing {
			return interrupted
		}
		userspace := false
		switch e.reason {
		case x86IRQ:
			c.yield = !early(c.nextTimer)
			return interrupted
		case x86Window:
			continue
		case x86CPUIDExit:
			v.identify()
		case x86Skip:
		case x86UD:
			v.event = 1<<31 | 3<<8 | 6
			continue
		case x86MSR:
			data := uint64(uint32(x.ax)) | x.dx<<32
			if !v.accessMSR(uint32(x.cx), e.write, &data) {
				v.event = 1<<31 | 1<<11 | 3<<8 | 13 // #GP(0)
				continue
			}
			if !e.write {
				x.ax, x.dx = uint64(uint32(data)), data>>32
			}
		case x86Nested:
			if k.changing {
				return interrupted
			}
			ok, err := p.mapNested(k, e.detail, e.write)
			if err != 0 {
				return err
			}
			if ok {
				continue
			}
			if e.data && v.mmio(k, e.detail, e.write) {
				return 0
			}
			return v.unexpected(e.detail)
		case x86Port:
			if e.length < 1 || e.length > 15 || e.width != 1 && e.width != 2 && e.width != 4 {
				return v.unexpected(e.length)
			}
			// kvm_run.io is direction, width, port, count and data_offset.
			userspace, r.reason = true, exitIO
			r.addr, r.data = 1<<32|uint64(e.port)<<16|uint64(e.width)<<8, pageSize
			if e.write {
				r.addr |= 1
				*v.port = uint32(x.ax)
			} else {
				*v.port = 0
				v.pendingIO = e.width
			}
		case x86Halt:
			userspace, r.reason = true, exitHLT
		case x86Shutdown:
			userspace, r.reason = true, exitShutdown
		case x86Invalid:
			userspace, r.reason, r.addr = true, exitFailEntry, e.detail
		default:
			return v.unexpected(e.detail)
		}
		x.ip += e.length
		v.shadow = 0
		if userspace {
			return 0
		}
	}
}

func (v *kvmCPU) unexpected(detail uint64) uint64 {
	r := v.run
	r.reason, r.addr, r.data = exitInternalError, 1<<32|4, detail
	return 0
}
