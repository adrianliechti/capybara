//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/vm"

// Roomette enters and leaves a Linux application often, and a CPU without
// address space identifiers forgets all of Roomette's translations each time.
// So after a while the kernel moves what is mapped in single pages to blocks
// of 2 MiB, each of which takes one translation in place of up to 512.
const (
	collapseFirst = 1 << 10 // runs of applications before the first time
	collapseEvery = 1 << 16 // and between later ones, for memory that is new
	collapsePages = 128     // a block has to have so many pages already
	collapseSpare = 64 << 20
)

// collapse looks at all of the process's tables of single pages.
func (m *memory) collapse() {
	for va := uint64(0); va < vm.Limit; {
		entry, next := m.walk(va, 21, false)
		if entry != nil && isTable(*entry) && !m.collapseBlock(va, entry) {
			return
		}
		va = next
	}
}

// collapseBlock moves the 2 MiB at va, whose table entry has, to a block. It
// leaves alone what has several owners or protections, or few pages. It
// returns false if there is no memory for blocks.
func (m *memory) collapseBlock(va uint64, entry *uint64) bool {
	end := va + blockSize
	table := uintptr(*entry & physMask)
	if !frames.Contains(uint64(table)) {
		return true // the kernel's
	}
	resident := 0
	for _, page := range pageTable(table) {
		if page == 0 {
			continue
		}
		// An application or a virtual machine may have an alias.
		if page&(sharedPage|aliased|copyOnWrite) != 0 {
			return true
		}
		resident++
	}
	if resident < collapsePages || m.hyp.pinned(va, end) {
		return true
	}
	var prot uint64
	if va >= vm.Base {
		if !m.space.Uniform(va, blockSize) || m.overlap(va, end) {
			return true
		}
		prot = m.space.Protection(va)
	} else {
		prot, _ = m.space.LookupImage(&m.exe, va)
		for at := va; at < end; at += pageSize {
			if other, _ := m.space.LookupImage(&m.exe, at); other != prot {
				return true
			}
		}
	}
	if prot == 0 {
		return true
	}
	if m.account.charged+collapseSpare > m.limit || frames.Free() < collapseSpare {
		return false
	}
	block := m.allocateBlock()
	if block == 0 {
		return false
	}
	// From here on every other CPU that wants the memory waits for the
	// kernel's lock, and finds the block.
	old := *entry
	*entry = 0
	invalidateSpace(m.asid)
	for i, page := range pageTable(table) {
		at := va + uint64(i)*pageSize
		to := physicalMemory(uint64(block)+uint64(i)*pageSize, pageSize)
		var from []byte
		if page != 0 {
			from = physicalMemory(page&physMask, pageSize)
		} else if va < vm.Base {
			_, from = m.space.LookupImage(&m.exe, at)
		}
		clear(to[copy(to, from):])
		if prot&vm.Exec != 0 {
			cleanCode(direct(block + uintptr(i)*pageSize))
		}
	}
	publish(entry, uint64(block)|toBlock(permissions(prot)))
	if prot&vm.Exec != 0 {
		syncGuestCode()
	}
	m.freeTable(uintptr(old&physMask), 12)
	return true
}
