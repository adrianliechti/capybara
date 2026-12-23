//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/vm"

const (
	nonGlobal  = 1 << 11
	userAccess = 1 << 6
	tableDesc  = 3
	normal     = 1<<10 | 3<<8 | 1<<2 // access flag, inner shareable, MAIR index 1
	readOnly   = 1 << 7
	pxn        = 1 << 53
	uxn        = 1 << 54
	aliased    = 1 << 55 // for software use
	noExec     = pxn | uxn
)

func enableMMU(root uintptr)
func switchAddressSpace(root uintptr)
func invalidateSpace(asid uintptr)
func invalidatePage(asid uintptr, va uint64)

// Address space 0 is the VMM. Every cached Linux address space has its own
// ASID, so its translations survive while others run. Only identical,
// privileged kernel RAM may be global.
func guestASID(slot int) uintptr { return uintptr(slot+1) << 48 }
func invalidateUser()            { invalidateSpace(0) }

func initMemory() {
	text, rodata, data, end := sections()
	if end > rootTable {
		printText("kernel overlaps translation tables\n")
		power(systemOff)
	}
	// 48-bit virtual addresses. The first 1 GiB contains MMIO and
	// the second 1 GiB contains identity-mapped kernel RAM.
	const (
		l1    = rootTable + pageSize
		io    = l1 + pageSize
		mem   = io + pageSize
		image = mem + pageSize
	)
	for addr := uintptr(rootTable); addr <= image; addr += pageSize {
		*pageTable(addr) = table{}
	}
	pageTable(rootTable)[0] = l1 | tableDesc
	pageTable(l1)[0] = io | tableDesc
	pageTable(l1)[1] = mem | tableDesc
	for _, addr := range [...]uintptr{gic, uart, virtioBase} {
		pageTable(io)[addr>>21] = uint64(addr) | 1<<10 | nonGlobal | noExec | 1
	}
	pageTable(mem)[0] = image | tableDesc
	for addr := text; addr < end; addr += pageSize {
		flags := uint64(normal | uxn | 3)
		if addr < data&^pageMask {
			flags |= readOnly
		}
		if addr >= rodata {
			flags |= pxn
		}
		pageTable(image)[(addr-ram)/pageSize] = uint64(addr) | flags
	}
	for i := 1; i < 512; i++ {
		if i != 2 { // stack guard
			pageTable(mem)[i] = uint64(ram+i<<21) | normal | noExec | 1
		}
	}
	enableMMU(rootTable)
}

func (m *memory) initDevices(l1 uintptr) {
	// ARM64 devices share the low 1 GiB with the user executable.
	io := m.allocate()
	pageTable(l1)[0] = uint64(io) | tableDesc
	*pageTable(io) = *pageTable(rootTable + 2*pageSize)
}

func isTable(entry uint64) bool  { return entry&3 == tableDesc }
func isBlock(entry uint64) bool  { return entry&3 == 1 }
func toBlock(page uint64) uint64 { return page &^ 2 }
func toPage(block uint64) uint64 { return block | 2 }
func writable(entry uint64) bool { return entry&readOnly == 0 }

func permissions(prot uint64) uint64 {
	flags := uint64(normal | nonGlobal | pxn | 3)
	if prot != 0 {
		flags |= userAccess
	}
	if prot&vm.Write == 0 {
		flags |= readOnly
	}
	if prot&vm.Exec == 0 {
		flags |= uxn
	}
	return flags
}
