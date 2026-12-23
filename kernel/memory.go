//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

const (
	toolBase       = 0x41000000 // network utility
	bootInfo       = 0x41fff000 // QEMU loader writes five 32-bit fields here
	bootGuestSize  = bootInfo
	bootMode       = bootInfo + 4
	bootToolSize   = bootInfo + 8
	bootGICVersion = bootInfo + 12
	bootShadowMMU  = bootInfo + 16

	bootBusyBox = 1
	bootDebian  = 2

	elfBase  = 0x42000000 // -device loader,force-raw=on
	elfLimit = 0x54000000 // at most 288 MiB for a bundled guest
	poolEnd  = 0x80000000
	physMask = 0xfffff000
)

func switchRoot(addr uintptr)
func invalidate()
func zeroPage(addr uintptr)
func publishPage()

func raw(addr, size uint64) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(uintptr(addr))), size)
}

type memory struct {
	exe    vm.Image
	space  vm.Space
	shadow shadowMMU
	root   uintptr

	// Physical memory comes in blocks of 2 MiB. Pages are cut from one of
	// them at a time. Freed pages and blocks are linked through their first word.
	next, end, free    uintptr // pages
	blocks, freeBlocks uintptr
	huge               [4]struct{ start, end uint64 } // madvise(MADV_HUGEPAGE)
}

const (
	blockSize = 2 << 20
	blockMask = blockSize - 1
)

func (m *memory) allocateBlock() uintptr {
	p := m.freeBlocks
	if p != 0 {
		m.freeBlocks = uintptr(pageTable(p)[0])
	} else if p = m.blocks; p < poolEnd {
		m.blocks += blockSize
	} else {
		return 0
	}
	return p
}

func (m *memory) allocate() uintptr {
	p := m.free
	if p != 0 {
		m.free = uintptr(pageTable(p)[0])
	} else {
		if m.next == m.end {
			if m.next = m.allocateBlock(); m.next == 0 {
				m.end = 0
				return 0
			}
			m.end = m.next + blockSize
		}
		p = m.next
		m.next += pageSize
	}
	zeroPage(p)
	return p
}

func (m *memory) start(tool bool) bool {
	guestSize := uint64(load32(bootGuestSize))
	if guestSize > elfLimit-elfBase {
		return false
	}
	base, limit, size := uint64(elfBase), uint64(elfLimit), guestSize
	if tool {
		base, limit, size = toolBase, bootInfo, uint64(load32(bootToolSize))
	}
	if size == 0 || size > limit-base || !m.exe.ParseMachine(raw(base, size), elfMachine) {
		return false
	}
	m.space.Reset()
	// Preserve the full guest image while a smaller utility is running.
	m.next = (elfBase + uintptr(guestSize) + pageMask) &^ pageMask
	m.end = (m.next + blockMask) &^ blockMask
	m.blocks = m.end
	// Give the process its own top-level tables, sharing only the
	// privileged RAM and device mappings with the kernel.
	m.root = m.allocate()
	l1 := m.allocate()
	initRoot(m.root, l1)
	m.initDevices(l1)
	switchRoot(m.root)
	return true
}

func initRoot(root, l1 uintptr) {
	pageTable(root)[0] = uint64(l1) | tableDesc
	pageTable(l1)[1] = pageTable(rootTable + pageSize)[1]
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
			*entry = uint64(pa) | tableDesc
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
	if !wanted || !m.space.Uniform(start, blockSize) {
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
		zeroPage(page)
	}
	*entry = uint64(pa) | toBlock(permissions(prot))
	publishPage()
	return true
}

// split replaces a block by a table of its pages.
func (m *memory) split(entry *uint64) bool {
	addr := m.allocate()
	if addr == 0 {
		return false
	}
	block := toPage(*entry)
	for i := range pageTable(addr) {
		pageTable(addr)[i] = block + uint64(i)*pageSize
	}
	*entry = 0
	invalidateUser()
	*entry = uint64(addr) | tableDesc
	publishPage()
	return true
}

// fault resolves a permitted translation fault. Never grant access to a
// kernel address or silently upgrade a real permissions fault.
func (m *memory) fault(va, access uint64) bool {
	var prot uint64
	var src []byte
	if va < vm.Base {
		prot, src = m.exe.Lookup(va)
	} else {
		prot = m.space.Protection(va)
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
	copy(raw(uint64(pa), pageSize), src)
	*entry = uint64(pa) | permissions(prot)
	publishPage()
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
	if entry == nil || *entry == 0 {
		if !m.fault(va, access) {
			return 0
		}
		entry, _ = m.leaf(va, false)
	} else if *entry&userAccess == 0 || access == vm.Write && !writable(*entry) {
		return 0
	}
	return uintptr(pageAddress(*entry, va) | va&pageMask)
}

// change applies new protection to resident pages or releases their
// physical backing. Callers first validate the anonymous address range.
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
				pageTable(uintptr(pa))[0] = uint64(m.freeBlocks)
				m.freeBlocks = uintptr(pa)
			case discard:
				*entry = 0
				pageTable(uintptr(pa))[0] = uint64(m.free)
				m.free = uintptr(pa)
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
		invalidateUser()
	}
	return ok
}
