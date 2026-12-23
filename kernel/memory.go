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
	exe        vm.Image
	space      vm.Space
	shadow     shadowMMU
	root       uintptr
	next, free uintptr
}

func (m *memory) allocate() uintptr {
	p := m.free
	if p != 0 {
		m.free = uintptr(pageTable(p)[0])
	} else {
		if m.next >= poolEnd {
			return 0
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
	m.next, m.free = (elfBase+uintptr(guestSize)+pageMask)&^pageMask, 0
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

// leaf returns a PTE and the next address to inspect. Skipping a missing
// subtree keeps munmap cheap even for multi-gigabyte sparse reservations.
func (m *memory) leaf(va uint64, create bool) (*uint64, uint64) {
	table := pageTable(m.root)
	for shift := 39; shift >= 12; shift -= 9 {
		entry := &table[va>>shift&511]
		next := (va>>shift + 1) << shift
		if shift == 12 {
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
	return nil, 0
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
		entry, _ := m.leaf(p, false)
		if entry == nil || *entry == 0 {
			if !m.fault(p, access) {
				return nil
			}
		} else if *entry&userAccess == 0 || access == vm.Write && !writable(*entry) {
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
	return uintptr(*entry&physMask | va&pageMask)
}

// change applies new protection to resident pages or releases their
// physical backing. Callers first validate the anonymous address range.
func (m *memory) change(start, size, prot uint64, discard bool) {
	shared := false
	for addr := start; addr < start+size; {
		pte, next := m.leaf(addr, false)
		if pte != nil && *pte != 0 {
			pa := *pte & physMask
			shared = shared || *pte&aliased != 0
			if discard {
				*pte = 0
				pageTable(uintptr(pa))[0] = uint64(m.free)
				m.free = uintptr(pa)
			} else {
				*pte = pa | permissions(prot)
			}
		}
		addr = next
	}
	if shared {
		// A discarded page can be reused for a completely different purpose.
		// No shadow alias of it may survive until the next guest entry.
		m.shadow.clearAll()
	}
	invalidate()
}
