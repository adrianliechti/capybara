//go:build baremetal

package main

import "unsafe"

// A server with an ARM64 CPU that starts through UEFI, as clouds have them. Up
// to now that is QEMU's virt machine with its devices on PCI. The interrupt
// controller, the UART and the clock are in the first GiB.

const deviceBlock = device

// The direct map uses physical addresses. Split the GiB containing the
// kernel to give its text, data and stack guard the same protections here
// as at the linked addresses. The loader aligns the image to 32 MiB.
func mapServer() {
	mapRegions(normal | noExec | 1)
	l1 := bootTable(directL1)
	l1[510] = device
	l1[511] = kernelPhysical(kernelIO) | tableDesc
	base := kernelPhysical(ram)
	l1[base>>30] = kernelPhysical(kernelLow) | tableDesc
	blocks := bootTable(kernelLow)
	for i := range blocks {
		blocks[i] = base&^(1<<30-1) | uint64(i)<<21 | normal | noExec | 1
	}
	at := base >> 21 & 511
	copy(blocks[at:at+3], bootTable(kernelRAM)[:3])
}

type acpiArch struct {
	redistributors bool // the interrupt controller is a GICv3
}

func parseACPI(table []byte) {
	if string(table[:4]) != "APIC" {
		return
	}
	near := func(place *uintptr, addr uint64) {
		if addr != 0 && addr < 1<<30 { // the low device window
			*place = deviceMap + uintptr(addr)
		}
	}
	cpus := 0
	for at := 44; at+2 <= len(table); at += max(int(table[at+1]), 2) {
		switch table[at] {
		case 0xb: // a CPU
			if field32(table, at+12)&1 != 0 {
				cpus++
			}
			near(&gicCPU, field64(table, at+32))
		case 0xc:
			near(&gic, field64(table, at+8))
		case 0xe:
			near(&gicR, field64(table, at+4))
			acpi.redistributors = true
		}
	}
	acpi.cpus = max(cpus, 1)
}

func delay(us uint64) { delayMicros(us) }

func pollPS2() {}

// The interrupts of PCI devices are messages to the ITS of the interrupt
// controller, for which there is no driver.
func (v *virtioPCI) interrupt(pciDevice) bool { return false }

func (pciDevice) networkInterrupt() bool { return false }

// Keep VirtIO first when firmware presents several controllers.
func startNIC() string {
	for _, d := range pciDevices() {
		if d.isVirtIO(0x1000, 0x1041) {
			return startVirtIONIC(d)
		}
	}
	return startPCINIC()
}

var rngPCI virtioPCI

func startPCIRandom() {
	hdmi.memory = (frames.Total() + 1<<30 - 1) >> 30 // nothing tells the CPU's speed
	for _, d := range pciDevices() {
		if !d.isVirtIO(0x1005, 0x1044) || rng.openVirtIO(&rngPCI, d, 0) != "" {
			continue
		}
		if rng.configure(0, 8, false) {
			rng.ready()
			return
		}
		rng.fail()
	}
}

//go:noinline
func store8(addr uintptr, value byte) { *(*byte)(unsafe.Pointer(addr)) = value }
