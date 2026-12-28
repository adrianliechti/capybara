//go:build baremetal

package main

import "unsafe"

// A server with an ARM64 CPU that starts through UEFI, as clouds have them. Up
// to now that is QEMU's virt machine with its devices on PCI: the interrupt
// controller, the UART and the clock are in the first GiB, and memory follows.

const deviceBlock = device

type acpiArch struct {
	redistributors bool // the interrupt controller is a GICv3
}

func parseACPI(table []byte) {
	if string(table[:4]) != "APIC" {
		return
	}
	near := func(place *uintptr, addr uint64) {
		if addr != 0 && addr < 1<<30 { // the part of the direct map for devices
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

func startNIC() string {
	for _, d := range pciDevices() {
		if d.isVirtIO(0x1000, 0x1041) {
			return startVirtIONIC(d)
		}
	}
	return "no supported network controller"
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
