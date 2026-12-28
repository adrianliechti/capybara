//go:build baremetal

package main

const (
	archName    = "arm64"
	virtioSlots = 32
	virtioBase  = deviceMap + 0x0a000000
	systemOff   = 0x84000008
	systemReset = 0x84000009
)

var uart uintptr = deviceMap + 0x09000000 // a Raspberry Pi has it elsewhere

func frequency() uint64

func power(function uint32) {
	if onPi() {
		flushConsole()
		card.park()
		piPower(function)
	}
	if onPC() {
		if function == systemOff {
			parkSATA()
		}
		flushConsole()
	}
	callFirmware(uintptr(function), 0, 0, 0)
}

// resetNow is power without anything that could wait or fail.
func resetNow() {
	if onPi() {
		piPower(systemReset)
	}
	callFirmware(systemReset, 0, 0, 0)
}

func initConsole() {
	clock := uint32(24000000)
	if onPi() {
		initPiPins()
		clock = piUARTClock()
	} else if onPC() {
		initACPI()
	}
	// PL011 with 115200 8N1 and FIFOs. The divisor has six fractional bits.
	// A received byte asserts the level interrupt, at the latest after a
	// timeout of 32 bit periods.
	divisor := (clock*4 + 115200/2) / 115200
	store32(uart+0x30, 0)
	store32(uart+0x44, 0x7ff)
	store32(uart+0x24, divisor>>6)
	store32(uart+0x28, divisor&63)
	store32(uart+0x34, 0)
	store32(uart+0x2c, 3<<5|1<<4)
	store32(uart+0x30, 0x301)
	store32(uart+0x38, 1<<4|1<<6)

	// IRQs stay masked in EL1 so WFI wakes without taking an exception.
	initInterrupts()
	if onPi() {
		initDisplay()
	} else if onPC() {
		startGPU()
	}
}

// keepsScreen tells whether a display would go dark without the machine.
func keepsScreen() bool { return pixels.base != 0 || onPi() }

func serialEmpty() bool { return load32(uart+0x18)&(1<<7) != 0 }
func serialReady() bool { return load32(uart+0x18)&(1<<4) == 0 }
func serialRead() byte  { return byte(load32(uart)) }

func wallTime() uint64 {
	if onPi() {
		return piWallTime()
	}
	return uint64(load32(uart + 0x10000)) // PL031
}

// setWallTime has the machine's own clock go on from a better time.
func setWallTime(seconds uint64) {
	if onPi() {
		setPiWallTime(seconds)
	}
}

func enableNetworkIRQ(base uintptr) {
	// QEMU's virt wires MMIO slot i to interrupt 48+i.
	networkSPI = uint32(48 + (base-virtioBase)/0x200)
	enableSPI(uintptr(networkSPI))
}
