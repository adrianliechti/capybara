//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/bootlayout"
)

// The kernel ELF is followed by the translation tables, an unmapped
// guard region and the kernel stack.
const (
	ram      = 0x40000000
	pageSize = 4096
	pageMask = pageSize - 1

	// The CPU's page tables hold 48-bit physical addresses.
	physMask = 1<<48 - pageSize
)

type table [512]uint64

// The kernel and its boot files have fixed linked addresses from ram on.
// Only the ARM64 UEFI loader can place them elsewhere in physical memory.
func kernelPhysical(addr uintptr) uint64 { return uint64(addr + kernelOffset) }

// Every address space maps physical RAM at directMap, for the kernel only.
func direct(addr uintptr) uintptr { return directMap + addr }

func pageTable(addr uintptr) *table {
	return (*table)(unsafe.Pointer(direct(addr)))
}

// physicalMemory is the kernel's view of RAM at a physical address.
func physicalMemory(addr, size uint64) []byte {
	return raw(uint64(direct(uintptr(addr))), size)
}

// raw is memory at an address of the active address space.
func raw(addr, size uint64) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(uintptr(addr))), size)
}

// bootTable uses a table's linked address, even before the direct map exists.
func bootTable(addr uintptr) *table {
	return (*table)(unsafe.Pointer(addr))
}

// Tables of the kernel itself, from rootTable on.
const (
	rootTable   = bootlayout.KernelLimit
	kernelTail  = rootTable + 9*pageSize
	kernelEnd   = kernelTail + pageSize
	kernelL1    = rootTable + 1*pageSize
	kernelIO    = rootTable + 2*pageSize
	kernelRAM   = rootTable + 3*pageSize // the GiB with the kernel
	kernelImage = rootTable + 4*pageSize // its first 2 MiB
	directRoot  = rootTable + 5*pageSize
	directL1    = rootTable + 6*pageSize
	kernelLow   = rootTable + 7*pageSize // ARM64 server or Raspberry Pi
	kernelHigh  = rootTable + 8*pageSize

	// Use the space after the boot tables for the serial transmit buffer.
	// The crash record starts 3 MiB into RAM, beyond the loaded image.
	// A Raspberry Pi has its own place for that.
	freeTables = ram + 3<<20
)

var _ [freeTables - kernelEnd - serialSize]byte

func sections() (text, rodata, data, end uintptr)
