//go:build baremetal

package main

import "unsafe"

// A Raspberry Pi 4 or 5. One image serves both, and the CPU tells them
// apart. Both have a GIC-400, a PL011 and the firmware's mailbox. Everything
// else is in files of its own.
const (
	bootRevision = bootInfo + 32 // read by findWindow
	bootStates   = bootInfo + 64 // of the other CPUs, for piSecondary

	// The first GiB. Devices share the uncached part with the CPUs, and the
	// GPU has its end. The firmware of a Pi 4 waits in the first page, and
	// that of a Pi 5 must not be touched.
	uncachedStart = 2 << 20
	xhciMemory    = 0x01200000 // see xMemory in usb_arm64.go
	diskMemory    = 0x01400000 // for USB disks, one block that is cached
	mailMemory    = 0x01800000
	ringMemory    = 0x01c00000 // Ethernet
	uncachedEnd   = 32 << 20
	crashMemory   = 0x0b000000 // where Linux keeps its crash logs too (ramoops)
	gpuMemory     = 0x38000000

	pi4Devices = 0xfc000000

	// On a board with 1 GB, what the CPUs see from ram on is really here. See
	// findWindow. Everything that a device or the firmware gets is elsewhere.
	windowMemory = 0x20000000
	windowOffset = ram - windowMemory
)

const (
	pi4 = 4
	pi5 = 5
)

// The type of the board, 0 for QEMU's virt, and its memory.
var (
	board   int
	piRAM   uint64
	piLow   uint64 // the CPUs' part of the first GiB
	mailbox uintptr

	laterChip bool // stepping D0 of the Pi 5's
)

func callSecure(function, a, b, c uintptr) int64
func wakeCPUs()
func cpuModel() uint64
func piSecondaryStart() uintptr
func flushData(addr, size uintptr)

func onPi() bool { return board != 0 }

// windowEnd is where the kernel and its programs end behind the window, once
// those are unpacked, or zero without a window.
func windowEnd() uint64 {
	if piRAM > 1<<30 {
		return 0
	}
	return (windowMemory + elfBase - ram + uint64(load32(bootGuestSize)) + blockMask) &^ blockMask
}

// findBoard runs before the MMU does, so addresses are physical.
func findBoard() {
	if load32(bootPlatform) != 2 {
		return
	}
	board = pi5
	mailbox = 0x107c013880
	if cpuModel()>>4&0xfff == 0xd08 { // Cortex-A72
		board = pi4
		mailbox = 0xfe00b880
	}
	piRAM = 2 << 30
	// Use the same answer that set up the address window. A second
	// mailbox request could fail and give the allocator the wrong map.
	revision := load32(bootRevision)
	if revision == 0 { // the firmware entered at EL1, without a window
		var value [1]uint32
		if property(0x10002, value[:]) {
			revision = value[0]
		}
	}
	if revision>>23&1 != 0 {
		size := uint64(256<<20) << (revision >> 20 & 7)
		if size >= 2<<30 || size == 1<<30 && load32(bootRevision) != 0 {
			piRAM = size
		}
	}
	piLow = gpuMemory
	if memory := [2]uint32{}; property(0x10005, memory[:]) && memory[0] == 0 && memory[1] > 256<<20 {
		piLow = min(piLow, uint64(memory[1])&^blockMask)
	}
	const devices = directMap
	mailbox += devices
	if board == pi4 {
		uart, serialSPI = devices+0xfe201000, 32+121
		gic, gicCPU = devices+0xff841000, devices+0xff842000
		return
	}
	uart, serialSPI = devices+0x107d001000, 32+121
	// Boards from 1.1 on have the chip's later stepping D0, and all with 2 GiB.
	laterChip = revision&15 != 0 || revision>>20&7 == 3
	if laterChip {
		serialSPI--
	}
	gic, gicCPU = devices+0x107fff9000, devices+0x107fffa000
}

const (
	uncached = 1<<10 | 2<<8 | noExec | 2<<2 | 1 // MAIR index 2, outer shareable
	piDevice = 1<<10 | noExec | 3<<2 | 1        // nGnRE, like everybody uses for PCIe
	cached   = normal | noExec | 1
)

// mapPi fills the direct map. RAM and devices share two of its GiB, which
// have tables of 2 MiB blocks.
func mapPi() {
	low, high, l1 := bootTable(kernelLow), bootTable(kernelHigh), bootTable(directL1)
	if board == pi4 {
		low[0] = uncached // where the other CPUs wait
	}
	for at := uint64(uncachedStart); at < piLow; at += blockSize {
		flags := uint64(cached)
		if at < uncachedEnd && at != diskMemory {
			flags = uncached
		}
		low[at>>21] = at | flags
	}
	l1[0], l1[1] = kernelLow|tableDesc, kernelRAM|tableDesc
	for at := uint64(2 << 30); at < piRAM; at += 1 << 30 {
		l1[at>>30] = at | cached
	}
	if board == pi5 {
		// The SoC, and PCIe with RP1 behind it.
		l1[64], l1[65] = 64<<30|piDevice, 65<<30|piDevice
		const drive = slotCPU + slotRegisters // see nvme_arm64.go
		l1[drive>>30] = drive | piDevice
		for i := uint64(112); i < 128; i++ {
			l1[i] = i<<30 | piDevice
		}
		return
	}
	for i := range high {
		at := 3<<30 + uint64(i)<<21
		if at >= pi4Devices {
			high[i] = at | piDevice
		} else if piRAM > 3<<30 {
			high[i] = at | cached
		}
	}
	l1[3] = kernelHigh | tableDesc
	l1[24] = 24<<30 | piDevice // PCIe
}

func addPiRAM() {
	frames.addRAM(uncachedEnd, crashMemory)
	if end := windowEnd(); end != 0 {
		// Nothing in the window goes to anybody else, so all other addresses are real.
		frames.addRAM(crashMemory+blockSize, windowMemory)
		frames.addRAM(end, piLow)
		return
	}
	frames.addRAM(crashMemory+blockSize, piLow)
	if board == pi5 {
		frames.addRAM(ram, piRAM)
		return
	}
	frames.addRAM(ram, min(piRAM, pi4Devices))
	if piRAM > 4<<30 {
		frames.addRAM(4<<30, piRAM)
	}
}

// mapUncached adds memory of the GPU to the direct map.
func mapUncached(start, size uint64) {
	low := pageTable(kernelLow)
	for at := start &^ blockMask; at < start+size; at += blockSize {
		if low[at>>21] == 0 {
			low[at>>21] = at | uncached
		}
	}
	publishPage()
}

// property asks the firmware one question. The answer replaces the values.
func property(tag uint32, values []uint32) bool {
	var message [16]uint32
	if len(values)+6 > len(message) {
		return false
	}
	message[2], message[3] = tag, uint32(len(values)*4)
	copy(message[5:], values)
	if !properties(message[:len(values)+6]) || message[4]>>31 == 0 {
		return false
	}
	copy(values, message[5:])
	return true
}

// properties exchanges a message of several tags.
func properties(message []uint32) bool {
	if mailbox == 0 || len(message) > 1024 {
		return false
	}
	if mailbox < directMap {
		return exchange(message) // on the only CPU, before there are locks
	}
	acquire(&mailTurn)
	ok := exchange(message)
	releaseLock(&mailTurn)
	return ok
}

func exchange(message []uint32) bool {
	bus := uint32(mailMemory)
	if board == pi4 {
		bus |= 0xc0000000 // past the GPU's cache
	}
	buffer := uintptr(mailMemory)
	if mailbox >= directMap {
		buffer = direct(buffer)
	}
	message[0], message[1] = uint32(len(message)*4), 0
	for i, v := range message {
		store32(buffer+uintptr(i)*4, v)
	}
	barrier()
	start := counter()
	for load32(mailbox+0x38)>>31 != 0 {
		if counter()-start > frequency() {
			return false
		}
	}
	store32(mailbox+0x20, bus|8)
	for {
		if counter()-start > 2*frequency() {
			return false
		}
		if load32(mailbox+0x18)>>30&1 == 0 && load32(mailbox)&0x3fffffff == mailMemory|8 {
			break
		}
	}
	barrier()
	for i := range message {
		message[i] = load32(buffer + uintptr(i)*4)
	}
	return message[1] == 0x80000000
}

// expander sets one of the lines that the firmware of a Pi 4 has for the
// CPUs.
func expander(line uint32, on bool) {
	values := [2]uint32{128 + line}
	if on {
		values[1] = 1
	}
	property(0x38041, values[:])
}

const (
	clockUART = 2
	clockCPU  = 3
	clockSD   = 12
)

func clockRate(id, unknown uint32) uint32 {
	values := [2]uint32{id}
	if property(0x30002, values[:]) && values[1] != 0 {
		return values[1]
	}
	return unknown
}

// fullSpeed ends the firmware's economy. It starts the CPUs at a fraction
// of their speed and leaves the rest to an operating system. It still slows
// them down when they get too hot.
func fullSpeed() uint32 {
	fastest := [2]uint32{clockCPU}
	if !property(0x30004, fastest[:]) || fastest[1] == 0 {
		return 0
	}
	set := [3]uint32{clockCPU, fastest[1], 0}
	property(0x38002, set[:])
	return clockRate(clockCPU, 0) / 1000000
}

func initPiPins() {
	if board == pi5 {
		// The green light is pin 9 of the always-on bank, low for on.
		const gpio = directMap + 0x107d517c00
		store32(gpio+8, load32(gpio+8)&^(1<<9))
		return
	}
	// The PL011 goes from the Bluetooth radio to pins 14 and 15.
	const gpio = directMap + 0xfe200000
	store32(gpio+0x0c, load32(gpio+0x0c)&^(63<<6))
	store32(gpio+0x04, load32(gpio+0x04)&^(63<<12)|4<<12|4<<15)
	store32(gpio+0x10, load32(gpio+0x10)&^(7<<6)|1<<6) // the green light
}

// setAlwaysOn sets a pin of the Pi 5's always-on bank, whatever other CPUs do
// with the others.
func setAlwaysOn(pin uint32, on bool) {
	const data, direction = directMap + 0x107d517c04, directMap + 0x107d517c08
	acquire(&pinTurn)
	value := load32(data) &^ (1 << pin)
	if on {
		value |= 1 << pin
	}
	store32(data, value)
	store32(direction, load32(direction)&^(1<<pin))
	releaseLock(&pinTurn)
}

var mailTurn, pinTurn struct{ next, serving uint32 }

// setLight blinks while the kernel runs.
func setLight(on bool) {
	if on == lit {
		return
	}
	lit = on
	if board == pi5 {
		setAlwaysOn(9, !on)
	} else if on {
		store32(directMap+0xfe200020, 1<<10)
	} else {
		store32(directMap+0xfe20002c, 1<<10)
	}
}

var lit bool

func piUARTClock() uint32 {
	if board == pi5 {
		return 9216000
	}
	return clockRate(clockUART, 48000000)
}

func printBoard() {
	printText("\nRaspberry Pi ")
	printNumber(uint64(board))
	printText("  /  ")
	printNumber(piRAM >> 30)
	printText(" GiB")
	if hdmi.mhz != 0 {
		printText("  /  ")
		printNumber(hdmi.mhz)
		printText(" MHz")
	}
	put('\n')
}

// startPiCPU leaves the processor's address where piSecondary finds it
// without an MMU. Everything else that it needs before is in memory, since
// the kernel wrote it before it had caches.
func startPiCPU(i int, state uintptr) bool {
	slot := direct(bootStates) + uintptr(i)*8
	*(*uintptr)(unsafe.Pointer(slot)) = state
	flushData(slot, 8)
	start := piSecondaryStart()
	if windowEnd() != 0 {
		start -= windowOffset
	}
	if board == pi5 {
		const cpuOn = 0xc4000003
		return callSecure(cpuOn, uintptr(i)<<8, start, 0) == 0
	}
	*(*uintptr)(unsafe.Pointer(direct(0xd8 + uintptr(i)*8))) = start
	wakeCPUs()
	return true
}

func piPower(function uint32) {
	if board == pi5 {
		coolFull()
		if function == systemOff {
			stopWatchdog() // or it would start the board again
			setFan(0)
		}
		callSecure(uintptr(function), 0, 0, 0)
		coolFull() // the firmware did not want to
	} else {
		// The watchdog resets the board. The firmware then stays off if it
		// finds the number of a partition that no card has.
		pm := powerBlock()
		status := load32(pm+pmStatus) &^ 0x555
		if function == systemOff {
			status |= 0x555
		}
		store32(pm+pmStatus, pmPassword|status&0xffffff)
		setWatchdog(10)
	}
	for {
		waitIRQ()
	}
}

// piWallTime returns zero if the board does not know the time. No Pi 4 has a
// clock that runs without power, and few Pi 5 have a battery for theirs.
func piWallTime() uint64 {
	now := [2]uint32{} // register 0 is the time
	if board != pi5 || !property(0x30087, now[:]) {
		return 0
	}
	return uint64(now[1])
}

func setPiWallTime(seconds uint64) {
	if board == pi5 {
		now := [2]uint32{0, uint32(seconds)}
		property(0x38087, now[:])
	}
}
