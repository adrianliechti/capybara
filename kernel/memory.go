//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// QEMU's loader stages the user programs in RAM, with their sizes in a page
// of 32-bit fields. The kernel never hands out that part of memory.
const (
	toolBase       = 0x41000000 // network utility
	bootInfo       = 0x41fff000
	bootGuestSize  = bootInfo
	bootMode       = bootInfo + 4
	bootToolSize   = bootInfo + 8
	bootGICVersion = bootInfo + 12
	bootShadowMMU  = bootInfo + 16
	bootRAMSize    = bootInfo + 20 // MiB
	bootCPUs       = bootInfo + 24
	bootGuests     = bootInfo + 48 // the guests that the launcher has, as bits

	elfBase  = 0x42000000 // -device loader,force-raw=on
	elfLimit = 0x54000000 // at most 288 MiB for the launcher of the guests
)

func switchRoot(addr uintptr)
func invalidate()

// zeroPages requires a non-empty page-aligned extent. Large guest RAM
// faults set up the architecture's clearing loop just once per block.
func zeroPages(addr, size uintptr)
func zeroPage(addr uintptr) { zeroPages(addr, pageSize) }
func publishPage()

// The direct QEMU loader reports the actual RAM in MiB. A missing
// size used to imply 1 GiB. Never round a smaller machine up to it.
func ramSize() uint64 {
	if mib := load32(bootRAMSize); mib != 0 {
		return uint64(mib) << 20
	}
	return 1 << 30
}

// frameTable has the state of all physical memory, behind the kernel's stack.
const (
	frameTable = 0x40800000
	maxRAM     = 128 << 30
	maxBlocks  = (maxRAM + 4<<30) / vm.BlockSize
)

var _ [toolBase - frameTable - maxBlocks*unsafe.Sizeof(vm.Block{})]byte

type frameAllocator struct{ vm.Frames }

var frames frameAllocator

// addRAM makes a range available, except for what the kernel and the
// loader's images occupy.
func (f *frameAllocator) addRAM(start, end uint64) {
	if f.Total() == 0 {
		f.Init(0, unsafe.Slice((*vm.Block)(unsafe.Pointer(uintptr(frameTable))), maxBlocks))
	}
	end = min(end, maxRAM+4<<30)
	image := uint64(min(load32(bootGuestSize), elfLimit-elfBase))
	if base := kernelPhysical(ram); start < base {
		f.Add(start, min(end, base))
	}
	f.Add(max(start, kernelPhysical(elfBase)+image), end)
}

// memory is what one process has: its address space and the frames behind it.
type memory struct {
	fileMappings
	account *application // a single physical memory allowance across fork
	exe     vm.Image
	image   *guestImage // nil if the boot loader supplied it
	interp  *guestImage // snapshot supplying the interpreter's demand-paged segments
	space   vm.Space
	shadow  shadowMMU
	hyp     hypervisor
	root    uintptr
	asid    uintptr

	programBreak uint64
	used, limit  uint64                         // resident bytes and family limit
	huge         [4]struct{ start, end uint64 } // madvise(MADV_HUGEPAGE)
}

const (
	blockSize = vm.BlockSize
	blockMask = blockSize - 1
	// These pages belong to the backing object, not the page table.
	borrowedPages = sharedPage | filePage
)

// Small kernel objects can share a block without sharing pages. Reserve
// exactly the page-aligned extent needed by each process and each family.
func kernelPages(n int) unsafe.Pointer {
	addr := frames.PageRun(n)
	if addr == 0 {
		return nil
	}
	at := direct(uintptr(addr))
	zeroPages(at, uintptr(n*pageSize))
	return unsafe.Pointer(at)
}

func freeKernelPages(ptr unsafe.Pointer, n int) {
	at := uint64(uintptr(ptr) - directMap)
	for i := range n {
		if !frames.ReleasePage(at + uint64(i)*pageSize) {
			panicText("released a kernel page that is not in use")
		}
	}
}

// The tables that would grow with both process and descriptor limits
// live in individual pages. They belong to the family across fork and
// exec. Charge them just like pages of a shared mapping.
func (a *application) tablePage(limit uint64) unsafe.Pointer {
	if a.charged+pageSize > limit {
		return nil
	}
	at := frames.Page()
	if at == 0 {
		return nil
	}
	a.charged += pageSize
	zeroPage(direct(uintptr(at)))
	return unsafe.Pointer(direct(uintptr(at)))
}

func (a *application) dropTablePage(page unsafe.Pointer) {
	if !frames.ReleasePage(uint64(uintptr(page) - directMap)) {
		panicText("released an unused application table page")
	}
	a.charged -= pageSize
}

func (m *memory) allocateBlock() uintptr {
	if m.account.charged+blockSize > m.limit {
		return 0
	}
	p := frames.Block()
	if p != 0 {
		m.used += blockSize
		m.account.charged += blockSize
	}
	return uintptr(p)
}

func (m *memory) allocate() uintptr {
	if m.account.charged+pageSize > m.limit {
		return 0
	}
	p := uintptr(frames.Page())
	if p != 0 {
		m.used += pageSize
		m.account.charged += pageSize
		zeroPage(direct(p))
	}
	return p
}

// A frame that is released twice means that two owners could write to it.
func (m *memory) freePage(addr uintptr) {
	if !frames.ReleasePage(uint64(addr)) {
		panicText("released a page that is not in use")
	}
	m.used -= pageSize
	m.account.charged -= pageSize
}

func (m *memory) freeBlock(addr uintptr) {
	if !frames.ReleaseBlock(uint64(addr)) {
		panicText("released a block that is not in use")
	}
	m.used -= blockSize
	m.account.charged -= blockSize
}

// load starts an address space for the program at a physical address.
func (m *memory) load(image []byte, slot int, limit uint64) uint64 {
	m.limit, m.asid = limit, processASID(slot)
	if !m.exe.ParseMachine(image, elfMachine) {
		return badExecutable
	}
	m.space.Reset()
	m.programBreak = breakBase
	// Every process has its own top-level tables, sharing only the
	// privileged mappings of the kernel.
	m.root = m.allocate()
	if m.root == 0 {
		return noMemory
	}
	l1 := m.allocate()
	if l1 == 0 {
		return noMemory
	}
	initRoot(m.root, l1)
	invalidateSpace(m.asid)
	return 0
}

// release returns all frames. No CPU may use the address space any more.
func (m *memory) release() {
	m.hyp.release(m)
	m.shadow.release(m)
	if m.image != nil {
		m.image.release()
		m.image = nil
	}
	if m.interp != nil {
		m.interp.release()
		m.interp = nil
	}
	m.forget(0, vm.Limit)
	if m.root != 0 {
		m.freeTable(m.root, 39)
		m.root = 0
	}
	invalidateSpace(m.asid)
}

// freeTable descends only into tables of this process. The kernel's are not
// among the frames, and its mappings of RAM are not for user mode.
func (m *memory) freeTable(addr uintptr, shift uint) {
	if shift == 12 {
		m.freeLeaves(pageTable(addr))
		m.freePage(addr)
		return
	}
	for i, entry := range pageTable(addr) {
		if entry == 0 || shift == 39 && i >= 256 {
			continue
		}
		pa := uintptr(entry & physMask)
		switch {
		case isTable(entry):
			if frames.Contains(uint64(pa)) {
				m.freeTable(pa, shift-9)
			}
		case shift == 21:
			m.freeLeaf(entry)
		}
	}
	m.freePage(addr)
}

// publish enters a page or a table that is ready for use. The other CPUs walk
// the tables at any time, without the lock, and must not find it before its
// contents: what they write to a page that still gets cleared would be lost.
func publish(entry *uint64, value uint64) {
	barrier()
	*entry = value
	publishPage()
}

// leaf returns a page's PTE, or the entry of a 2 MiB block, and the next
// address to inspect. Skipping a missing subtree keeps munmap cheap even
// for multi-gigabyte sparse reservations.
func (m *memory) leaf(va uint64, create bool) (*uint64, uint64) { return m.walk(va, 12, create) }

func (m *memory) walk(va uint64, last uint, create bool) (*uint64, uint64) {
	table := pageTable(m.root)
	for shift := uint(39); ; shift -= 9 {
		entry := &table[va>>shift&511]
		next := (va>>shift + 1) << shift
		if shift == last || isBlock(*entry) {
			return entry, next
		}
		if *entry == 0 && create {
			pa := m.allocate()
			if pa == 0 {
				return nil, next
			}
			publish(entry, uint64(pa)|tableDesc)
		}
		if !isTable(*entry) {
			return nil, next
		}
		table = pageTable(uintptr(*entry & physMask))
	}
}

// pageAddress is the physical page that a leaf maps va to.
func pageAddress(entry, va uint64) uint64 {
	if isBlock(entry) {
		return entry&physMask | va&blockMask&^pageMask
	}
	return entry & physMask
}

// advise remembers where the process wants 2 MiB pages, if there is room.
func (m *memory) advise(start, size uint64) {
	for i := range m.huge {
		h := &m.huge[i]
		if h.end == 0 || h.start <= start && start <= h.end {
			if h.end == 0 {
				h.start = start
			}
			h.end = max(h.end, start+size)
			return
		}
	}
}

// faultBlock backs the 2 MiB around va at once, where the process asked for
// that and nothing is mapped yet. One fault and one entry of the TLB then
// take the place of 512.
func (m *memory) faultBlock(va, prot uint64) bool {
	start := va &^ blockMask
	wanted := false
	for _, h := range m.huge {
		wanted = wanted || h.start <= start && start+blockSize <= h.end
	}
	if !wanted || !m.space.Uniform(start, blockSize) || m.overlap(start, start+blockSize) {
		return false
	}
	entry, _ := m.walk(va, 21, true)
	if entry == nil || *entry != 0 {
		return false
	}
	pa := m.allocateBlock()
	if pa == 0 {
		return false
	}
	zeroPages(direct(pa), blockSize)
	publish(entry, uint64(pa)|toBlock(permissions(prot)))
	return true
}

// split replaces a block by a table of its pages. A frame that change has
// just released may become that table, so no CPU may still write to it.
func (m *memory) split(entry *uint64) bool {
	block := *entry
	*entry = 0
	invalidateSpace(m.asid)
	addr := m.allocate()
	if addr == 0 {
		publish(entry, block)
		return false
	}
	page := toPage(block)
	for i := range pageTable(addr) {
		pageTable(addr)[i] = page + uint64(i)*pageSize
	}
	publish(entry, uint64(addr)|tableDesc)
	return true
}

// fault resolves a permitted translation fault. Never grant access to a
// kernel address or silently upgrade a real permissions fault.
func (m *memory) fault(va, access uint64) bool {
	var prot uint64
	var src []byte
	var f *fileMapping
	if va < vm.Base {
		prot, src = m.space.LookupImage(&m.exe, va)
	} else {
		prot = m.space.Protection(va)
		f = m.mapping(va)
		if f.pastEOF(va) {
			return false
		}
	}
	if prot&access == 0 {
		return false
	}
	if va >= vm.Base && m.faultBlock(va, prot) {
		return true
	}
	entry, _ := m.leaf(va, true)
	if entry == nil {
		return false
	}
	if *entry != 0 {
		return access == vm.Write && *entry&copyOnWrite != 0 && m.privatize(va, entry, prot)
	}
	var pa uintptr
	flags := permissions(prot)
	if f != nil && f.shared != nil {
		pa = f.shared.page(va-f.base, m.limit)
		flags |= sharedPage
		if f.shared.uncached {
			flags = withoutCache(flags)
		}
	} else {
		img := m.image
		if f != nil {
			at := (va &^ pageMask) - f.base
			src = f.data[at:min(at+pageSize, uint64(len(f.data)))]
			img = f.image
		} else if m.exe.Base != 0 && va >= m.exe.Base {
			img = m.interp
		}
		if prot&vm.Write == 0 {
			pa = img.readOnlyPage(src)
		}
		if pa != 0 {
			flags |= filePage
			src = nil
		} else {
			pa = m.allocate()
		}
	}
	if pa == 0 {
		return false
	}
	if len(src) != 0 {
		copy(physicalMemory(uint64(pa), pageSize), src)
	}
	if prot&vm.Exec != 0 {
		cleanCode(direct(pa)) // the frame may have held other code
		syncGuestCode()
	}
	publish(entry, uint64(pa)|flags)
	return true
}

// resolved says that another CPU has mapped the page since this one faulted.
func (m *memory) resolved(va, access uint64) bool {
	entry, _ := m.leaf(va, false)
	return entry != nil && *entry&userAccess != 0 && permits(*entry, access)
}

// Check the complete user range before making a write or consuming data.
// Under shared access another CPU can publish a fresh page but cannot
// remove a present mapping or change its permissions.
func (m *memory) resident(addr, size uint64, write bool) bool {
	if addr >= vm.Limit || size > vm.Limit-addr {
		return false
	}
	for va := addr &^ pageMask; va < addr+size; va += pageSize {
		e, _ := m.leaf(va, false)
		if e == nil {
			return false
		}
		entry := loadLeaf(e)
		if entry&userAccess == 0 || write && !writable(entry) {
			return false
		}
	}
	return true
}

// user checks every page before the kernel touches memory on a syscall's
// behalf, including crossing an unmapped hole or a permission boundary.
func (m *memory) user(va, size, access uint64) []byte {
	if size == 0 || va >= vm.Limit || size > vm.Limit-va {
		return nil
	}
	for p := va &^ pageMask; p < va+size; p += pageSize {
		if m.physical(p, access) == 0 {
			return nil
		}
	}
	return raw(va, size)
}

// physical checks one address like user, and returns where the kernel sees
// it. Unlike the address itself, this works with any translation root.
func (m *memory) physical(va, access uint64) uintptr {
	if va >= vm.Limit {
		return 0
	}
	entry, _ := m.leaf(va, false)
	if entry == nil || *entry == 0 || access == vm.Write && *entry&copyOnWrite != 0 {
		if !m.fault(va, access) {
			return 0
		}
		entry, _ = m.leaf(va, false)
	} else if *entry&userAccess == 0 || access == vm.Write && !writable(*entry) {
		return 0
	}
	return direct(uintptr(pageAddress(*entry, va) | va&pageMask))
}

// change applies new protection to resident pages or releases their
// physical backing. Callers first validate the user address range.
func (m *memory) change(start, size, prot uint64, discard bool) bool {
	changed, shared := false, false
	ok := true
	end := start + size
	for addr := start; addr < end; {
		// Walk once per leaf table. A sparse mapping can have just
		// one resident page out of every 512 entries in each table.
		slot, next := m.walk(addr, 21, false)
		if slot == nil || *slot == 0 {
			addr = next
			continue
		}
		if isBlock(*slot) {
			if addr&blockMask != 0 || next > end {
				if ok = m.split(slot); !ok {
					break
				}
				continue
			}
			changed = true
			shared = shared || *slot&aliased != 0
			m.changeLeaf(slot, prot, discard)
		} else if isTable(*slot) {
			table := pageTable(uintptr(*slot & physMask))
			first := (addr & blockMask) / pageSize
			last := first + (min(next, end)-addr)/pageSize
			for i := first; i < last; i++ {
				if table[i] == 0 {
					continue
				}
				changed = true
				shared = shared || table[i]&aliased != 0
				m.changeLeaf(&table[i], prot, discard)
			}
		}
		addr = next
	}
	if shared {
		// A discarded page can be reused for a completely different purpose.
		// No shadow alias of it may survive until the next guest entry.
		m.shadow.clearAll()
	}
	if changed {
		invalidateSpace(m.asid)
	}
	return ok
}

func (m *memory) changeLeaf(entry *uint64, prot uint64, discard bool) {
	old := *entry
	switch {
	case discard:
		*entry = 0
		m.freeLeaf(old)
	case old&filePage != 0 && prot&vm.Write != 0:
		// Refault privately before allowing writes to a borrowed page.
		*entry = 0
	default:
		val := old&physMask | permissions(prot) | old&borrowedPages
		if old&copyOnWrite != 0 {
			// mprotect can allow a future write, never a shared one.
			val = forkPage(val)
		}
		if isBlock(old) {
			val = toBlock(val)
		}
		*entry = val
	}
}

// remap resizes a private anonymous mapping. Allocators such as musl's
// realloc allow a move if something else already follows the allocation.
func (p *process) remap(addr, oldSize, newSize, flags uint64) uint64 {
	const mayMove = 1
	if addr&pageMask != 0 || oldSize == 0 || newSize == 0 || flags&^mayMove != 0 {
		return invalid
	}
	old, size := vm.Length(oldSize), vm.Length(newSize)
	if size == 0 {
		return noMemory
	}
	if !vm.Valid(addr, old) || !p.space.Uniform(addr, old) {
		return badAddress
	}
	end := addr + old
	if p.shadow.blocks[0] != 0 || p.hyp.pinned(addr, end) {
		return noOperation
	}
	if p.overlap(addr, end) {
		f := p.mapping(addr)
		if f == nil || f.shared == nil || end > f.end || size > old {
			return noOperation
		}
	}
	if size == old {
		return addr
	}
	if size < old {
		// Allocate any tables needed for partial blocks before releasing
		// pages. Failure must leave the original range accessible.
		for _, edge := range [2]uint64{addr + size, end} {
			if edge&blockMask != 0 {
				if e, _ := p.leaf(edge, false); e != nil && isBlock(*e) && !p.split(e) {
					return noMemory
				}
			}
		}
		if err := p.vmCall(215, addr+size, old-size, 0); err != 0 {
			return err
		}
		return addr
	}
	prot := p.space.Protection(addr)
	if p.space.Gap(end, size-old) == end && p.space.Set(end, size-old, prot, false) {
		return addr
	}
	if flags&mayMove == 0 {
		return noMemory
	}
	dst := p.space.Gap(0, size)
	space := p.space
	if dst == 0 || !space.Set(addr, old, 0, true) || !space.Set(dst, size, prot, false) {
		return noMemory
	}
	// Reserve destination page tables before moving any entries. Walking
	// only resident pages preserves holes, including very large ones.
	for va := addr; va < end; {
		e, next := p.leaf(va, false)
		if e != nil && *e != 0 {
			if isBlock(*e) {
				if !p.split(e) {
					return noMemory
				}
				continue
			}
			if target, _ := p.leaf(dst+(va-addr), true); target == nil || *target != 0 {
				return noMemory
			}
		}
		va = next
	}
	// No other thread may see both translations. Physical pages stay
	// charged to the same process and the extension faults in as zeros.
	p.stopPeers()
	for va := addr; va < end; {
		e, next := p.leaf(va, false)
		if e != nil && *e != 0 {
			target, _ := p.leaf(dst+(va-addr), false)
			*target, *e = *e, 0
		}
		va = next
	}
	p.space = space
	invalidateSpace(p.asid)
	return dst
}
