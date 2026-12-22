//go:build baremetal

package main

import "unsafe"

// The first 2 MiB of RAM hold the ELF, followed by the translation
// tables, an unmapped guard region, and the kernel stack.
const (
	ram       = 0x40000000
	rootTable = ram + 2<<20
	pageSize  = 4096
	pageMask  = pageSize - 1
	tableDesc = 3
	normal    = 1<<10 | 3<<8 | 1<<2 // access flag, inner shareable, MAIR index 1
	readOnly  = 1 << 7
	pxn       = 1 << 53
	uxn       = 1 << 54
	noExec    = pxn | uxn
)

type table [512]uint64

func pageTable(addr uintptr) *table {
	return (*table)(unsafe.Pointer(addr))
}

func sections() (text, rodata, data, end uintptr)
func enableMMU(root uintptr)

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
		pageTable(io)[addr>>21] = uint64(addr) | 1<<10 | noExec | 1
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
