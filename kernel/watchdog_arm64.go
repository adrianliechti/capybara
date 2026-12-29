//go:build baremetal

package main

// Both boards have the BCM2835's block for power management, with a watchdog
// that resets the board. A Pi 4 also reboots with it, and the firmware of both
// finds out there why it starts. QEMU's virt has no watchdog.
const (
	pmReset  = 0x1c
	pmStatus = 0x20
	pmTimer  = 0x24

	pmPassword = 0x5a000000
	pmFired    = 1 << 5 // the bits with even numbers up to 10 are for the firmware
)

func powerBlock() uintptr {
	if board == pi4 {
		return directMap + 0xfe100000
	}
	return directMap + 0x107d200000
}

// setWatchdog has it wait for ticks of 1/65536 s, up to 20 bits of them.
func setWatchdog(ticks uint32) {
	pm := powerBlock()
	store32(pm+pmTimer, pmPassword|ticks)
	store32(pm+pmReset, pmPassword|load32(pm+pmReset)&0xffffcf|0x20)
}

func startWatchdog() bool {
	if !onPi() {
		return false
	}
	feedWatchdog()
	return true
}

func feedWatchdog() { setWatchdog(watchdogSeconds << 16) }

func stopWatchdog() {
	if onPi() {
		store32(powerBlock()+pmReset, pmPassword|0x102)
	}
}

// watchdogFired says that it caused the last reset. A reboot also uses it, so
// this alone does not tell whether something went wrong.
func watchdogFired() bool { return onPi() && load32(powerBlock()+pmStatus)&pmFired != 0 }

// keptMemory is where a record survives a reset, if the board leaves its
// memory alone. The firmware puts the file with the kernel from 512 KiB on, and
// a slot has no room for one that gets here.
func keptMemory() uintptr {
	if onPi() {
		return crashMemory
	}
	return freeTables + kernelOffset
}

func writeBack(addr, size uintptr) { flushData(addr, size) }
