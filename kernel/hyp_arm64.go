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
	maxVMs   = 4 // QEMU creates temporary VMs to probe host CPU features
	kvmSlots = 32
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
var _ [blockSize - hypState - unsafe.Sizeof(kvmVM{})]byte
var _ [255 - maxProcesses*maxVMs]byte

type hypRegion struct {
	ipa, va, size uint64
	readonly      bool
}

type hypervisor struct {
	machines [maxVMs]*kvmVM
}

type kvmVM struct {
	owner              *process
	base               uintptr
	vtcr, vttbr, limit uint64
	index, refs        int
	changing           bool
	slots              [kvmSlots]hypRegion
	cpu                [maxCPUs]kvmCPU
	devices            kvmDevices
}

func (p *process) canKVM() bool {
	return hasEL2 != 0 && gicv3 && p.config.Hypervisor && p.native() && !p.tool && !p.admin
}

func (h *hypervisor) active() bool {
	for _, m := range h.machines {
		if m != nil {
			return true
		}
	}
	return false
}

// Never release host frames that stage 2 can still reach.
func (h *hypervisor) pinned(start, end uint64) bool {
	for _, m := range h.machines {
		if m != nil {
			for _, a := range m.slots {
				if a.size != 0 && start < a.va+a.size && a.va < end {
					return true
				}
			}
		}
	}
	return false
}

func (h *hypervisor) release(m *memory) {
	for _, k := range h.machines {
		if k != nil {
			k.destroy(m)
		}
	}
}

func (k *kvmVM) destroy(m *memory) {
	k.closeEvents()
	for i := range k.cpu {
		if s := k.cpu[i].shared; s != nil {
			s.release()
		}
	}
	k.clearMappings(m)
	m.hyp.machines[k.index] = nil
	m.freeBlock(k.base)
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

func (p *process) newVM(bits uint64) (*kvmVM, uint64) {
	if bits == 0 {
		bits = maxIPA
	}
	if bits < 32 || bits > maxIPA {
		return nil, invalid
	}
	if p.shadow.blocks[0] != 0 {
		return nil, busy
	}
	for i, old := range p.hyp.machines {
		if old != nil {
			continue
		}
		base := p.allocateBlock()
		if base == 0 {
			return nil, noMemory
		}
		clear(bytesOf(direct(base), hypState+unsafe.Sizeof(kvmVM{})))
		k := (*kvmVM)(unsafe.Pointer(direct(base + hypState)))
		k.owner = p
		k.base, k.index, k.limit = base, i, 1<<bits
		k.vttbr = uint64(base) | uint64(1+p.slot*maxVMs+i)<<48
		// Start at level 1, 4 KiB granule, inner-shareable WBWA.
		k.vtcr = 0x80003540 | (64 - bits) | min(hypFeatures()&15, 5)<<16
		p.hyp.machines[i] = k
		hypFlush(k.vttbr)
		return k, 0
	}
	return nil, noSpace
}

func (p *process) setSlot(k *kvmVM, id uint64, a hypRegion) uint64 {
	if id >= kvmSlots || a.ipa&pageMask != 0 {
		return invalid
	}
	if k.changing {
		return busy
	}
	old := &k.slots[id]
	if a.size == 0 && old.size == 0 {
		return invalid
	}
	if a.size != 0 {
		if a.ipa >= k.limit || a.size > k.limit-a.ipa || !vm.Valid(a.va, a.size) ||
			!p.space.Uniform(a.va, a.size) || p.overlap(a.va, a.va+a.size) {
			return invalid
		}
		prot := p.space.Protection(a.va)
		if prot&vm.Read == 0 || !a.readonly && prot&vm.Write == 0 {
			return invalid
		}
		if old.size != 0 && (a.size != old.size || a.va != old.va || a.readonly != old.readonly) {
			return invalid
		}
		for i, b := range k.slots {
			if uint64(i) != id && b.size != 0 && a.ipa < b.ipa+b.size && b.ipa < a.ipa+a.size {
				return exists
			}
		}
		p.advise(a.va, a.size)
	}
	if old.size != 0 {
		// Break before make. Prevent re-entry while other vCPUs are
		// completing their current slice. No user pointers are retained.
		k.changing = true
		for i := range k.cpu {
			v := &k.cpu[i]
			v.kick()
			for v.running != 0 {
				breathe()
			}
		}
		k.clearMappings(&p.memory)
		k.changing = false
	}
	*old = a
	return 0
}

func (k *kvmVM) lookup(ipa uint64) *hypRegion {
	for i := range k.slots {
		a := &k.slots[i]
		if ipa-a.ipa < a.size {
			return a
		}
	}
	return nil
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
	pa := p.physical(va, access)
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

func (v *kvmCPU) kick() {
	if t := v.sleeper; t != nil && t.status == kvmWait {
		t.status = runnable
		v.sleeper = nil
	}
	if v.running != 0 && v.running != thisCPU().index+1 {
		sendKick(int(v.running - 1))
	}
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
		f.until = min(c.nextTimer, now+p.hz/500)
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
