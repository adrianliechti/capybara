//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// A cycle-only virtual PMU. PMCR.N is zero. The counter follows a
// 1 GHz virtual clock and never grants access to host performance data.
const cycleEnable = 1 << 31

type virtualPMU struct {
	initialized                           bool
	irq                                   uint32
	control, enabled, interrupt, overflow uint64
	filter, user, selector                uint64
	count, last                           uint64
}

func (p *process) pmuAttr(v *kvmCPU, op uint32, arg uint64) uint64 {
	b := p.words(arg, 3, vm.Read)
	if b == nil {
		return badAddress
	}
	pair, attr, addr := b[0], b[1], b[2]
	if pair != 0 || v.features&kvmPMU == 0 || attr > 1 {
		return noAttribute
	}
	if op == kvmHasDeviceAttr {
		return 0
	}
	pm := &v.pmu
	if op == kvmGetDeviceAttr {
		if attr != 0 {
			return invalid
		}
		if !p.putInt(addr, uint64(pm.irq)) {
			return badAddress
		}
		return 0
	}
	if pm.initialized {
		return busy
	}
	if attr == 1 {
		pm.initialized = true
		return 0
	}
	src := p.user(addr, 4, vm.Read)
	if src == nil {
		return badAddress
	}
	n := *(*uint32)(unsafe.Pointer(&src[0]))
	if n < 16 || n >= 32 {
		return invalid
	}
	pm.irq = n
	return 0
}

func (m *virtualPMU) enabledCycles() bool {
	return m.control&1 != 0 && m.enabled&cycleEnable != 0 && m.filter&cycleEnable == 0
}

func (m *virtualPMU) update(now uint64) {
	if m.enabledCycles() {
		ticks := system.nanoseconds(now - m.last)
		if m.control&0x48 == 8 {
			ticks >>= 6
		}
		old := m.count
		m.count += ticks
		if m.count < old || m.control&0x40 == 0 && old>>32 != m.count>>32 {
			m.overflow |= cycleEnable
		}
	}
	m.last = now
}

func (m *virtualPMU) access(code uint16, read bool, value *uint64) {
	m.update(counter())
	var dst *uint64
	var mask uint64
	switch code {
	case 0xdce0: // PMCR
		if read {
			*value = 0x41000000 | m.control
			return
		}
		if *value&4 != 0 {
			m.count = 0
		}
		m.control = *value & 0x79
		return
	case 0xdce1, 0xdce2:
		dst = &m.enabled
	case 0xc4f1, 0xc4f2:
		dst = &m.interrupt
	case 0xdce3, 0xdcf3:
		dst = &m.overflow
	case 0xdce5:
		dst, mask = &m.selector, 31
	case 0xdce8:
		dst, mask = &m.count, ^uint64(0)
	case 0xdcf0:
		dst, mask = &m.user, 15
	case 0xdf7f:
		dst, mask = &m.filter, 0xffffffff
	default:
		*value = 0
		return
	}
	if read {
		*value = *dst
	} else if mask != 0 {
		*dst = *value & mask
	} else if code == 0xdce2 || code == 0xc4f2 || code == 0xdce3 {
		*dst &^= *value & cycleEnable
	} else {
		*dst |= *value & cycleEnable
	}
}
