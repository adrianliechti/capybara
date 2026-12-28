//go:build baremetal

package main

// The console of a PC: the picture that the firmware left on the screen, and
// COM1. Many PCs have only one of the two, or a COM1 without a connector.

// The loader describes the screen behind the memory.
const (
	bootScreen  = bootRegion + 16*maxRegions // address
	bootWidth   = bootScreen + 8
	bootHeight  = bootScreen + 12
	bootPitch   = bootScreen + 16 // bytes
	bootSwapped = bootScreen + 20 // 1 if red comes first
)

// Entry 4 of the table of memory types is free by default. Here it combines
// writes, or each dot would take its own way over the bus.
const (
	memoryTypes = 0x277
	combining   = 1 << 12 // in a large page, entry 4
)

func writeMSR(register uint32, value uint64)

func setMemoryTypes() {
	writeMSR(memoryTypes, readMSR(memoryTypes)&^(7<<32)|1<<32)
}

func initDisplay() {
	width, height, pitch := load32(bootWidth), load32(bootHeight), load32(bootPitch)
	addr := uint64(load32(bootScreen)) | uint64(load32(bootScreen+4))<<32
	if width < 640 || height < 400 || width > 16384 || height > 16384 || pitch < 4*width || addr == 0 {
		return
	}
	setMemoryTypes()
	base := mapMemory(addr, uintptr(pitch)*uintptr(height), largePage|allSpaces|combining|present|writePage|noExec)
	if base == 0 {
		return
	}
	pixels.swapped = load32(bootSwapped) == 1
	pixels.start(base, int(width), int(height), int(pitch))
}

// initSerial leaves out a COM1 that does not remember what it is told.
func initSerial() {
	for _, value := range [...]byte{0x5a, 0xa5} {
		if outb(serial+7, value); inb(serial+7) != value {
			serialQueue.broken = true
		}
	}
}

func queuesSerial() bool { return onPC() }

func serialFull() bool {
	if serialRoom == 0 && serialEmpty() {
		serialRoom = 16
	}
	return serialRoom == 0
}

func serialIdle() bool { return inb(serial+5)&0x40 != 0 }

func serialSend(ch byte) { outb(serial, ch) }

// serialNotify asks for the interrupt that says there is room.
func serialNotify(on bool) {
	if on {
		outb(serial+1, 3)
	} else {
		outb(serial+1, 1)
	}
}

var serialNext uint64

// pollConsole runs on CPU 0. Two reasons for the UART's interrupt at once are
// only one edge, so that input could wait for good.
func pollConsole(now uint64, deadline *uint64) {
	sendSerial()
	if now >= serialNext && !serialQueue.broken {
		serialNext = now + frequency()/1000
		if serialReady() {
			thisCPU().irqs |= irqSerial
		}
	}
	updateScreen(now, deadline)
}
