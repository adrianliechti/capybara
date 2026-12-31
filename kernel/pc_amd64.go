//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/vm"
)

func inw(port uint16) uint16
func inl(port uint16) uint32
func outw(port uint16, value uint16)
func readMSR(register uint32) uint64
func hardwareRandom() (value uint64, ok bool)

// mapPC fills the direct map. The firmware's MTRRs keep the devices next to
// memory uncached, whatever the page tables say.
func mapPC() {
	mapRegions(largePage | allSpaces | present | writePage | noExec)
	for gib := uint64(0); gib < 4; gib++ {
		if entry := &bootTable(directL1)[gib]; *entry == 0 {
			*entry = gib<<30 | largePage | allSpaces | uncached | present | writePage | noExec
		}
	}
	bootTable(directL1)[1] = kernelRAM | present | writePage
	bootTable(directL1)[511] = kernelIO | present | writePage
}

func read16(addr uintptr) uint32 { return load32(addr&^3) >> (addr & 2 * 8) & 0xffff }

// acpiArch is what only a PC needs from the firmware's tables.
type acpiArch struct {
	apicIDs          [maxCPUs]uint32
	timer            uint16 // port of the 3.579545 MHz timer
	event, eventOn   uint16 // PM1 ports of the power button, if it has them
	control, controB uint16 // PM1 control ports
	sleep, sleepB    uint16 // their values for power off
	command          uint16 // port that turns ACPI on
	enable           byte
	resetPort        uint16
	resetValue       byte
}

const deviceBlock = largePage | allSpaces | uncached | present | writePage | noExec

func parseACPI(table []byte) {
	switch string(table[:4]) {
	case "APIC":
		parseMADT(table)
	case "FACP":
		parseFADT(table)
	}
}

func parseMADT(b []byte) {
	for at := 44; at+2 <= len(b); at += max(int(b[at+1]), 2) {
		id := uint32(load8(b, at+3))
		// Processors that are enabled, except for this one.
		if b[at] == 0 && field32(b, at+4)&1 != 0 && id != acpi.apicIDs[0] && acpi.cpus < maxCPUs {
			acpi.apicIDs[acpi.cpus] = id
			acpi.cpus++
		}
	}
}

func parseFADT(b []byte) {
	acpi.command, acpi.enable = uint16(field32(b, 48)), load8(b, 52)
	acpi.control, acpi.controB = uint16(field32(b, 64)), uint16(field32(b, 68))
	acpi.timer = uint16(field32(b, 76))
	if field32(b, 112)&(1<<4) == 0 {
		acpi.event = uint16(field32(b, 56))
		acpi.eventOn = acpi.event + uint16(load8(b, 88)/2)
	}
	if field32(b, 112)&(1<<10) != 0 && load8(b, 116) == 1 {
		acpi.resetPort, acpi.resetValue = uint16(field64(b, 120)), load8(b, 128)
	}
	code := acpiBytes(field64(b, 140))
	if code == nil {
		code = acpiBytes(uint64(field32(b, 40)))
	}
	// Name(_S5_, Package{type for PM1a, type for PM1b, ...}) without an
	// interpreter, like most small kernels.
	for i := 36; i+16 < len(code); i++ {
		if string(code[i:i+4]) != "_S5_" || code[i+4] != 0x12 {
			continue
		}
		at := i + 5
		at += int(code[at]>>6) + 2 // the package's length and count
		number := func() uint16 {
			value := load8(code, at)
			at++
			if value == 0x0a {
				value = load8(code, at)
				at++
			}
			return uint16(value & 7)
		}
		acpi.sleep = number()<<10 | 1<<13
		acpi.sleepB = number()<<10 | 1<<13
		return
	}
}

func pcPower(function uint32) {
	if function == systemOff {
		if acpi.command != 0 && inw(acpi.control)&1 == 0 {
			outb(acpi.command, acpi.enable)
			for start := counter(); inw(acpi.control)&1 == 0 && counter()-start < frequency(); {
			}
		}
		outw(acpi.control, acpi.sleep)
		if acpi.controB != 0 {
			outw(acpi.controB, acpi.sleepB)
		}
	} else {
		if acpi.resetPort != 0 {
			outb(acpi.resetPort, acpi.resetValue)
			delay(100000)
		}
		outb(0xcf9, 6)
		delay(100000)
		outb(0x64, 0xfe)
	}
	for {
	}
}

// flushData has nothing to do. The devices of a PC see its caches.
func flushData(addr, size uintptr) {}

// pollDevices serves what has no interrupt here, on CPU 0. It may bring the
// scheduler's next look forward.
func pollDevices(now uint64, deadline *uint64) {
	superviseButton()
	if onPC() {
		pollConsole(now, deadline)
		pollPCI(now, deadline)
	} else {
		pollVirtIO(now, deadline)
		updateScreen(now, deadline)
	}
}

func needsDisk() bool { return needsPCIDisk() }
func newCard() bool   { return newPCIDisk() }

func hardwareRandomBytes(b []byte) bool {
	for len(b) > 0 {
		value, ok := hardwareRandom()
		if !ok {
			return false
		}
		n := min(len(b), 8)
		for i := range n {
			b[i] = byte(value >> (8 * uint(i)))
		}
		b = b[n:]
	}
	return true
}

func describeDrive(block.Device) {}

func nicName() string {
	if onPC() {
		return pcNICName
	}
	return "VirtIO network"
}

var _ [vm.BlockSize - 1<<20]byte
