//go:build baremetal

package main

import "unsafe"

// A read's destination, size and extension come from our saved syndrome.
// Userspace may modify any byte of kvm_run, including the reported length.
func (f *hypFrame) completeIO(s uint32, data uint64) {
	if rt := (s >> 16) & 31; s&64 == 0 && rt != 31 {
		shift := 64 - (8 << ((s >> 22) & 3))
		data <<= shift
		if s&(1<<21) != 0 {
			data = uint64(int64(data) >> shift)
		} else {
			data >>= shift
		}
		if s&(1<<15) == 0 {
			data = uint64(uint32(data))
		}
		f.x[rt] = data
	}
	f.pc += 4
}

func (v *kvmCPU) deviceIRQs(f *hypFrame, now uint64) (level, until uint64) {
	if f.vctl&3 == 1 {
		until = f.vcval + f.el1[26]
		if int64(until-now) <= 0 {
			level |= 1
		}
	}
	if f.pctl&3 == 1 {
		if until == 0 || f.pcval < until {
			until = f.pcval
		}
		if int64(f.pcval-now) <= 0 {
			level |= 2
		}
	}
	if pm := &v.pmu; pm.initialized {
		pm.update(now)
		if pm.overflow&pm.interrupt != 0 {
			level |= 4
		}
	}
	return
}

func (p *process) kvmRun(t *thread, k *kvmVM, id int) uint64 {
	f, v := k.frame(id), &k.cpu[id]
	r := v.run
	if v.pending != 0 {
		f.completeIO(v.pending, r.data)
		v.pending = 0
	}
	r.reason = exitIntr
	for {
		if r.immediate != 0 || k.changing || p.exited || p.execing ||
			(t.pending.bits|p.pending.bits)&^t.mask != 0 {
			return interrupted
		}
		now := counter()
		level, until := v.deviceIRQs(f, now)
		pm := &v.pmu
		if !k.devices.gic.initialized {
			if level != v.reported {
				return interrupted
			}
		} else if pm.initialized && pm.irq != 0 {
			k.devices.gic.cpu[id].private.line(1<<pm.irq, level&4 != 0)
			level &^= 4
		}
		f.lines = k.interrupts(id, level)
		if pm.enabledCycles() && pm.control&0x48 != 8 {
			f.lines |= 4
			f.cycles, f.start = pm.count, now
		}
		if v.stopped || v.waiting && f.lines&3 == 0 && level == 0 {
			// Sleep in the scheduler, leaving the CPU available to the
			// VMM's device threads. A timer or injected IRQ wakes us.
			if v.stopped {
				until = 0
			}
			if until == 0 && !k.devices.gic.initialized {
				until = now + p.hz/20
			}
			t.status, t.deadline = kvmWait, until
			thisCPU().yield = true
			v.sleeper = t
			return interrupted
		}
		v.waiting = false
		if err := p.runHyp(k, f); err != 0 {
			return err
		}
		if p.exited || p.execing {
			return interrupted
		}
		if f.esr == hypIRQ {
			if k.devices.gic.initialized && !thisCPU().yield {
				continue
			}
			return interrupted
		}
		s := uint32(f.esr)
		switch s >> 26 {
		case 1: // WFI or WFE
			f.pc += 4
			v.waiting = s&1 == 0
			if !v.waiting {
				thisCPU().yield = true
				return interrupted
			}
			continue
		case 0x16, 0x17: // HVC, SMC
			if s>>26 == 0x17 {
				f.pc += 4
			}
			if k.psci(id, f) {
				return 0
			}
			continue
		case 0x18:
			if k.sysreg(id, f, s) {
				f.pc += 4
				continue
			}
		case 0x24: // data abort at stage 2
			romWrite := s&0x7c == 0x4c && f.hpfar != ^uint64(0)
			if s&0x3c != 4 && !romWrite || s&(1<<24) == 0 || s&(1<<7) != 0 {
				break
			}
			addr, length := f.ipa(), uint32(1)<<((s>>22)&3)
			var data uint64
			write := s&64 != 0
			if rt := (s >> 16) & 31; write && rt != 31 {
				data = f.x[rt] & (^uint64(0) >> (64 - length*8))
			}
			if p.kvmMMIO(k, id, addr, length, write, &data) {
				f.completeIO(s, data)
				continue
			}
			r.reason, r.addr, r.data, r.length, r.write = exitMMIO, addr, data, length, 0
			if write {
				r.write = 1
			}
			v.pending = s
			return 0
		}
		// KVM_INTERNAL_ERROR_UNEXPECTED_EXIT_REASON with ESR and PC.
		r.reason, r.addr, r.data = exitInternalError, 2<<32|4, f.esr
		*(*uint64)(unsafe.Pointer(&r.length)) = f.pc
		return 0
	}
}

func (k *kvmVM) psci(id int, f *hypFrame) bool {
	fn := uint32(f.x[0]) &^ (1 << 30)
	v := &k.cpu[id]
	result := int64(-1)
	if v.features&kvmPSCI != 0 {
		switch fn {
		case 0x84000000:
			result = psciVersion
		case 0x84000001: // CPU_SUSPEND in standby
			if f.x[1]&(1<<16) == 0 {
				v.waiting = true
				result = 0
			} else {
				result = -2
			}
		case 0x84000002: // CPU_OFF
			v.stopped = true
			result = 0
		case 0x84000003, 0x84000004: // CPU_ON, AFFINITY_INFO
			target := f.x[1]
			result = -2
			if target < maxCPUs && k.cpu[target].ready {
				other := &k.cpu[target]
				if fn == 0x84000004 {
					result = 0
					if other.stopped {
						result = 1
					}
				} else if !other.stopped {
					result = -4
				} else if f.x[2]&3 == 0 && other.running == 0 {
					next := k.reset(int(target))
					next.pc, next.x[0], next.el1[26] = f.x[2], f.x[3], f.el1[26]
					other.stopped, other.waiting, other.pending = false, false, 0
					other.kick()
					result = 0
				}
			}
		case 0x84000006:
			result = 2 // MIGRATE_INFO_TYPE
		case 0x84000008, 0x84000009: // SYSTEM_OFF, SYSTEM_RESET
			v.run.reason, v.run.addr, v.run.data = exitSystemEvent, uint64(fn-0x84000007), 0
			return true
		case 0x8400000a: // PSCI_FEATURES
			switch uint32(f.x[1]) &^ (1 << 30) {
			case 0x84000000, 0x84000001, 0x84000002, 0x84000003, 0x84000004, 0x84000006, 0x84000008, 0x84000009, 0x8400000a:
				result = 0
			}
		}
	}
	f.x[0] = uint64(result)
	return false
}

func (k *kvmVM) sysreg(id int, f *hypFrame, s uint32) bool {
	code := uint16((s>>20&3)<<14 | (s>>14&7)<<11 | (s>>10&15)<<7 | (s>>1&15)<<3 | s>>17&7)
	rt, read := (s>>5)&31, s&1 != 0
	var value uint64
	if !read && rt != 31 {
		value = f.x[rt]
	}
	switch {
	case code>>14 == 1 && (code>>7)&15 == 7 && !read: // set/way cache maintenance
	case code>>14 == 2: // no guest debug
	case code == 0xc081: // ACTLR
	case code >= 0xc000 && code < 0xc040 && read:
		value, _ = cpuID(code, f.mpidr)
		if code == 0xc028 && k.cpu[id].features&kvmPMU == 0 {
			value &^= 0xf00
		}
	case code >= 0xc4f0 && code <= 0xc4f7 || code >= 0xdce0 && code <= 0xdcff || code >= 0xdf40 && code < 0xe000:
		if k.cpu[id].features&kvmPMU != 0 {
			k.cpu[id].pmu.access(code, read, &value)
		}
	case k.icc(id, code, read, &value):
	default:
		return false
	}
	if read && rt != 31 {
		f.x[rt] = value
	}
	return true
}
