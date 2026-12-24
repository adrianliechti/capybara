//go:build baremetal

package main

// QEMU's q35 has the watchdog (TCO) of Intel's ICH9, as had the chipsets up to
// the ninth series. Later ones have it elsewhere, and QEMU's microvm has none.
const (
	tcoReload  = 0x00
	tcoStatus1 = 0x04
	tcoStatus2 = 0x06
	tcoControl = 0x08
	tcoTimer   = 0x12

	tcoHalt = 1 << 11
)

var tco uint16 // its ports, or zero

func writeBack(addr, size uintptr)

func keptMemory() uintptr { return freeTables }

// watchdogFired also looks for the watchdog, whose second timeout resets the
// machine. That stays in its status.
func watchdogFired() bool {
	if !onPC() {
		return false
	}
	bridge := pciFind(0, 0, 0x060100)
	if bridge == 0 || bridge.read(0)&0xffff != 0x8086 {
		return false
	}
	// The ports for power management are where ACPI says that they are only
	// in chipsets of this kind.
	base, registers := bridge.read(0x40)&0xff80, bridge.read(0xf0)
	if acpi.control == 0 || base+4 != uint32(acpi.control) || registers&1 == 0 {
		return false
	}
	// The firmware can have forbidden the reset for good.
	status := mapDevice(uint64(registers&^0x3fff)+0x3410, 4)
	if status == 0 {
		return false
	}
	store32(status, load32(status)&^(1<<5))
	if load32(status)&(1<<5) != 0 {
		return false
	}
	tco = uint16(base) + 0x60
	fired := inw(tco+tcoStatus2)&2 != 0
	outw(tco+tcoStatus2, 2) // clears it
	return fired
}

func startWatchdog() bool {
	if tco == 0 {
		return false
	}
	// It counts 0.6 s, twice.
	outw(tco+tcoTimer, inw(tco+tcoTimer)&^0x3ff|watchdogSeconds*10/12)
	feedWatchdog()
	outw(tco+tcoControl, inw(tco+tcoControl)&^tcoHalt)
	return true
}

func feedWatchdog() {
	outw(tco+tcoReload, 1)
	outw(tco+tcoStatus1, 1<<3) // the first timeout, if there was one
}

func stopWatchdog() {
	if tco != 0 {
		outw(tco+tcoControl, inw(tco+tcoControl)|tcoHalt)
	}
}
