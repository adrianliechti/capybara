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
)

type table [512]uint64

func pageTable(addr uintptr) *table {
	return (*table)(unsafe.Pointer(addr))
}

func sections() (text, rodata, data, end uintptr)
