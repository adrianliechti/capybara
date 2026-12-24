//go:build baremetal && arm64 && !qemuvirt && !qemugem

package main

// The BCM2712 has PCIe controllers for the connector of the Raspberry Pi 5 and
// for RP1. Both start in the same way, with addresses that Linux assigns too.
const (
	linkState   = 0x4068
	linkIndex   = 0x9000
	linkConfig  = 0x8000 // of the device that the index selects
	linkResets  = ioBase + 0x1001504330
	linkRAM     = 0x1000000000 // where devices see RAM
	calibration = ioBase + 0x1000119500
)

func change(at uintptr, clear, set uint32) { write(at, read(at)&^clear|set) }

// calibrateLinks measures the resistors that all controllers share, so none of
// them may be in use. The firmware does it only for a link that it starts.
func calibrateLinks() {
	change(calibration, 0, 1)
	waitBits(calibration+8, 1, 1, 1000)
	change(calibration, 1, 0)
}

// linkPHY writes to a register of the PHY.
func linkPHY(base uintptr, reg, value uint32) bool {
	write(base+0x1100, reg)
	read(base + 0x1100)
	write(base+0x1104, 1<<31|value)
	return waitBits(base+0x1104, 1<<31, 0, 1000)
}

// startLink brings up a controller from whatever state the firmware left it in.
// The CPUs reach the first 4 GiB of its memory at the given address. The
// registers are only there while the controller is not in reset.
func startLink(base uintptr, line uint32, cpu uint64) bool {
	write(linkResets, line)
	delayUS(200)
	write(linkResets+4, line)
	delayUS(200)
	change(base+0x4064, 1<<2, 0)  // the device stays in its reset
	change(base+0x4304, 1<<27, 0) // power for the lanes
	delayUS(200)
	change(base+0x4008, 3<<20, 2<<20|1<<13|1<<12|1<<10|1<<7)
	// RAM for the device. The second window would be for its interrupts.
	write(base+0x402c, linkRAM&0xffffffff|21) // 64 GiB
	write(base+0x4030, linkRAM>>32)
	write(base+0x40ac, 1)
	write(base+0x40b0, 0)
	write(base+0x4034, 0)
	write(base+0x4038, 0)
	if read(base+linkState)>>7&1 == 0 {
		return false // it cannot be the host
	}
	change(base+0x043c, 0xffffff, 0x060400) // class of a bridge
	// The device's registers for the CPUs, in MiB.
	first := uint32(cpu >> 20)
	last := first + 4<<10 - 1
	write(base+0x400c, 0)
	write(base+0x4010, 0)
	write(base+0x4070, last&0xfff<<20|first&0xfff<<4)
	write(base+0x4080, first>>12)
	write(base+0x4084, last>>12)
	change(base+0x0188, 0xc, 0) // little endian

	// The reference clock has 54 MHz, unlike the PHY expects.
	if !linkPHY(base, 0x1f, 0x1600) {
		return false
	}
	for _, setting := range [...][2]uint32{
		{0x16, 0x50b9}, {0x17, 0xbda1}, {0x18, 0x0094}, {0x19, 0x97b4}, {0x1b, 0x5030}, {0x1c, 0x5030}, {0x1e, 0x0007},
	} {
		if !linkPHY(base, setting[0], setting[1]) {
			return false
		}
	}
	delayUS(200)
	change(base+0x184c, 0xff, 0x12)
	// A device that does not answer reads as ones instead of an exception.
	// It gets 240 ms, and the bus behind the CPUs waits a little longer.
	change(base+0x40a4, 0, 1<<19|1<<13)
	write(base+0x4170, 0xffffffff)
	write(base+0x40a8, 0xb2d0000)
	write(base+0x405c, 0xaba0000)
	// Priorities of the device's requests do not work in every revision.
	// Without the second fix, fewer of them at once help.
	change(base+0x416c, 1<<7, 1<<13|1<<12|1<<11)
	if read(base+0x416c)>>12&1 == 0 {
		change(base+0x416c, 0x3f, 15)
	}
	change(base+0x40a0, 1<<5, 0)

	change(base+0x04dc, 0xf, 2) // second generation
	change(base+0x00dc, 0xffff000f, 2)
	change(base+0x4304, 1<<21|1<<20|1<<16|1<<1, 0)
	change(base+0x4064, 0, 1<<2) // the end of its reset
	start := read(timer)
	if !waitBits(base+linkState, 0x30, 0x30, 200000) {
		return false
	}
	// A device may take 100 ms before the first request.
	if passed := read(timer) - start; passed < 100000 {
		delayUS(100000 - passed)
	}
	change(base+0x4304, 0, 1<<20|1<<16) // a clock that does not stop
	return true
}
