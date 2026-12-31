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

// A process and each cached Linux address space of a shadow MMU have
// separate identifiers, so that translations survive
// while others run. The kernel itself uses 0. Only identical, privileged
// kernel RAM may be global. All CPUs have at least 8-bit identifiers.
func processASID(slot int) uintptr { return uintptr(1+slot) << 48 }

var _ [255 - maxProcesses - shadowBanks*shadowSpaces]byte

const (
	directMap = 0xffff000000000000  // through TTBR1
	deviceMap = directMap + 510<<30 // the low devices, even if there is RAM below 1 GiB
	device    = 1<<10 | noExec | 1
)

var kernelOffset uintptr // physical minus linked address, from kernelWindow

func initMemory() {
	findBoard()
	text, rodata, data, end := sections()
	if end > rootTable {
		power(systemOff) // the kernel overlaps its translation tables
	}
	for addr := uintptr(rootTable); addr < kernelEnd; addr += pageSize {
		*bootTable(addr) = table{}
	}
	// The kernel always runs in the second virtual GiB.
	bootTable(rootTable)[0] = kernelPhysical(kernelL1) | tableDesc
	bootTable(kernelL1)[1] = kernelPhysical(kernelRAM) | tableDesc
	bootTable(kernelRAM)[0] = kernelPhysical(kernelImage) | tableDesc
	bootTable(kernelRAM)[1] = kernelPhysical(kernelTail) | tableDesc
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
		bootTable(table)[addr/pageSize&511] = kernelPhysical(addr) | flags
	}
	blocks := 512
	if onPC() {
		blocks = (elfBase - ram) / blockSize // boot files beyond this use the direct map
	}
	for i := 3; i < blocks; i++ { // entry 2 is the stack guard
		bootTable(kernelRAM)[i] = kernelPhysical(ram+uintptr(i)<<21) | normal | noExec | 1
	}
	bootTable(directRoot)[0] = kernelPhysical(directL1) | tableDesc
	programEnd := uint64(elfLimit)
	switch {
	case onPi():
		mapPi()
	case onPC():
		mapServer()
	default:
		bootTable(directL1)[510] = device
		bootTable(directL1)[1] = kernelRAM | tableDesc
		programEnd = ram + ramSize()
		for addr := uint64(ram + 1<<30); addr < programEnd; addr += 1 << 30 {
			bootTable(directL1)[addr>>30] = addr | normal | noExec | 1
		}
	}
	enableMMU(rootTable+kernelOffset, directRoot+kernelOffset)
	unpackPrograms(programEnd)
	switch {
	case onPi():
		addPiRAM()
	case onPC():
		addRegions()
	default:
		frames.addRAM(ram, programEnd)
	}
}

func initRoot(root, l1 uintptr) {
	pageTable(root)[0] = uint64(l1) | tableDesc
	pageTable(l1)[1] = bootTable(kernelL1)[1]
}

func isTable(entry uint64) bool    { return entry&3 == tableDesc }
func isBlock(entry uint64) bool    { return entry&3 == 1 }
func toBlock(page uint64) uint64   { return page &^ 2 }
func toPage(block uint64) uint64   { return block | 2 }
func forkPage(entry uint64) uint64 { return entry | readOnly | copyOnWrite }
func writable(entry uint64) bool   { return entry&readOnly == 0 }

// withoutCache is for pages that a device shares, see uncached.
func withoutCache(page uint64) uint64 { return page&^(3<<8|7<<2) | 2<<8 | 2<<2 }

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
