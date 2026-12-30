//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// EL2 runs with physical addresses. A VM owns an aligned block containing
// the stage 2 root, one page of kernel context per CPU and its control state.
// None of those pages are mapped into the VMM.
const (
	hypIRQ   = ^uint64(0)
	maxIPA   = 40
	hypState = (2 + maxCPUs) * pageSize
)

func hypRun(frame uintptr)
func hypFlush(root uint64)
func hypFeatures() uint64

// Offsets shared with hyp_arm64.s. The host save area starts at byte 1152.
type hypFrame struct {
	x                              [31]uint64
	pc, psr, esr, far, hpfar       uint64
	vctl, vcval, pctl, pcval       uint64
	vttbr, hcr, mpidr, until, vtcr uint64
	lines, cycles, start           uint64
	el1                            [32]uint64
	simd                           [32][2]uint64
}

var _ [320]byte = [unsafe.Offsetof(hypFrame{}.vttbr)]byte{}
var _ [384]byte = [unsafe.Offsetof(hypFrame{}.el1)]byte{}
var _ [1152]byte = [unsafe.Sizeof(hypFrame{})]byte{}
var _ [255 - maxProcesses*maxVMs]byte

type kvmArch struct {
	vtcr, vttbr uint64
	devices     kvmDevices
}

func kvmAvailable() bool { return hasEL2 != 0 && gicv3 }

func kvmAddressBits(bits uint64) uint64 {
	if bits == 0 {
		return maxIPA
	}
	if bits < 32 || bits > maxIPA {
		return 0
	}
	return bits
}

func (k *kvmVM) initArch(bits uint64) {
	k.vttbr = uint64(k.base) | uint64(1+k.owner.slot*maxVMs+k.index)<<48
	// Start at level 1, 4 KiB granule, inner-shareable WBWA.
	k.vtcr = 0x80003540 | (64 - bits) | min(hypFeatures()&15, 5)<<16
	hypFlush(k.vttbr)
}

func (k *kvmVM) root() *[1024]uint64 {
	return (*[1024]uint64)(unsafe.Pointer(direct(k.base)))
}

// All CPUs have left the guest. Invalidate the VMID before returning any
// tables to the physical allocator. The RAM belongs to the VMM throughout.
func (k *kvmVM) clearMappings(m *memory) {
	hypFlush(k.vttbr)
	for i, root := range k.root() {
		if root != 0 {
			l2 := uintptr(root & physMask)
			for _, e := range pageTable(l2) {
				if isTable(e) {
					m.freePage(uintptr(e & physMask))
				}
			}
			m.freePage(l2)
			k.root()[i] = 0
		}
	}
}

// Resolve stage 2 faults lazily. Aligned 2 MiB runs can be blocks only
// where the entire block is inside the same slot with the same permissions.
func (p *process) mapHyp(k *kvmVM, ipa uint64, write bool) (bool, uint64) {
	a := k.lookup(ipa)
	if a == nil || a.readonly && write {
		return false, 0
	}
	access, attr := uint64(vm.Write), uint64(0x7fc) // AF, inner shareable, RW, normal WB
	if a.readonly {
		access, attr = vm.Read, attr&^(1<<7)
	}
	va := a.va + ipa - a.ipa
	pa := p.privatePhysical(va, access)
	if pa == 0 {
		return false, noMemory
	}
	host, _ := p.leaf(va, false)
	if *host&borrowedPages != 0 {
		return false, invalid
	}
	root := &k.root()[ipa>>30]
	if *root == 0 {
		page := p.allocate()
		if page == 0 {
			return false, noMemory
		}
		publish(root, uint64(page)|tableDesc)
	}
	e := &pageTable(uintptr(*root & physMask))[ipa>>21&511]
	start := ipa &^ blockMask
	if *e == 0 && isBlock(*host) && (ipa^va)&blockMask == 0 && start >= a.ipa && start+blockSize <= a.ipa+a.size {
		publish(e, *host&physMask|attr|1)
	} else if !isBlock(*e) {
		if *e == 0 {
			page := p.allocate()
			if page == 0 {
				return false, noMemory
			}
			publish(e, uint64(page)|tableDesc)
		}
		leaf := &pageTable(uintptr(*e & physMask))[ipa>>12&511]
		if *leaf == 0 {
			publish(leaf, uint64(pa-directMap)&physMask|attr|3)
		}
	}
	return true, 0
}

func (k *kvmVM) frame(id int) *hypFrame {
	return (*hypFrame)(unsafe.Pointer(direct(k.base + uintptr(2+id)*pageSize)))
}

func (k *kvmVM) reset(id int) *hypFrame {
	f := k.frame(id)
	*f = hypFrame{}
	f.psr, f.el1[0] = 0x3c5, 0x30d00800
	f.vttbr, f.vtcr, f.mpidr = k.vttbr, k.vtcr, 0x80000000|uint64(id)
	// AArch64, trap set/way, ACTLR, implementation-defined registers,
	// SMC, ID registers, WFI and physical interrupts.
	f.hcr = 1<<31 | 1<<22 | 1<<21 | 1<<20 | 1<<19 | 1<<18 | 1<<13 | 1<<9 | 0x3f
	k.cpu[id].ready = true
	return f
}

func (f *hypFrame) ipa() uint64 {
	return f.hpfar<<8&0xfffffffff000 | f.far&4095
}

func (p *process) runHyp(k *kvmVM, f *hypFrame) uint64 {
	c := thisCPU()
	for {
		now := counter()
		// With a virtual GIC, device threads can kick this CPU and the
		// guest timers interrupt EL2 directly. Use the scheduler's own
		// deadline instead of adding a 500 Hz userspace polling tick.
		f.until = c.nextTimer
		if !k.devices.gic.initialized {
			f.until = min(f.until, now+p.hz/500)
		}
		base := redistributor(int(c.index)) + 0x10000
		// A timer already presented to the GIC must not immediately
		// force us back out before the guest can acknowledge it.
		var mask uint32
		if f.vctl&3 == 1 && int64(f.vcval+f.el1[26]-now) <= 0 {
			mask |= 1 << 27
		}
		if f.pctl&3 == 1 && int64(f.pcval-now) <= 0 {
			mask |= 1 << 30
		}
		if mask != 0 {
			store32(base+0x180, mask)
		}
		unlock()
		hypRun(uintptr(unsafe.Pointer(f)) - directMap)
		lock()
		if mask != 0 {
			store32(base+0x100, mask)
		}
		if f.esr == hypIRQ {
			finishIRQ()
			c.yield = !early(c.nextTimer)
			return 0
		}
		if p.exited || p.execing {
			return 0
		}
		switch f.esr >> 26 {
		case 0x20, 0x24:
			if f.esr&0x3c == 4 {
				// A translation fault during a slot update is restartable.
				// Returning an unresolved fault would turn RAM into MMIO.
				if k.changing {
					return interrupted
				}
				resolved, err := p.mapHyp(k, f.ipa(), f.esr>>26 == 0x24 && f.esr&64 != 0)
				if resolved && err == 0 {
					continue
				}
				return err
			}
		}
		return 0
	}
}
