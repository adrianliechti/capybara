//go:build baremetal

package main

import "unsafe"

// A machine that starts through UEFI and has its devices on PCI: a PC, or a
// server in a cloud with an x86-64 or an ARM64 CPU. The others are QEMU's own
// small machines and the Raspberry Pi. The loader kernel/efi/efi.c describes
// it in the page at bootInfo.
const (
	bootPlatform   = bootInfo + 28 // 1 for such a machine, 2 for a Raspberry Pi
	bootRSDP       = bootInfo + 32
	bootTrampoline = bootInfo + 40 // where other CPUs of a PC start
	bootRegions    = bootInfo + 44
	bootRegion     = bootInfo + 64 // start and end of each
	maxRegions     = 240
	bootSMBIOS     = bootRegion + 16*maxRegions + 24 // behind the screen
)

func onPC() bool { return load32(bootPlatform) == 1 }

func bootRAM(i int) (start, end uint64) {
	r := (*[2]uint64)(unsafe.Pointer(uintptr(bootRegion + 16*i)))
	return max(r[0], 2<<20), r[1]
}

// mapRegions adds the memory to the direct map, in pages of 1 GiB.
func mapRegions(flags uint64) {
	for i := range min(int(load32(bootRegions)), maxRegions) {
		start, end := bootRAM(i)
		for gib := start >> 30; gib<<30 < end && gib < 510; gib++ {
			bootTable(directL1)[gib] = gib<<30 | flags
		}
	}
}

func addRegions() {
	for i := range min(int(load32(bootRegions)), maxRegions) {
		if start, end := bootRAM(i); start < end {
			frames.addRAM(start, end)
		}
	}
}

// Devices are mapped here on demand, wherever their registers are. This is the
// last GiB of the direct map, far above any memory.
const deviceWindow = directMap + 511<<30

var windowUsed uintptr

// mapDevice returns where the kernel sees a device's registers, or zero.
func mapDevice(addr uint64, size uintptr) uintptr { return mapMemory(addr, size, deviceBlock) }

func mapMemory(addr uint64, size uintptr, kind uint64) uintptr {
	offset := uintptr(addr & blockMask)
	count := (offset + size + blockMask) / blockSize
	if addr == 0 || windowUsed+count > 512 {
		return 0
	}
	at := windowUsed
	windowUsed += count
	for i := range count {
		bootTable(kernelIO)[at+i] = addr&^blockMask + uint64(i)*blockSize | kind
	}
	publishPage()
	return deviceWindow + at*blockSize + offset
}

// acpi has what the kernel needs from the firmware's tables.
var acpi struct {
	ecam  uintptr // PCI configuration space
	buses uint32
	cpus  int
	acpiArch
}

// acpiBytes is a table at a physical address, with its length, or nil.
func acpiBytes(addr uint64) []byte {
	if addr == 0 || addr>>30 >= 510 || bootTable(directL1)[addr>>30] == 0 {
		return nil
	}
	size := uint64(field32(physicalMemory(addr, 8), 4))
	if size < 36 || size > 16<<20 {
		return nil
	}
	return physicalMemory(addr, size)
}

func initACPI() {
	root := acpiBytes(field64(physicalMemory(uint64(load32(bootRSDP))|uint64(load32(bootRSDP+4))<<32, 36), 24))
	for at := 36; at+8 <= len(root); at += 8 {
		table := acpiBytes(field64(root, at))
		if table == nil {
			continue
		}
		if string(table[:4]) == "MCFG" {
			acpi.buses = uint32(load8(table, 55)) + 1
			acpi.ecam = mapDevice(field64(table, 44), min(uintptr(acpi.buses)<<20, 256<<20))
		} else {
			parseACPI(table)
		}
	}
	if acpi.ecam != 0 {
		scanPCI()
	}
	readFirmware()
}

func load8(b []byte, at int) byte {
	if at >= len(b) {
		return 0
	}
	return b[at]
}
