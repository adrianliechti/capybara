//go:build baremetal

package main

// The USB controllers of a PC are on PCI, and the firmware uses them for its
// own keyboard.
const (
	xControllers = 8
	usbMemory    = 2 * blockSize // for each, see the driver
	usbPads      = (blockSize - 0x60000) / 4096
)

func startControllers() bool {
	some, count := false, 0
	giveIntelPorts()
	for _, d := range pciDevices() {
		if d.class() != pciXHCI || count == len(controllers) {
			continue
		}
		base := d.open(64 << 10)
		memory := frames.Run(usbMemory / blockSize)
		if base == 0 || memory == 0 {
			printText("no memory for a USB controller\n")
			continue
		}
		takeUSB(base)
		x := &controllers[count]
		count++
		at := direct(uintptr(memory))
		x.bulk, x.pads = at+blockSize, usbPads
		if x.init(base, at, ^uintptr(directMap)+1) {
			some = true
		} else {
			x.offline = true
			printText("a USB controller does not start\n")
		}
	}
	return some
}

// takeUSB asks the firmware to let go of a controller, and has it end its
// interrupts, with which it would go on to use the controller.
func takeUSB(base uintptr) {
	at := base + uintptr(load32(base+0x10)>>16)<<2
	for range 64 {
		if at == base {
			return
		}
		head := load32(at)
		if head&0xff == 1 {
			store32(at, head|1<<24)
			if !waitBits(at, 1<<16, 0, 1000000) {
				store32(at, load32(at)&^(1<<16)) // it does not listen
			}
			// Turn off what is enabled, and clear what has happened.
			store32(at+4, load32(at+4)&(7<<1|0xff<<5|7<<17)|7<<29)
			return
		}
		next := uintptr(head>>8&0xff) << 2
		if next == 0 {
			return
		}
		at += next
	}
}

// giveIntelPorts connects the ports that Intel's older chipsets have for both
// kinds of controllers to those of USB 3. The others have no driver here.
func giveIntelPorts() {
	old := false
	for _, d := range pciDevices() {
		old = old || d.class() == pciEHCI && d.vendor() == 0x8086
	}
	for _, d := range pciDevices() {
		if old && d.class() == pciXHCI && d.vendor() == 0x8086 {
			d.write(0xd8, d.read(0xdc)) // USB 3
			d.write(0xd0, d.read(0xd4)) // and USB 2
		}
	}
}
