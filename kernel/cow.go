//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// Only mappings descended from the same fork can share a private frame.
// Count additional owners, so a page held by one process needs no entry.
// One page of counters covers 16 MiB of physical memory. Index by physical
// page so moving or splitting a mapping cannot change who owns its data.
const (
	copyOnWrite = 1 << 58 // software bit in both kinds of user page table
	refPages    = maxBlocks * vm.BlockPages / pageSize
)

var _ [255 - maxProcesses]byte // a private frame occurs at most once per process

type forkRefs struct {
	pages [refPages]*[pageSize]byte
	used  [refPages]uint16 // number of nonzero counters on each page
}

func refIndex(pa uintptr) (uintptr, uintptr) {
	page := pa / pageSize
	return page / pageSize, page % pageSize
}

// share charges only the first reference to a frame to the family. Keep
// each process's resident byte count, including the parts still shared.
func (m *memory) shareFrame(entry uint64) bool {
	i, j := refIndex(uintptr(entry & physMask))
	r := &m.account.copies
	if r.pages[i] == nil {
		r.pages[i] = (*[pageSize]byte)(m.account.tablePage(m.limit))
		if r.pages[i] == nil {
			return false
		}
	}
	n := 1
	if isBlock(entry) {
		n = vm.BlockPages // an aligned block fits in one page of counters
	}
	counts := r.pages[i][j : j+uintptr(n)]
	for k := range counts {
		if counts[k] == 0 {
			r.used[i]++
		}
		counts[k]++
	}
	m.used += uint64(n) * pageSize
	return true
}

func (r *forkRefs) shared(at uintptr, block bool) bool {
	i, j := refIndex(at)
	if r.pages[i] == nil {
		return false
	}
	if !block {
		return r.pages[i][j] != 0
	}
	for _, count := range r.pages[i][j : j+vm.BlockPages] {
		if count != 0 {
			return true
		}
	}
	return false
}

// dropCopy removes one mapping. The remaining sole owner can still have
// a read-only PTE. It will reclaim write access on its first write.
func (m *memory) dropCopy(pa uintptr) {
	i, j := refIndex(pa)
	r := &m.account.copies
	if r.pages[i] == nil || r.pages[i][j] == 0 {
		m.freePage(pa)
		return
	}
	m.used -= pageSize
	r.pages[i][j]--
	if r.pages[i][j] == 0 {
		r.used[i]--
		if r.used[i] == 0 {
			m.account.dropTablePage(unsafe.Pointer(r.pages[i]))
			r.pages[i] = nil
		}
	}
}

func (m *memory) freeLeaf(entry uint64) {
	pa := uintptr(entry & physMask)
	switch {
	case entry&borrowedPages != 0:
		return
	case entry&copyOnWrite != 0:
		m.dropCopy(pa)
		if isBlock(entry) {
			for i := uintptr(1); i < vm.BlockPages; i++ {
				m.dropCopy(pa + i*pageSize)
			}
		}
	case isBlock(entry):
		m.freeBlock(pa)
	default:
		m.freePage(pa)
	}
}

// privatize resolves a copy-on-write entry with the mapping's *current*
// permissions. Split a shared huge mapping only on a write, and only in
// the writer. A new physical address requires breaking the translation
// and invalidating stale entries on all CPUs before publishing the copy.
func (m *memory) privatize(va uint64, entry *uint64, prot uint64) bool {
	pa := uintptr(*entry & physMask)
	flags := permissions(prot)
	if isBlock(*entry) {
		if !m.account.copies.shared(pa, true) {
			*entry = uint64(pa) | toBlock(flags)
			invalidatePage(m.asid, va)
			return true
		}
		if !m.split(entry) {
			return false
		}
		entry, _ = m.leaf(va, false)
		pa = uintptr(*entry & physMask)
	}
	if !m.account.copies.shared(pa, false) {
		*entry = uint64(pa) | flags
		invalidatePage(m.asid, va)
		return true
	}
	fresh := m.allocate()
	if fresh == 0 {
		return false
	}
	copy(physicalMemory(uint64(fresh), pageSize), physicalMemory(uint64(pa), pageSize))
	if prot&vm.Exec != 0 {
		cleanCode(direct(fresh))
		syncGuestCode()
	}
	*entry = 0
	invalidatePage(m.asid, va)
	m.dropCopy(pa)
	publish(entry, uint64(fresh)|flags)
	return true
}

// A nested translation pins a physical address even for a read-only
// guest slot. The kernel can also write a read-only vDSO via the direct
// map. Neither may retain an address still shared with a fork child.
func (m *memory) privatePhysical(va, access uint64) uintptr {
	addr := m.physical(va, access)
	if addr == 0 || access == vm.Write {
		return addr
	}
	entry, _ := m.leaf(va, false)
	if *entry&copyOnWrite == 0 {
		return addr
	}
	prot := m.space.Protection(va)
	if va < vm.Base {
		prot, _ = m.space.LookupImage(&m.exe, va)
	}
	if !m.privatize(va, entry, prot) {
		return 0
	}
	return m.physical(va, access)
}
