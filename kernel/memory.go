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
	bootGuestKind  = bootInfo + 48 // like bootMode, but the shell comes first

	bootBusyBox = 1
	bootDebian  = 2

	elfBase  = 0x42000000 // -device loader,force-raw=on
	elfLimit = 0x54000000 // at most 288 MiB for a bundled guest
)

func switchRoot(addr uintptr)
func invalidate()
func zeroPage(addr uintptr)
func publishPage()

func ramSize() uint64 { return max(1<<30, uint64(load32(bootRAMSize))<<20) }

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
	if start < ram {
		f.Add(start, min(end, ram))
	}
	f.Add(max(start, elfBase+image), end)
}

// memory is what one process has: its address space and the frames behind it.
type memory struct {
	fileMappings
	account *application // a single physical memory allowance across fork
	exe     vm.Image
	space   vm.Space
	shadow  shadowMMU
	root    uintptr
	asid    uintptr

	programBreak uint64
	used, limit  uint64                         // bytes of physical memory
	huge         [4]struct{ start, end uint64 } // madvise(MADV_HUGEPAGE)
}

const (
	blockSize = vm.BlockSize
	blockMask = blockSize - 1
)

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
	m.shadow.release(m)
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
	for i, entry := range pageTable(addr) {
		if entry == 0 || shift == 39 && i >= 256 {
			continue
		}
		pa := uintptr(entry & physMask)
		switch {
		case shift == 12:
			m.freePage(pa)
		case isTable(entry):
			if frames.Contains(uint64(pa)) {
				m.freeTable(pa, shift-9)
			}
		case shift == 21:
			m.freeBlock(pa)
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
	for page := pa; page < pa+blockSize; page += pageSize {
		zeroPage(direct(page))
	}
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
		*entry = block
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
	if va < vm.Base {
		prot, src = m.space.LookupImage(&m.exe, va)
	} else {
		prot = m.space.Protection(va)
		src = m.source(va)
	}
	if prot&access == 0 {
		return false
	}
	if va >= vm.Base && m.faultBlock(va, prot) {
		return true
	}
	entry, _ := m.leaf(va, true)
	if entry == nil || *entry != 0 {
		return false
	}
	pa := m.allocate()
	if pa == 0 {
		return false
	}
	copy(physicalMemory(uint64(pa), pageSize), src)
	if prot&vm.Exec != 0 {
		cleanCode(direct(pa)) // the frame may have held other code
		syncGuestCode()
	}
	publish(entry, uint64(pa)|permissions(prot))
	return true
}

// resolved says that another CPU has mapped the page since this one faulted.
func (m *memory) resolved(va, access uint64) bool {
	entry, _ := m.leaf(va, false)
	return entry != nil && *entry&userAccess != 0 && permits(*entry, access)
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
	if entry == nil || *entry == 0 {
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
	for addr := start; addr < start+size; {
		entry, next := m.leaf(addr, false)
		if entry != nil && *entry != 0 {
			changed = true
			shared = shared || *entry&aliased != 0
			block := isBlock(*entry)
			if block && (addr&blockMask != 0 || next > start+size) {
				if ok = m.split(entry); !ok {
					break
				}
				continue
			}
			pa := *entry & physMask
			switch {
			case discard && block:
				*entry = 0
				m.freeBlock(uintptr(pa))
			case discard:
				*entry = 0
				m.freePage(uintptr(pa))
			case block:
				*entry = pa | toBlock(permissions(prot))
			default:
				*entry = pa | permissions(prot)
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
