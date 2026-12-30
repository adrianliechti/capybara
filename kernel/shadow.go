//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// Roomette's accel/capybara package calls this private ABI. Linux
// applications and the VMM use separate user-mode translation roots.
const (
	sysShadow     = 0x4342
	shadowVersion = 0x43420003

	shadowProbe = 0 // -> version
	shadowOpen  = 1 // RAM address, RAM size
	shadowRun   = 2 // CPU offset, frame offset, clock, flushes, count -> exit, address

	// What programs see of the CPU, as bits. AMD64 has shadowHidesCPUID. A
	// kernel without this call returns an error.
	shadowFeatures = 3
	// Programs read the CPU's own counter from now on, on AMD64. It returns
	// nanoseconds per tick, times 1<<32, which make this kernel's time of it.
	shadowCounter = 4

	exitTimer        = 0
	exitSyscall      = 1
	exitReadFault    = 2 // fault address in the second return register
	exitWriteFault   = 3
	exitExecFault    = 4
	exitInterpretOne = 5
)

// The shadow tables come in blocks that count as memory of the process. The
// first page holds the registers of the running application, and each cached
// address space has two more for its top-level tables. The rest is a pool.
const (
	shadowBlocks = 4
	shadowPages  = shadowBlocks * vm.BlockPages
	shadowSpaces = 16
	shadowBanks  = 12 // groups of ASIDs above those of the native processes
	shadowWindow = 16 // map up to this many aligned pages around a fault

	maxFlushes  = 16
	flushAll    = ^uint64(0) // drop every address space
	flushPages  = 16         // more pages than this invalidate the whole space
	flushTables = 16 << 20   // a longer range drops the space's tables
)

// shadowSpace caches translations of one Linux page directory. Linux tells
// the VMM about every page whose access it takes away, in any address space,
// so a space stays valid while others run.
type shadowSpace struct {
	pageTableRoot uint64
	used          uint64 // when it last ran, zero if the slot is free
	tables        uint16 // pages from the pool, linked through shadowMMU.next

	// The last fault that Linux handles. It has normally filled in the page
	// when the space runs again, so map it without taking the fault twice.
	fault, access uint64
}

type shadowFlush struct{ physicalBase, pageTableRoot, start, end uint64 }

type shadowMMU struct {
	guest       vm.GuestAddressSpace  // the space that runs now or ran last
	ramBase     uint64                // start of linear memory in the VMM's address space
	blocks      [shadowBlocks]uintptr // allocated on demand, in this order
	asid        uintptr               // first identifier in this shadow MMU's group
	spaces      [shadowSpaces]shadowSpace
	next        [shadowPages]uint16
	running     bool   // a CPU is in runShadow
	free, fresh uint16 // released pages, and the first that was never used

	clock, clockAt uint64 // Linux's clock and the CPU's counter at the last entry
	ownCounter     bool   // applications read the CPU's counter, see shadowCounter

	runs, mappings, resets, syscalls, timerExits, faults, steps, clocks uint64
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
	printText(" clocks=")
	printNumber(s.clocks)
	put('\n')
}

// page returns the physical address of a page of the pool.
func (s *shadowMMU) page(i int) uintptr {
	return s.blocks[i/vm.BlockPages] + uintptr(i%vm.BlockPages)*pageSize
}

// owns tells the shadow MMU's own tables from the kernel's.
func (s *shadowMMU) owns(addr uintptr) bool {
	for _, block := range s.blocks {
		if block != 0 && addr&^blockMask == block {
			return true
		}
	}
	return false
}

func (s *shadowMMU) registers() *registers {
	return (*registers)(unsafe.Pointer(direct(s.blocks[0])))
}

func (s *shadowMMU) root(slot int) uintptr { return s.page(1 + 2*slot) }

// guestASID identifies one cached address space of the process.
func (s *shadowMMU) guestASID(slot int) uintptr {
	return s.asid + processASID(0)*uintptr(slot)
}

// Allocate identifiers only for processes using the shadow MMU. The
// hardware may have only 255 nonzero IDs. A regular fork takes just one.
// An MMU keeps its group through reopen and invalidates it before release.
func freeShadowASID() uintptr {
	for i := range shadowBanks {
		id := processASID(maxProcesses + i*shadowSpaces)
		taken := false
		for _, p := range processes {
			if p != nil && p.shadow.asid == id {
				taken = true
				break
			}
		}
		if !taken {
			return id
		}
	}
	return 0
}

// Each process has one shadow MMU. shadowRun names offsets within its
// current RAM, so a second open must never replace a live guest's RAM.
// Roomette unmaps the entire reservation at the end of Run. Discarding
// pages with madvise while the guest is running does not end ownership.
func (s *shadowMMU) unmap(start, end uint64) {
	if s.guest.RAMSize != 0 && start <= s.ramBase && end >= s.ramBase+s.guest.RAMSize {
		s.clearAll()
		s.guest = vm.GuestAddressSpace{}
	}
}

// openShadow starts with empty address spaces for a new VMM.
func (m *memory) openShadow(ramBase, ramSize uint64) bool {
	s := &m.shadow
	blocks, id := s.blocks, s.asid
	if blocks[0] == 0 {
		id = freeShadowASID()
		if id == 0 {
			return false
		}
		if blocks[0] = m.allocateBlock(); blocks[0] == 0 {
			return false
		}
	}
	*s = shadowMMU{
		ramBase: ramBase, guest: vm.GuestAddressSpace{RAMSize: ramSize},
		blocks: blocks, asid: id, fresh: 1 + 2*shadowSpaces,
	}
	zeroPage(direct(blocks[0]))
	s.registers().initFP()
	for slot := range s.spaces {
		s.initRoot(slot)
	}
	return true
}

func (s *shadowMMU) release(m *memory) {
	if s.blocks[0] == 0 {
		return
	}
	for slot := range s.spaces {
		invalidateSpace(s.guestASID(slot))
	}
	s.asid = 0
	for i, block := range s.blocks {
		if block != 0 {
			m.freeBlock(block)
			s.blocks[i] = 0
		}
	}
}

// Besides an application's pages, a root has only the kernel's mappings.
func (s *shadowMMU) initRoot(slot int) {
	root := s.root(slot)
	zeroPage(direct(root))
	zeroPage(direct(root + pageSize))
	initRoot(root, root+pageSize)
	invalidateSpace(s.guestASID(slot))
}

// clear drops all translations of one address space.
func (s *shadowMMU) clear(slot int) {
	space := &s.spaces[slot]
	last := space.tables
	if last == 0 {
		return // every translation needs a last-level table
	}
	for s.next[last] != 0 {
		last = s.next[last]
	}
	s.next[last], s.free = s.free, space.tables
	space.tables = 0
	s.initRoot(slot)
	s.resets++
}

func (s *shadowMMU) clearAll() {
	for slot := range s.spaces {
		s.clear(slot)
	}
}

// slot finds the current address space, replacing the one that has not run
// for the longest time.
func (s *shadowMMU) slot() int {
	s.runs++
	oldest := 0
	for i := range s.spaces {
		space := &s.spaces[i]
		if space.used != 0 && space.pageTableRoot == s.guest.PageTableRoot {
			space.used = s.runs
			return i
		}
		if space.used < s.spaces[oldest].used {
			oldest = i
		}
	}
	s.clear(oldest)
	s.spaces[oldest] = shadowSpace{pageTableRoot: s.guest.PageTableRoot, used: s.runs}
	return oldest
}

// allocTable returns zero after it had to clear the space itself, when a
// walk that holds pointers to its tables starts again.
func (m *memory) allocTable(slot int) uintptr {
	s := &m.shadow
	i := s.free
	if i == 0 && s.fresh < shadowPages && s.blocks[s.fresh/vm.BlockPages] == 0 {
		// Do without a further block when memory is short.
		s.blocks[s.fresh/vm.BlockPages] = m.allocateBlock()
	}
	if i == 0 && (s.fresh == shadowPages || s.blocks[s.fresh/vm.BlockPages] == 0) {
		victim := slot
		for j := range s.spaces {
			if j != slot && s.spaces[j].tables != 0 &&
				(victim == slot || s.spaces[j].used < s.spaces[victim].used) {
				victim = j
			}
		}
		s.clear(victim)
		if victim == slot {
			return 0
		}
		i = s.free
	}
	if i != 0 {
		s.free = s.next[i]
	} else {
		i = s.fresh
		s.fresh++
	}
	s.next[i] = s.spaces[slot].tables
	s.spaces[slot].tables = i
	addr := s.page(int(i))
	zeroPage(direct(addr))
	return addr
}

// shadowTable returns the last-level table for va. Follow only tables allocated
// by this space. In particular, invalidating guest VA 0x40000000 must
// never change the kernel map.
func (m *memory) shadowTable(slot int, va uint64, create bool) *table {
	s := &m.shadow
retry:
	tab := pageTable(s.root(slot))
	for shift := 39; shift > 12; shift -= 9 {
		desc := &tab[va>>shift&511]
		if *desc == 0 && create {
			next := m.allocTable(slot)
			if next == 0 {
				goto retry
			}
			publish(desc, uint64(next)|tableDesc)
		}
		next := uintptr(*desc & physMask)
		if !isTable(*desc) || !s.owns(next) {
			return nil // privileged identity mappings
		}
		tab = pageTable(next)
	}
	return tab
}

// flushShadow drops a range of one page directory, whether or not it runs. A
// full flush is cheaper for large or wrapped intervals.
func (m *memory) flushShadow(f *shadowFlush) {
	s := &m.shadow
	if f.physicalBase != s.guest.PhysicalBase {
		s.clearAll()
		return
	}
	for slot := range s.spaces {
		space := &s.spaces[slot]
		if space.used == 0 || space.pageTableRoot != f.pageTableRoot {
			continue
		}
		if f.end <= f.start || f.end > 1<<48 || f.end-f.start > flushTables {
			s.clear(slot)
			return
		}
		changed := 0
		var tab *table
		for va := f.start &^ pageMask; va < f.end; va += pageSize {
			if tab == nil || va>>12&511 == 0 {
				if tab = m.shadowTable(slot, va, false); tab == nil {
					va |= 511 * pageSize // the last page of this table
					continue
				}
			}
			if pte := &tab[va>>12&511]; *pte != 0 {
				*pte = 0
				if changed++; changed <= flushPages {
					invalidatePage(s.guestASID(slot), va)
				}
			}
		}
		if changed > flushPages {
			invalidateSpace(s.guestASID(slot))
		}
		return
	}
}

// ReadPTE reads Linux's page tables. GuestAddressSpace has checked the
// offset against the supplied RAM size. Check the process mapping
// independently, including holes and revoked access.
func (m *memory) ReadPTE(offset uint64) (uint64, bool) {
	word := m.physical(m.shadow.ramBase+offset, vm.Read)
	if word == 0 {
		return 0, false
	}
	return *(*uint64)(unsafe.Pointer(word)), true
}

// backing returns the VMM's own entry and the physical address of a page
// that Linux may hand to an application. A Linux PFN is an offset in ordinary, writable VMM memory.
// Never accept a physical address supplied by the VMM.
func (m *memory) backing(offset uint64, create bool) (*uint64, uint64) {
	addr := m.shadow.ramBase + offset
	if create && m.physical(addr, vm.Write) == 0 {
		return nil, 0
	}
	entry, _ := m.leaf(addr, false)
	if entry == nil || *entry&userAccess == 0 || !writable(*entry) {
		return nil, 0
	}
	return entry, pageAddress(*entry, addr)
}

// mapGuest handles a fault with either translation root active. It reads
// and writes tables through the kernel's own mapping of RAM. The pages
// next to the address that Linux has made accessible are mapped along.
func (m *memory) mapGuest(slot int, va, access uint64) bool {
	s := &m.shadow
	offset, ok := s.guest.Table(m, va)
	if !ok {
		return false
	}
	linux := m.physical(s.ramBase+offset, vm.Read)
	if linux == 0 {
		return false
	}
	ptes := (*table)(unsafe.Pointer(linux))
	index := va >> 12 & 511
	offset, prot, ok := s.guest.Page(ptes[index], access)
	if !ok {
		return false
	}
	backing, page := m.backing(offset, true)
	if backing == nil {
		return false
	}
	entries := m.shadowTable(slot, va, true)
	if entries == nil {
		return false
	}
	entry := &entries[index]
	if *entry == page|permissions(prot) {
		return false // e.g. an alignment exception, not a missing mapping
	}
	if *entry != 0 {
		// Break before make when a clean page becomes writable.
		*entry = 0
		invalidatePage(s.guestASID(slot), va)
	}
	*backing |= aliased // see memory.change
	s.share(entry, page, prot)
	first, mapped := index&^(shadowWindow-1), prot
	for i := first; i < first+shadowWindow; i++ {
		if entries[i] != 0 {
			continue
		}
		if offset, prot, ok := s.guest.Page(ptes[i], vm.Read); ok {
			if backing, page := m.backing(offset, false); backing != nil {
				*backing |= aliased
				s.share(&entries[i], page, prot)
				mapped |= prot
			}
		}
	}
	publishPage()
	if mapped&vm.Exec != 0 {
		syncGuestCode()
	}
	return true
}

func (s *shadowMMU) share(entry *uint64, page, prot uint64) {
	*entry = page | permissions(prot)
	s.mappings++
	if prot&vm.Exec != 0 {
		cleanCode(direct(uintptr(page)))
	}
}

// guestCode copies the instruction at a page that ran a moment ago.
func (m *memory) guestCode(slot int, pc uint64, code []byte) bool {
	for i := range code {
		tab := m.shadowTable(slot, pc+uint64(i), false)
		if tab == nil || tab[(pc+uint64(i))>>12&511] == 0 {
			return false
		}
		pa := tab[(pc+uint64(i))>>12&511]&physMask | (pc+uint64(i))&pageMask
		code[i] = *(*byte)(unsafe.Pointer(direct(uintptr(pa))))
	}
	return true
}

// guestClock is the nanosecond counter that applications share with Linux.
// The VMM read it just before this entry and reads it again after the exit,
// so an application never sees time run backwards.
func (p *process) guestClock() uint64 {
	p.shadow.clocks++
	return p.shadow.clock + system.nanoseconds(counter()-p.shadow.clockAt)
}

// A private ABI for Roomette's Capybara accelerator. All arguments except
// the RAM and flush addresses are lengths, offsets or guest addresses.
func (p *process) shadowCall(t *thread) uint64 {
	if p.tool || load32(bootShadowMMU) != 1 {
		return unsupported
	}
	x := &t.x
	switch x[0] {
	case shadowProbe:
		return shadowVersion
	case shadowFeatures:
		return shadowFeatureBits()
	case shadowCounter:
		if !canShareCounter || p.shadow.running || p.shadow.guest.RAMSize == 0 {
			return unsupported
		}
		p.shadow.ownCounter = true
		return system.scale
	case shadowOpen:
		if !vm.Valid(x[1], x[2]) || x[2] > 1<<32 {
			return invalid
		}
		if p.shadow.running || p.shadow.guest.RAMSize != 0 || p.hyp.active() {
			return busy // concurrent guests in this process use translation
		}
		if !p.openShadow(x[1], x[2]) {
			return noMemory
		}
		return 0
	case shadowRun:
		event, address := p.enterGuest(x[1], x[2], x[3], x[4], x[5])
		if event >= exitReadFault && event <= exitExecFault {
			t.second(address)
		}
		return event
	}
	return invalid
}

func (p *process) enterGuest(cpuOffset, frameOffset, clock, flushes, count uint64) (uint64, uint64) {
	const frameSize = uint64(unsafe.Sizeof(guestFrame{}))
	s := &p.shadow
	if s.running {
		return invalid, 0 // it has one set of registers
	}
	s.clock, s.clockAt = clock, counter()
	size := s.guest.RAMSize // zero before shadowOpen
	if size < frameSize || cpuOffset > size-64 || frameOffset > size-frameSize || (cpuOffset|frameOffset)&7 != 0 ||
		count > maxFlushes && count != flushAll {
		return invalid, 0
	}
	if count == flushAll {
		s.clearAll()
	} else if count != 0 {
		words := p.words(flushes, count*uint64(unsafe.Sizeof(shadowFlush{})/8), vm.Read)
		if words == nil {
			return badAddress, 0
		}
		for i := range int(count) {
			flush := shadowFlush{words[4*i], words[4*i+1], words[4*i+2], words[4*i+3]}
			p.flushShadow(&flush)
		}
	}
	// The first two words of kw_cpu locate the active page tables.
	cpu := p.words(s.ramBase+cpuOffset, 2, vm.Read)
	frameBytes := p.user(s.ramBase+frameOffset, frameSize, vm.Write)
	if cpu == nil || frameBytes == nil {
		return badAddress, 0
	}
	if base := cpu[0]; s.guest.PhysicalBase != base {
		s.clearAll()
		s.guest.PhysicalBase = base
	}
	s.guest.PageTableRoot = cpu[1]
	frame, r := (*guestFrame)(unsafe.Pointer(&frameBytes[0])), s.registers()
	if !frame.load(r) {
		return unsupported, 0
	}
	r.setClock(clock, s.clockAt)
	slot := s.slot()
	if s.runs%collapseEvery == collapseFirst {
		p.collapse()
	}
	s.running = true
	event := p.runShadow(slot, r)
	s.running = false
	// Another thread may have taken the frame away.
	if p.user(s.ramBase+frameOffset, frameSize, vm.Write) == nil {
		return badAddress, 0
	}
	frame.save(r)
	return event, r.far
}

func (p *process) runShadow(slot int, r *registers) uint64 {
	s := &p.shadow
	space := &s.spaces[slot]
	if space.access != 0 {
		p.mapGuest(slot, space.fault, space.access)
		space.access = 0
	}
	deadline := min(s.clockAt+p.hz/1000, thisCPU().nextTimer)
	armTimer(deadline)
	if !s.ownCounter {
		trapCounter(true)
	}
	enterShadow(s.root(slot) | s.guestASID(slot))
	event := uint64(exitInterpretOne)
	for retry := 0; retry < 256; {
		resume(r, nil)
		if r.irq != 0 {
			finishIRQ()
			if early(deadline) {
				continue
			}
			thisCPU().yield = true
			s.timerExits++
			event = exitTimer
			break
		}
		access := r.trap()
		if access == trapSyscall {
			s.syscalls++
			event = exitSyscall
		} else if access != 0 && r.pageAbort() {
			if p.mapGuest(slot, r.far, access) {
				retry++
				continue
			}
			space.fault, space.access = r.far, access
			s.faults++
			switch access {
			case vm.Read:
				event = exitReadFault
			case vm.Write:
				event = exitWriteFault
			case vm.Exec:
				event = exitExecFault
			}
		} else if p.readSystem(slot, r) {
			continue
		}
		break
	}
	leaveShadow(p.root | p.asid)
	if !s.ownCounter {
		trapCounter(false)
	}
	s.clocks += r.takeClocks()
	if event == exitInterpretOne {
		s.steps++
	}
	return event
}
