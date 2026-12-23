//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// Roomette's accel/capybara package calls this private ABI. Capybara
// keeps the shadow tables between the kernel stack and nettool. Linux
// applications and the VMM use separate user-mode translation roots.
const (
	shadowRoot    = 0x40800000
	sysShadow     = 0x4342
	shadowVersion = 0x43420001

	shadowProbe = 0
	shadowRun   = 1
	shadowFlush = 2

	exitTimer        = 0
	exitSyscall      = 1
	exitReadFault    = 2 // fault address in the second return register
	exitWriteFault   = 3
	exitExecFault    = 4
	exitInterpretOne = 5
)

type shadowMMU struct {
	space      vm.GuestAddressSpace
	ramBase    uint64 // start of linear memory in the VMM's virtual address space
	generation uint64
	nextTable  uintptr // zero forces a rebuild before the next entry
	registers  registers

	runs, mappings, resets, syscalls, timerExits, faults, steps uint64
}

func (s *shadowMMU) report() {
	if s.runs == 0 {
		return
	}
	printText(archName + " shadow MMU: runs=")
	printNumber(s.runs)
	printText(" maps=")
	printNumber(s.mappings)
	printText(" resets=")
	printNumber(s.resets)
	printText(" calls=")
	printNumber(s.syscalls)
	printText(" ticks=")
	printNumber(s.timerExits)
	printText(" aborts=")
	printNumber(s.faults)
	printText(" steps=")
	printNumber(s.steps)
	put('\n')
}

func (s *shadowMMU) allocTable() uintptr {
	if s.nextTable >= toolBase {
		return 0
	}
	addr := s.nextTable
	s.nextTable += pageSize
	zeroPage(addr)
	return addr
}

func (s *shadowMMU) reset() {
	s.resets++
	invalidateGuest()
	s.nextTable = shadowRoot
	// The CPU saves the frame and switches back to the VMM root before
	// servicing any device. Omit all MMIO here, so Linux can place
	// application data at the same virtual addresses as our devices.
	root, l1 := s.allocTable(), s.allocTable()
	initRoot(root, l1)
}

// ReadPTE is called only while the VMM's root is active. GuestAddressSpace has
// checked the offset against the supplied RAM size. Check the process
// mapping independently, including holes and revoked access.
func (m *memory) ReadPTE(offset uint64) (uint64, bool) {
	word := m.user(m.shadow.ramBase+offset, 8, vm.Read)
	if word == nil {
		return 0, false
	}
	return *(*uint64)(unsafe.Pointer(&word[0])), true
}

// Follow only tables allocated by this shadow root. In particular,
// invalidating guest VA 0x40000000 must never change the kernel map.
func (s *shadowMMU) leaf(va uint64, create bool) *uint64 {
	tab := pageTable(shadowRoot)
	for shift := 39; shift > 12; shift -= 9 {
		desc := &tab[va>>shift&511]
		if *desc == 0 && create {
			next := s.allocTable()
			if next == 0 {
				s.nextTable = 0 // rebuild on the next call
				return nil
			}
			*desc = uint64(next) | tableDesc
		}
		next := uintptr(*desc & physMask)
		if !isTable(*desc) || next < shadowRoot || next >= s.nextTable {
			return nil // privileged identity mappings
		}
		tab = pageTable(next)
	}
	return &tab[va>>12&511]
}

// Linux can invalidate a range of one page directory or the entire
// space. A full flush is cheaper for large or wrapped intervals. After
// a range change the next root switch must see the updated page tables.
func (s *shadowMMU) flush(physicalBase, pageTableRoot, start, end uint64) {
	if s.nextTable == 0 || s.space.PageTableRoot != pageTableRoot || s.space.PhysicalBase != physicalBase {
		return
	}
	if end <= start || end > 1<<48 || end-start > 16<<20 {
		s.nextTable = 0
		return
	}
	changed := false
	for va := start &^ pageMask; va < end; va += pageSize {
		if pte := s.leaf(va, false); pte != nil && *pte != 0 {
			*pte = 0
			changed = true
		}
	}
	if changed {
		invalidateGuest()
	}
}

func (m *memory) mapGuest(va, access uint64) bool {
	s := &m.shadow
	offset, prot, ok := s.space.Walk(m, va, access)
	if !ok {
		return false
	}
	// A Linux PFN is an offset in ordinary, writable VMM memory.
	// Resolve it through the VMM's own page tables before making an
	// alias. Never accept a physical address supplied by the VMM.
	addr := s.ramBase + offset
	if m.user(addr, pageSize, vm.Write) == nil {
		return false
	}
	backing, _ := m.leaf(addr, false)
	if backing == nil || *backing&userAccess == 0 || !writable(*backing) {
		return false
	}
	entry := s.leaf(va, true)
	if entry == nil {
		return false
	}
	pte := *backing&physMask | permissions(prot)
	if *entry == pte {
		return false // e.g. an alignment exception, not a missing mapping
	}
	if *entry != 0 {
		// Break before make when a clean page becomes writable.
		*entry = 0
		invalidateGuest()
	}
	*entry = pte
	s.mappings++
	if prot&vm.Exec != 0 {
		syncGuestCode()
	}
	return true
}

// A private ABI for Roomette's Capybara accelerator. All arguments
// except the VMM base are lengths, offsets or guest virtual addresses.
func (p *process) shadowCall(t *thread) uint64 {
	if p.tool || load32(bootShadowMMU) != 1 {
		return unsupported
	}
	x := &t.x
	switch x[0] {
	case shadowProbe:
		return shadowVersion
	case shadowRun:
		event := p.enterGuest(x[1], x[2], x[3], x[4], x[5])
		if event >= exitReadFault && event <= exitExecFault {
			t.second(p.shadow.registers.far)
		}
		return event
	case shadowFlush:
		p.shadow.flush(x[1], x[2], x[3], x[4])
		return 0
	}
	return invalid
}

func (p *process) enterGuest(ramBase, ramSize, cpuOffset, registersOffset, generation uint64) uint64 {
	const frameSize = uint64(unsafe.Sizeof(guestFrame{}))
	if !vm.Valid(ramBase, ramSize) || ramSize > 1<<32 ||
		cpuOffset > ramSize-64 || registersOffset > ramSize-frameSize || (cpuOffset|registersOffset)&7 != 0 {
		return invalid
	}
	// The first two words of kw_cpu locate the active page tables.
	cpu := p.words(ramBase+cpuOffset, 2, vm.Read)
	frameBytes := p.user(ramBase+registersOffset, frameSize, vm.Write)
	if cpu == nil || frameBytes == nil {
		return badAddress
	}
	space := vm.GuestAddressSpace{RAMSize: ramSize, PhysicalBase: cpu[0], PageTableRoot: cpu[1]}
	s := &p.shadow
	if s.nextTable == 0 || s.ramBase != ramBase || s.space != space || s.generation != generation {
		s.ramBase, s.space, s.generation = ramBase, space, generation
		s.reset()
	}
	frame := (*guestFrame)(unsafe.Pointer(&frameBytes[0]))
	if !frame.load(&s.registers) {
		return unsupported
	}
	s.runs++
	event := p.runShadow(&s.registers)
	frame.save(&s.registers)
	return event
}

func (p *process) runShadow(r *registers) uint64 {
	deadline := min(counter()+p.hz/1000, p.nextTimer)
	armTimer(deadline)
	p.trapClock(true)
	event := uint64(exitInterpretOne)
	for retry := 0; retry < 256; {
		switchAddressSpace(shadowRoot | guestASID)
		enter(r)
		switchAddressSpace(p.root)
		if r.irq != 0 {
			finishIRQ()
			if early(deadline) {
				continue
			}
			p.yield = true
			p.shadow.timerExits++
			event = exitTimer
			break
		}
		access := r.trap()
		if access == trapSyscall {
			p.shadow.syscalls++
			event = exitSyscall
		} else if access != 0 && r.pageAbort() {
			if p.mapGuest(r.far, access) {
				retry++
				continue
			}
			switch access {
			case vm.Read:
				event = exitReadFault
			case vm.Write:
				event = exitWriteFault
			case vm.Exec:
				event = exitExecFault
			}
		}
		break
	}
	p.trapClock(false)
	if event == exitInterpretOne {
		p.shadow.steps++
	} else if event >= exitReadFault && event <= exitExecFault {
		p.shadow.faults++
	}
	return event
}
