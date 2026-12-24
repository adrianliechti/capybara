//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/block"

// QEMU's virt machine has VirtIO devices, a Raspberry Pi its own.

func initStorage() (block.Device, string) {
	if board == pi5 && chooseNVMe() {
		return &drive, ""
	}
	if onPi() {
		return &card, card.init()
	}
	return &virtioBlock, virtioBlock.init()
}

func initLink() string {
	switch board {
	case pi4:
		if usb := startPCIe(); usb != 0 {
			usbReady = controllers[0].init(usb, xMemory, ^uintptr(directMap)+1)
		}
		printUSB()
		return pi4NIC.init()
	case pi5:
		base, bus := rp1Windows()
		if base == 0 {
			return "RP1 does not answer. Check pciex4_reset=0 in config.txt."
		}
		powerUSB(base)
		for i := range controllers {
			at := base + 0x200000 + uintptr(i)*0x100000
			hostUSB(at)
			if controllers[i].init(at, xMemory+uintptr(i)*xStride, bus-directMap) {
				usbReady = true
			}
		}
		printUSB()
		startEthernetClock(base)
		resetPHY(base)
		return pi5NIC.init(base+0x100000, bus)
	}
	return nic.init()
}

// newCard says whether this is the first start from an SD card or a drive with
// its image. The image brings the shell's files, but it cannot know the size
// of the card.
func newCard() bool { return onPi() && store.Blank(disk) }

func diskName() string {
	if usesNVMe() {
		return "NVMe"
	}
	if onPi() {
		return "SD card"
	}
	return "VirtIO block"
}

func printDisk() {
	printText(diskName())
	if onPi() && !usesNVMe() { // which leaves the card alone
		printText("  /  ")
		card.describe()
		card.details()
		return
	}
	put('\n')
}

func nicName() string {
	if onPi() {
		return "Ethernet"
	}
	return "VirtIO network"
}

func wantedCPUs() int { return int(load32(bootCPUs)) }

func startRandom() {
	if !onPi() {
		rng.init(4, 0)
		return
	}
	printText("\n")
	printBoard()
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
		word := load32(base + 0x20)
		for range min(4, len(b)-i) {
			b[i] = byte(word)
			word >>= 8
			i++
		}
	}
	return true
}
