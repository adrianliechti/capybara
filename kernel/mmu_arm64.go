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
	sharedPage = 1 << 56 // owned by sharedMemory
	filePage   = 1 << 57 // read-only page of a file snapshot
	noExec     = pxn | uxn
)

func enableMMU(root, direct uintptr)
func switchAddressSpace(root uintptr)
func invalidateSpace(asid uintptr)
func invalidatePage(asid uintptr, va uint64)

// Every process has an address space identifier, and one for each Linux
// address space that its shadow MMU caches, so that translations survive
// while others run. The kernel itself uses 0. Only identical, privileged
// kernel RAM may be global. All CPUs have at least 8-bit identifiers.
func processASID(slot int) uintptr { return uintptr(1+slot*(1+shadowSpaces)) << 48 }

var _ [255 - maxProcesses*(1+shadowSpaces)]byte

const (
	directMap = 0xffff000000000000 // through TTBR1
	deviceMap = directMap
	device    = 1<<10 | noExec | 1
)

func initMemory() {
	findBoard()
	text, rodata, data, end := sections()
	if end > rootTable {
		power(systemOff) // the kernel overlaps its translation tables
	}
	for addr := uintptr(rootTable); addr < kernelEnd; addr += pageSize {
		*bootTable(addr) = table{}
	}
	// The second 1 GiB contains identity-mapped kernel RAM.
	bootTable(rootTable)[0] = kernelL1 | tableDesc
	bootTable(kernelL1)[1] = kernelRAM | tableDesc
	bootTable(kernelRAM)[0] = kernelImage | tableDesc
	bootTable(kernelRAM)[1] = kernelTail | tableDesc
	// Preserve the page permissions across the 2 MiB boundary. The
	// translation tables, serial buffer and crash record follow the ELF.
	for addr := text; addr < ram+4<<20; addr += pageSize {
		flags := uint64(normal | uxn | 3)
		if addr < data&^pageMask {
			flags |= readOnly
		}
		if addr >= rodata {
			flags |= pxn
		}
		table := uintptr(kernelImage)
		if addr >= ram+2<<20 {
			table = kernelTail
		}
		bootTable(table)[addr/pageSize&511] = uint64(addr) | flags
	}
	for i := 3; i < 512; i++ { // entry 2 is the stack guard
		bootTable(kernelRAM)[i] = uint64(ram+i<<21) | normal | noExec | 1
	}
	bootTable(directRoot)[0] = directL1 | tableDesc
	if onPi() {
		mapPi()
		enableMMU(rootTable, directRoot)
		unpackPrograms()
		addPiRAM()
		return
	}
	bootTable(directL1)[0] = device
	if onPC() {
		mapRegions(normal | noExec | 1)
		bootTable(directL1)[511] = kernelIO | tableDesc
	}
	bootTable(directL1)[1] = kernelRAM | tableDesc
	for addr := uint64(ram + 1<<30); !onPC() && addr < ram+ramSize(); addr += 1 << 30 {
		bootTable(directL1)[addr>>30] = addr | normal | noExec | 1
	}
	enableMMU(rootTable, directRoot)
	unpackPrograms()
	if onPC() {
		addRegions()
		return
	}
	frames.addRAM(ram, ram+ramSize())
}

func initRoot(root, l1 uintptr) {
	pageTable(root)[0] = uint64(l1) | tableDesc
	pageTable(l1)[1] = pageTable(kernelL1)[1]
}

func isTable(entry uint64) bool  { return entry&3 == tableDesc }
func isBlock(entry uint64) bool  { return entry&3 == 1 }
func toBlock(page uint64) uint64 { return page &^ 2 }
func toPage(block uint64) uint64 { return block | 2 }
func writable(entry uint64) bool { return entry&readOnly == 0 }
func permits(entry, access uint64) bool {
	return (access != vm.Write || writable(entry)) && (access != vm.Exec || entry&uxn == 0)
}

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
