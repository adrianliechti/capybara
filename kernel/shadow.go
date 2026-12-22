//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// Optional single-vCPU Roomette backend. Only Capybara owns these
// page tables, in the spare area above the kernel stack and below nettool.
// The VMM and its guest use different translation roots in user mode.
const (
	shadowRoot    = 0x40800000
	shadowVersion = 0x43420001
	shadowTick    = 0
	shadowSyscall = 1
	shadowRead    = 2 // fault address in the second return register
	shadowWrite   = 3
	shadowExec    = 4
	shadowStep    = 5 // let Roomette interpret this instruction
)

type shadowSpace struct {
	guest            vm.GuestSpace
	base, generation uint64
	next             uintptr
	regs             registers

	runs, maps, resets, calls, ticks, faults, steps uint64
}

func (s *shadowSpace) report() {
	if s.runs == 0 {
		return
	}
	printText(archName + " shadow MMU: runs=")
	printNumber(s.runs)
	printText(" maps=")
	printNumber(s.maps)
	printText(" resets=")
	printNumber(s.resets)
	printText(" calls=")
	printNumber(s.calls)
	printText(" ticks=")
	printNumber(s.ticks)
	printText(" aborts=")
	printNumber(s.faults)
	printText(" steps=")
	printNumber(s.steps)
	put('\n')
}

func (s *shadowSpace) alloc() uintptr {
	if s.next >= toolBase {
		return 0
	}
	addr := s.next
	s.next += pageSize
	zeroPage(addr)
	return addr
}

func (s *shadowSpace) reset() {
	s.resets++
	invalidateGuest()
	s.next = shadowRoot
	// The CPU saves the frame and switches back to the VMM root before
	// servicing any device. Omit all MMIO here, so Linux can place
	// application data at the same virtual addresses as our devices.
	root, l1 := s.alloc(), s.alloc()
	initRoot(root, l1)
}

// ReadPTE is called only while the VMM's root is active. GuestSpace has
// checked the offset against the supplied RAM size. Check the process
// mapping independently, including holes and revoked access.
func (m *memory) ReadPTE(offset uint64) (uint64, bool) {
	word := m.user(m.shadow.base+offset, 8, vm.Read)
	if word == nil {
		return 0, false
	}
	return *(*uint64)(unsafe.Pointer(&word[0])), true
}

// Follow only tables allocated by this shadow root. In particular,
// invalidating guest VA 0x40000000 must never change the kernel map.
func (s *shadowSpace) leaf(va uint64, create bool) *uint64 {
	tab := pageTable(shadowRoot)
	for shift := 39; shift > 12; shift -= 9 {
		desc := &tab[va>>shift&511]
		if *desc == 0 && create {
			next := s.alloc()
			if next == 0 {
				s.next = 0 // rebuild on the next call
				return nil
			}
			*desc = uint64(next) | tableDesc
		}
		next := uintptr(*desc & physMask)
		if !isTable(*desc) || next < shadowRoot || next >= s.next {
			return nil // privileged identity mappings
		}
		tab = pageTable(next)
	}
	return &tab[va>>12&511]
}

// Linux can invalidate a range of one page directory or the entire
// space. A full flush is cheaper for large or wrapped intervals. After
// a range change the next root switch must see the updated page tables.
func (s *shadowSpace) flush(phys, pgd, start, end uint64) {
	if s.next == 0 || s.guest.PGD != pgd || s.guest.PhysBase != phys {
		return
	}
	if end <= start || end > 1<<48 || end-start > 16<<20 {
		s.next = 0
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
	offset, prot, ok := s.guest.Walk(m, va, access)
	if !ok {
		return false
	}
	// A Linux PFN is an offset in ordinary, writable VMM memory.
	// Resolve it through the VMM's own page tables before making an
	// alias. Never accept a physical address supplied by the VMM.
	addr := s.base + offset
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
	s.maps++
	if prot&vm.Exec != 0 {
		syncGuestCode()
	}
	return true
}

// A private ABI for the optional Roomette overlay. All arguments
// except the VMM base are lengths, offsets or guest virtual addresses.
func (p *process) shadowCall(t *thread) uint64 {
	if p.tool || load32(bootInfo+16) != 1 {
		return unsupported
	}
	x := &t.x
	switch x[0] {
	case 0:
		return shadowVersion
	case 1:
		event := p.enterGuest(x[1], x[2], x[3], x[4], x[5])
		if event >= shadowRead && event <= shadowExec {
			t.second(p.shadow.regs.far)
		}
		return event
	case 2:
		p.shadow.flush(x[1], x[2], x[3], x[4])
		return 0
	}
	return invalid
}

func (p *process) enterGuest(base, size, cpu, frame, generation uint64) uint64 {
	if !vm.Valid(base, size) || size > 1<<32 ||
		cpu > size-64 || frame > size-uint64(unsafe.Sizeof(guestFrame{})) || (cpu|frame)&7 != 0 {
		return invalid
	}
	c := p.words(base+cpu, 2, vm.Read)
	b := p.user(base+frame, uint64(unsafe.Sizeof(guestFrame{})), vm.Write)
	if c == nil || b == nil {
		return badAddress
	}
	space := vm.GuestSpace{Size: size, PhysBase: c[0], PGD: c[1]}
	s := &p.shadow
	if s.next == 0 || s.base != base || s.guest != space || s.generation != generation {
		s.base, s.guest, s.generation = base, space, generation
		s.reset()
	}
	f := (*guestFrame)(unsafe.Pointer(&b[0]))
	r := &s.regs
	if !f.load(r) {
		return unsupported
	}
	s.runs++
	event := p.runShadow(r)
	f.save(r)
	return event
}

func (p *process) runShadow(r *registers) uint64 {
	p.beginSlice()
	event := uint64(shadowStep)
	for retry := 0; retry < 256; retry++ {
		switchAddressSpace(shadowRoot | guestASID)
		enter(r)
		switchAddressSpace(p.root)
		if r.irq != 0 {
			finishIRQ()
			p.yield = true
			p.shadow.ticks++
			event = shadowTick
			break
		}
		access := r.trap()
		if access == trapSyscall {
			p.shadow.calls++
			event = shadowSyscall
		} else if access != 0 && r.pageAbort() {
			if p.mapGuest(r.far, access) {
				continue
			}
			switch access {
			case vm.Read:
				event = shadowRead
			case vm.Write:
				event = shadowWrite
			case vm.Exec:
				event = shadowExec
			}
		}
		break
	}
	p.endSlice(event)
	if event == shadowStep {
		p.shadow.steps++
	} else if event >= shadowRead && event <= shadowExec {
		p.shadow.faults++
	}
	return event
}
