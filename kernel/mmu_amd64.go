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

// Replace the reset ROM's temporary identity map. A user process has
// its own PML4 and PDPT, with shared supervisor-only RAM and device PDs.
func initMemory() {
	text, rodata, data, end := sections()
	if end > rootTable {
		printText("kernel overlaps translation tables\n")
		power(systemOff)
	}
	const (
		l1    = rootTable + pageSize
		io    = l1 + pageSize
		mem   = io + pageSize
		image = mem + pageSize
	)
	for addr := uintptr(rootTable); addr <= image; addr += pageSize {
		zeroPage(addr)
	}
	pageTable(rootTable)[0] = l1 | tableDesc
	pageTable(l1)[1] = mem | present | writePage
	pageTable(l1)[3] = io | present | writePage
	// QEMU microvm's GED, VirtIO MMIO and interrupt controllers.
	for addr := uintptr(0xfea00000); addr < 0xff000000; addr += 2 << 20 {
		pageTable(io)[addr>>21&511] = uint64(addr) | largePage | uncached | present | writePage | noExec
	}
	pageTable(mem)[0] = image | present | writePage
	for addr := text; addr < end; addr += pageSize {
		flags := uint64(present)
		if addr >= data&^pageMask {
			flags |= writePage
		}
		if addr >= rodata {
			flags |= noExec
		}
		pageTable(image)[(addr-ram)/pageSize] = uint64(addr) | flags
	}
	for i := 1; i < 512; i++ {
		if i != 2 { // stack guard
			pageTable(mem)[i] = uint64(ram+i<<21) | largePage | present | writePage | noExec
		}
	}
	switchRoot(rootTable)
	initInterrupts()
}

func (*memory) initDevices(l1 uintptr) {
	pageTable(l1)[3] = pageTable(rootTable + pageSize)[3]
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
func guestASID(slot int) uintptr      { return 0 }
func switchAddressSpace(root uintptr) { switchRoot(root) }
func invalidateSpace(asid uintptr)    {}
func invalidateUser()                 { invalidate() }
func invalidatePage(asid uintptr, va uint64)
