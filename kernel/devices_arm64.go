//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/block"

// QEMU's virt machine has VirtIO devices, and a Raspberry Pi its own. Those of a
// server are on PCI, see server_arm64.go.

func initStorage() (block.Device, string) {
	if onPC() {
		return initPCIStorage()
	}
	if board == pi5 && chooseNVMe() {
		return &drive, ""
	}
	if onPi() {
		problem := card.init()
		if problem != "" && findUSBDisk() {
			return units[mainUnit].Device, ""
		}
		return &card, problem
	}
	return &virtioBlock, virtioBlock.init()
}

// needsDisk tells whether a USB disk of Capybara would be the main one.
func needsDisk() bool {
	if onPC() {
		return needsPCIDisk()
	}
	return onPi() && !volume.Mounted() && card.Sectors() == 0
}

// fixedDrive returns the name of a drive that is part of the machine. It has no
// sectors if it is not there.
func fixedDrive(i int) (string, block.Device) {
	switch {
	case onPC() && i == 0:
		return "nvme", &drive
	case !onPi() && !onPC() && i == 0:
		return "virtio", &virtioBlock
	case onPi() && i == 0:
		if card.base == 0 {
			card.init()
		}
		return "card", &card
	case onPi() && i == 1:
		return "nvme", &drive
	}
	return "", nil
}

func initLink() string {
	if onPi() || onPC() {
		startUSB()
		tellUSB()
	}
	if onPC() {
		return startNIC()
	}
	switch board {
	case pi4:
		return pi4NIC.init()
	case pi5:
		base, bus := rp1Windows()
		if base == 0 {
			return "RP1 does not answer. It has the USB and Ethernet ports."
		}
		startEthernetClock(base)
		resetPHY(base)
		return pi5NIC.init(base+0x100000, bus)
	}
	startVirtIO()
	return nic.init()
}

// newCard says whether this is the first start from an SD card or a drive with
// its image. The image brings the shell's files, but it cannot know the size
// of the card.
func newCard() bool { return onPC() && newPCIDisk() || onPi() && store.Blank(disk) }

// describeDrive adds how a drive runs, if there is something to say.
func describeDrive(d block.Device) {
	if d == &card {
		printText("        ")
		card.describe()
		printText("        ")
		card.details()
	}
}

func nicName() string {
	if wifiCarries() {
		return "Wi-Fi"
	}
	if onPi() {
		return "Ethernet"
	}
	if onPC() && pcNICName != "" {
		return pcNICName
	}
	return "VirtIO network"
}

func wantedCPUs() int {
	if onPC() {
		return acpi.cpus
	}
	return int(load32(bootCPUs))
}

func startRandom() {
	if onPC() {
		startPCIRandom()
		return
	}
	if !onPi() {
		rng.init(4, 0)
		return
	}
	hdmi.memory, hdmi.mhz = piRAM>>30, uint64(fullSpeed())
	bootDetail(printBoard)
	// The firmware may have started it already.
	if base := randomBase(); load32(base)&0x1fff == 0 {
		startGenerator(base)
	}
}

// startGenerator takes a million samples a second and leaves out the first
// bits, which are less random.
func startGenerator(base uintptr) {
	store32(base+0x10, 0x40000)
	store32(base+0x24, 2<<8)
	store32(base, 3<<13|0x1fff)
}

func restartGenerator(base uintptr) {
	store32(base, load32(base)&^0x1fff)
	store32(base+0x18, 0xffffffff)
	for _, reset := range [...]uintptr{8, 4} {
		store32(base+reset, 1)
	}
	for _, reset := range [...]uintptr{4, 8} {
		store32(base+reset, 0)
	}
	startGenerator(base)
}

// Both boards have Broadcom's RNG200.
func randomBase() uintptr {
	if board == pi4 {
		return directMap + 0xfe104000
	}
	return directMap + 0x107d208000
}

func randomBytes(b []byte) bool {
	if !onPi() {
		return rng.read(b)
	}
	base := randomBase()
	start, again := counter(), false
	for i := 0; i < len(b); {
		if status := load32(base + 0x18); status&(1<<31|1<<5) != 0 {
			// It found a flaw in its own output and has locked itself.
			restartGenerator(base)
		}
		if load32(base+0x0c) <= 16 || load32(base+0x24)&0xff == 0 {
			if counter()-start > frequency() {
				if again {
					return false
				}
				// QEMU's Pi 4 stops after the 32 KiB that startGenerator
				// has it count.
				restartGenerator(base)
				start, again = counter(), true
			}
			continue
		}
		start, again = counter(), false // each word may take that long
		word := load32(base + 0x20)
		for range min(4, len(b)-i) {
			b[i] = byte(word)
			word >>= 8
			i++
		}
	}
	return true
}
