//go:build baremetal

package main

const (
	archName    = "amd64"
	virtioBase  = directMap + 0xfeb00000
	virtioSlots = 24
	serial      = 0x3f8
	systemOff   = 0
	systemReset = 1
)

func inb(port uint16) byte
func outb(port uint16, value byte)
func store8(addr uintptr, value byte)

func initConsole() {
	if onPC() {
		initDisplay() // for the messages below
		initSerial()
		initACPI()
		if readMSR(0x1b)&(1<<10) != 0 {
			panicText("the firmware left the APIC in x2APIC mode")
		}
	}
	outb(serial+1, 0)
	outb(serial+3, 0x80)
	outb(serial, 1)
	outb(serial+1, 0)
	outb(serial+3, 3)
	outb(serial+2, 0xc7)
	outb(serial+4, 0xb) // OUT2 connects the interrupt
	initInterrupts()    // enables the one for received data
	if !onPC() {
		initVirtioDisplay()
	}
}

// All bits are set where a PC has no serial port.
func serialReady() bool {
	if serialQueue.broken {
		return false
	}
	status := inb(serial + 5)
	return status&1 != 0 && status != 0xff
}
func serialRead() byte { return inb(serial) }

// serialRoom is how many bytes the UART's transmit FIFO surely takes. The
// status register reports only an empty one, so read it once every 16.
var serialRoom int

func serialWrite(ch byte) {
	if onPC() {
		queueSerial(ch)
		return
	}
	if serialRoom == 0 {
		for inb(serial+5)&0x20 == 0 {
		}
		serialRoom = 16
	}
	serialRoom--
	outb(serial, ch)
}

// microvm's ACPI generic event device implements sleep and reset.
func power(function uint32) {
	if onPC() {
		if function == systemOff {
			parkSATA()
		}
		flushConsole()
		pcPower(function)
	}
	if function == systemOff {
		store8(directMap+0xfea00200, 0x20|5<<2)
	} else {
		store8(directMap+0xfea00202, 0x42)
	}
	for {
	}
}

// stay ends the machine after a message, which would go with it from a screen.
func stay() {
	if pixels.base != 0 {
		flushConsole()
		for {
			waitIRQ()
		}
	}
	power(systemOff)
}

// resetNow is power without anything that could wait or fail.
func resetNow() {
	if onPC() {
		pcPower(systemReset)
	}
	power(systemReset)
}

// showConsole has the output so far arrive, before something takes long.
func showConsole() {
	if onPC() {
		flushConsole()
	}
}

func cmos(index byte) byte {
	outb(0x70, index)
	return inb(0x71)
}

func rtcField(index byte, binary bool) uint64 {
	v := cmos(index)
	if !binary {
		v = (v>>4)*10 + v&15
	}
	return uint64(v)
}

// The clock of a PC stays alone. Another system there may keep local time.
func setWallTime(uint64) {}

// wallTime returns zero if the machine does not know the time. The clock
// changes for 2 ms at most, so one that does not stop with that is missing.
func wallTime() uint64 {
	for start := counter(); counter()-start < frequency()/10; {
		if cmos(10)&0x80 != 0 {
			continue
		}
		binary := cmos(11)&4 != 0
		s := rtcField(0, binary)
		minute, hour := rtcField(2, binary), rtcField(4, binary)
		day, month, year := rtcField(7, binary), rtcField(8, binary), rtcField(9, binary)+2000
		if cmos(10)&0x80 != 0 || rtcField(0, binary) != s {
			continue
		}
		if month < 1 || month > 12 || day < 1 || day > 31 {
			return 0
		}
		// QEMU supplies a UTC 24-hour RTC. Years are 2000..2099.
		before := [...]uint64{0, 31, 59, 90, 120, 151, 181, 212, 243, 273, 304, 334}
		days := (year-1970)*365 + (year-1969)/4 + before[month-1] + day - 1
		if month > 2 && year%4 == 0 {
			days++
		}
		return days*86400 + hour*3600 + minute*60 + s
	}
	return 0
}
