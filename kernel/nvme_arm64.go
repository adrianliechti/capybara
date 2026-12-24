//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/block"

// The PCIe connector of the Raspberry Pi 5: controller 1 of the BCM2712, with
// one lane of the second generation. The addresses are those that Linux
// assigns. Only an NVMe drive right behind the connector is supported.
const (
	slotBase   = directMap + 0x1000110000
	slotConfig = slotBase + 0x8000 // of the device that the index selects
	slotIndex  = slotBase + 0x9000
	slotState  = slotBase + 0x4068
	slotReset  = directMap + 0x1001504330 // set, then clear
	slotLine   = 1 << 11

	// The CPUs reach the first 4 GiB of PCIe's memory at slotCPU. The GiB for
	// the drive's registers is in the direct map. The drive sees RAM at
	// slotRAM.
	slotCPU       = 0x1b00000000
	slotRegisters = 0x80000000
	slotSize      = 1 << 30
	slotRAM       = 0x1000000000
)

func slotChange(at uintptr, clear, set uint32) {
	store32(slotBase+at, load32(slotBase+at)&^clear|set)
}

// slotPHY writes to a register of the PHY.
func slotPHY(reg, value uint32) bool {
	store32(slotBase+0x1100, reg)
	load32(slotBase + 0x1100)
	store32(slotBase+0x1104, 1<<31|value)
	for start := counter(); load32(slotBase+0x1104)>>31 != 0; {
		if counter()-start > frequency()/1000 {
			return false
		}
	}
	return true
}

// startSlot brings up the connector from whatever state the firmware left it
// in. The registers of the controller are only there while it is not in reset.
//
// Linux first calibrates the resistors that all three controllers share. The
// firmware has done this for the link to RP1, which another run might disturb.
func startSlot() bool {
	store32(slotReset, slotLine)
	delayMicros(200)
	store32(slotReset+4, slotLine)
	delayMicros(200)
	slotChange(0x4064, 1<<2, 0)  // the device stays in its reset
	slotChange(0x4304, 1<<27, 0) // power for the lane
	delayMicros(200)
	slotChange(0x4008, 3<<20, 2<<20|1<<13|1<<12|1<<10|1<<7)
	// RAM for the drive. The second window would be for its interrupts.
	store32(slotBase+0x402c, slotRAM&0xffffffff|21) // 64 GiB
	store32(slotBase+0x4030, slotRAM>>32)
	store32(slotBase+0x40ac, 1)
	store32(slotBase+0x40b0, 0)
	store32(slotBase+0x4034, 0)
	store32(slotBase+0x4038, 0)
	if load32(slotState)>>7&1 == 0 {
		return false // it cannot be the host
	}
	slotChange(0x043c, 0xffffff, 0x060400) // class of a bridge
	// The drive's registers for the CPUs, in MiB.
	const first, last = slotCPU >> 20, slotCPU>>20 + 4<<10 - 1
	store32(slotBase+0x400c, 0)
	store32(slotBase+0x4010, 0)
	store32(slotBase+0x4070, last&0xfff<<20|first&0xfff<<4)
	store32(slotBase+0x4080, first>>12)
	store32(slotBase+0x4084, last>>12)
	slotChange(0x0188, 0xc, 0) // little endian

	// The reference clock has 54 MHz, unlike the PHY expects.
	if !slotPHY(0x1f, 0x1600) {
		return false
	}
	for _, setting := range [...][2]uint32{
		{0x16, 0x50b9}, {0x17, 0xbda1}, {0x18, 0x0094}, {0x19, 0x97b4}, {0x1b, 0x5030}, {0x1c, 0x5030}, {0x1e, 0x0007},
	} {
		if !slotPHY(setting[0], setting[1]) {
			return false
		}
	}
	delayMicros(200)
	slotChange(0x184c, 0xff, 0x12)
	// A device that does not answer reads as ones instead of an exception.
	// It gets 240 ms, and the bus behind the CPUs waits a little longer.
	slotChange(0x40a4, 0, 1<<19|1<<13)
	store32(slotBase+0x4170, 0xffffffff)
	store32(slotBase+0x40a8, 0xb2d0000)
	store32(slotBase+0x405c, 0xaba0000)
	// Priorities of the drive's requests do not work in every revision.
	// Without the second fix, fewer of them at once help.
	slotChange(0x416c, 1<<7, 1<<13|1<<12|1<<11)
	if load32(slotBase+0x416c)>>12&1 == 0 {
		slotChange(0x416c, 0x3f, 15)
	}
	slotChange(0x40a0, 1<<5, 0)

	slotChange(0x04dc, 0xf, 2) // second generation
	slotChange(0x00dc, 0xffff000f, 2)
	slotChange(0x4304, 1<<21|1<<20|1<<16|1<<1, 0)
	slotChange(0x4064, 0, 1<<2) // the end of its reset
	start := counter()
	for load32(slotState)&0x30 != 0x30 {
		if counter()-start > frequency()/5 {
			return false
		}
	}
	// A device may take 100 ms before the first request.
	for counter()-start < frequency()/10 {
	}
	slotChange(0x4304, 0, 1<<20|1<<16) // a clock that does not stop
	return true
}

// startNVMe looks for a drive on a Pi 5.
func startNVMe() string {
	if !startSlot() {
		return "nothing connected"
	}
	store32(slotBase+0x18, 0x010100) // bus 1 is behind the bridge
	store32(slotBase+0x20, (slotRegisters+slotSize-1)>>16&0xfff0<<16|slotRegisters>>16)
	slotChange(0x04, 0xffff0000, 6)
	store32(slotIndex, 1<<20)
	barrier()
	// It may ask for more time, up to a second.
	for start := counter(); ; delayMicros(10000) {
		if id := load32(slotConfig); id != 0 && id&0xffff != 0xffff && id&0xffff != 1 {
			break
		}
		if counter()-start > frequency() {
			return "the device does not answer"
		}
	}
	if load32(slotConfig+8)>>8 != nvmeClass {
		return "the device is no NVMe drive"
	}
	store32(slotConfig+0x10, slotRegisters)
	store32(slotConfig+0x14, 0)
	store32(slotConfig+4, 1<<10|6) // memory and bus master, no interrupt
	barrier()
	return drive.init(directMap+slotCPU+slotRegisters, slotRAM)
}

// nvmeInUse tells whether Capybara's disk is the drive.
var nvmeInUse bool

func usesNVMe() bool { return nvmeInUse }

// chooseNVMe takes a drive instead of the SD card if it is Capybara's. Any
// other stays as it is.
func chooseNVMe() bool {
	printText("PCIe  /  ")
	flushConsole() // the last words if the controller hangs the machine
	msg := startNVMe()
	if msg == "" {
		msg = drive.find()
	}
	if nvmeInUse = msg == ""; nvmeInUse {
		msg = "NVMe drive"
	}
	printText(msg)
	put('\n')
	return nvmeInUse
}

// find looks for Capybara's disk, which is all of the drive or, if it has the
// image of an SD card, the partition behind the boot files.
func (d *nvmeDrive) find() string {
	var sector [block.SectorSize]byte
	if !d.Read(0, sector[:]) {
		d.sectors = 0 // nobody should format it now
		return "NVMe I/O failed"
	}
	if volume.Found(d) {
		return ""
	}
	first := block.CardStart(sector[:])
	if first == 0 || first >= d.sectors {
		return "the NVMe drive is not Capybara's and stays as it is, see nvme"
	}
	d.first, d.sectors = first, d.sectors-first
	return ""
}
