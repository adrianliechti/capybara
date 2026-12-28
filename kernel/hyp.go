//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// Each VM has a kernel-owned control block and holds private pages in
// the VMM's address space until its last VM, vCPU or device fd closes.
const (
	maxVMs   = 4 // QEMU uses temporary VMs for capability queries
	kvmSlots = 32
)

var _ [blockSize - hypState - unsafe.Sizeof(kvmVM{})]byte

type hypRegion struct {
	ipa, va, size uint64
	readonly      bool
}

type hypervisor struct {
	machines [maxVMs]*kvmVM
}

type kvmVM struct {
	owner       *process
	base        uintptr
	limit       uint64
	index, refs int
	changing    bool
	slots       [kvmSlots]hypRegion
	cpu         [kvmMaxCPUs]kvmCPU
	kvmArch
}

func (p *process) canKVM() bool {
	return p.config.Hypervisor && p.native() && !p.tool && !p.admin && kvmAvailable()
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

func (p *process) newVM(kind uint64) (*kvmVM, uint64) {
	bits := kvmAddressBits(kind)
	if bits == 0 {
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
		zeroPages(direct(base), (hypState+unsafe.Sizeof(kvmVM{})+pageMask)&^pageMask)
		k := (*kvmVM)(unsafe.Pointer(direct(base + hypState)))
		k.owner = p
		k.base, k.index, k.limit = base, i, 1<<bits
		k.initArch(bits)
		p.hyp.machines[i] = k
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

func (v *kvmCPU) kick() {
	if t := v.sleeper; t != nil && t.status == kvmWait {
		t.status = runnable
		v.sleeper = nil
	}
	if v.running != 0 && v.running != thisCPU().index+1 {
		sendKick(int(v.running - 1))
	}
}
