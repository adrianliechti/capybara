//go:build baremetal

package main

// The PCIe connector of the Raspberry Pi 5: controller 1 of the BCM2712, with
// one lane of the second generation. The addresses are those that Linux
// assigns. Only an NVMe drive right behind the connector is supported.
const (
	slotBase   = directMap + 0x1000110000
	slotConfig = slotBase + linkConfig
	slotLine   = 1 << 11

	// The CPUs reach the first 4 GiB of PCIe's memory at slotCPU. The GiB for
	// the drive's registers is in the direct map.
	slotCPU       = 0x1b00000000
	slotRegisters = 0x80000000
	slotSize      = 1 << 30
)

// startNVMe looks for a drive on a Pi 5.
func startNVMe() string {
	if !startLink(slotBase, slotLine, slotCPU) {
		return "nothing connected"
	}
	store32(slotBase+0x18, 0x010100) // bus 1 is behind the bridge
	store32(slotBase+0x20, (slotRegisters+slotSize-1)>>16&0xfff0<<16|slotRegisters>>16)
	change(slotBase+0x04, 0xffff0000, 6)
	store32(slotBase+linkIndex, 1<<20)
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
	return drive.init(directMap+slotCPU+slotRegisters, linkRAM)
}

// nvmeInUse tells whether Capybara's disk is the drive.
var nvmeInUse bool

func usesNVMe() bool { return nvmeInUse }

// chooseNVMe takes a drive instead of the SD card if it is Capybara's. Any
// other stays as it is.
func chooseNVMe() bool {
	const heading = "PCIe  /  "
	bootDetail(func() { printText(heading) })
	flushConsole() // the last words if the controller hangs the machine
	rp1Windows()   // may calibrate, which the drive does not survive
	msg := startNVMe()
	if msg == "" {
		msg = drive.find()
	}
	if nvmeInUse = msg == ""; nvmeInUse {
		msg = "NVMe drive"
	}
	detail := func() {
		printText(msg)
		put('\n')
	}
	if nvmeInUse || msg == "nothing connected" {
		bootDetail(detail)
	} else {
		// A warning needs the heading that the serial line got earlier.
		if hasHostShell() {
			for i := range len(heading) {
				showText(heading[i])
			}
		}
		detail()
	}
	return nvmeInUse
}
