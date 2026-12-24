//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/vm"

const (
	present    = 1
	writePage  = 2
	userAccess = 4
	uncached   = 1 << 4
	largePage  = 1 << 7
	aliased    = 1 << 9 // ignored by the CPU
	noExec     = 1 << 63
	tableDesc  = present | writePage | userAccess
)

const directMap = 0xffff800000000000

// Replace the reset ROM's temporary identity map. A user process has its own
// PML4 and PDPT, with shared supervisor-only kernel RAM and direct map.
func initMemory() {
	text, rodata, data, end := sections()
	if end > rootTable {
		power(systemOff) // the kernel overlaps its translation tables
	}
	for addr := uintptr(rootTable); addr < kernelEnd; addr += pageSize {
		*bootTable(addr) = table{}
	}
	bootTable(rootTable)[0] = kernelL1 | tableDesc
	bootTable(rootTable)[256] = directL1 | present | writePage
	bootTable(kernelL1)[1] = kernelRAM | present | writePage
	bootTable(kernelRAM)[0] = kernelImage | present | writePage
	for addr := text; addr < end; addr += pageSize {
		flags := uint64(present)
		if addr >= data&^pageMask {
			flags |= writePage
		}
		if addr >= rodata {
			flags |= noExec
		}
		bootTable(kernelImage)[(addr-ram)/pageSize] = uint64(addr) | flags
	}
	for i := 1; i < 512; i++ {
		if i != 2 { // stack guard
			bootTable(kernelRAM)[i] = uint64(ram+i<<21) | largePage | present | writePage | noExec
		}
	}
	if onPC() {
		mapPC()
	} else {
		mapMicroVM()
	}
	switchRoot(rootTable)
	addMemory()
}

func mapMicroVM() {
	// QEMU microvm's GED, VirtIO MMIO and interrupt controllers.
	for addr := uintptr(0xfea00000); addr < 0xff000000; addr += 2 << 20 {
		bootTable(kernelIO)[addr>>21&511] = uint64(addr) | largePage | uncached | present | writePage | noExec
	}
	// QEMU places what does not fit below 3 GiB from 4 GiB on.
	low, high := microVMRAM()
	for addr := uint64(0); addr < high; addr += 1 << 30 {
		if addr < low || addr >= 4<<30 {
			bootTable(directL1)[addr>>30] = addr | largePage | present | writePage | noExec
		}
	}
	bootTable(directL1)[1] = kernelRAM | present | writePage
	bootTable(directL1)[3] = kernelIO | present | writePage
}

func microVMRAM() (low, high uint64) {
	low = min(ramSize(), 3<<30)
	return low, 4<<30 + ramSize() - low
}

func addMemory() {
	if !onPC() {
		low, high := microVMRAM()
		frames.addRAM(2<<20, low)
		frames.addRAM(4<<30, high)
		return
	}
	for i := range min(int(load32(bootRegions)), maxRegions) {
		if start, end := bootRAM(i); start < end {
			frames.addRAM(start, end)
		}
	}
}

func initRoot(root, l1 uintptr) {
	pageTable(root)[0] = uint64(l1) | tableDesc
	pageTable(root)[256] = pageTable(rootTable)[256]
	pageTable(l1)[1] = pageTable(kernelL1)[1]
}

func isTable(entry uint64) bool  { return entry&(present|largePage) == present }
func isBlock(entry uint64) bool  { return entry&(present|largePage) == present|largePage }
func toBlock(page uint64) uint64 { return page | largePage }
func toPage(block uint64) uint64 { return block &^ largePage }
func writable(entry uint64) bool { return entry&writePage != 0 }

func permissions(prot uint64) uint64 {
	flags := uint64(present)
	if prot != 0 {
		flags |= userAccess
	}
	if prot&vm.Write != 0 {
		flags |= writePage
	}
	if prot&vm.Exec == 0 {
		flags |= noExec
	}
	return flags
}

// With PCID disabled, reloading CR3 drops all user translations. A page
// that the running application only gained needs no invalidation at all.
func processASID(slot int) uintptr    { return 0 }
func switchAddressSpace(root uintptr) { switchRoot(root) }
func invalidateSpace(asid uintptr)    { invalidate() }
func invalidatePage(asid uintptr, va uint64)
