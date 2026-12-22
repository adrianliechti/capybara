//go:build baremetal

package main

import "unsafe"

func enableMMU(root uintptr)

// With translation off, AArch64 treats data as device memory and faults on
// unaligned accesses such as comparisons in the shell. Identity map low RAM
// as normal memory and keep peripheral accesses ordered and execute-never.
func mapMemory() {
	const (
		root   = ramBase + 0x01000000 // just above the stack
		low    = root + 4096
		ram    = 1 | 1<<2 | 3<<8 | 1<<10
		device = 1 | 1<<10 | 1<<53 | 1<<54
	)
	l1 := (*[512]uint64)(unsafe.Pointer(uintptr(root)))
	l2 := (*[512]uint64)(unsafe.Pointer(uintptr(low)))
	for i := range l1 {
		l1[i] = 0
		l2[i] = ramBase | uint64(i)<<21 | ram
	}
	l1[ramBase>>30] = low | 3
	if ramBase != 0 {
		// QEMU virt UART, PCI MMIO and ECAM below RAM.
		l1[0] = device
	} else if uart >= 1<<30 {
		// The BCM2712 peripheral window is in its own 1 GiB block.
		const index = uart >> 30
		l1[index] = index<<30 | device
		// PCIe root complex and the firmware's RP1 peripheral window.
		l1[0x40] = 0x1000000000 | device
		for i := 0x70; i < 0x80; i++ {
			l1[i] = uint64(i)<<30 | device
		}
	} else {
		// The raspi3b test machine puts MMIO in the top 16 MiB of low RAM.
		for i := 0x3f000000 >> 21; i < len(l2); i++ {
			l2[i] = uint64(i)<<21 | device
		}
	}
	enableMMU(root)
}
