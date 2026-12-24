//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/usb"

// Real serial lines take 87 microseconds for a byte, and the kernel must not
// wait for them. Output goes to a queue, which the UART's interrupt empties.
var serialQueue struct {
	buffer     [128 << 10]byte
	head, tail uint32
	waiting    bool // for the interrupt that says there is room
	broken     bool
}

func queueSerial(ch byte) {
	q := &serialQueue
	if q.broken {
		return
	}
	const size = uint32(len(q.buffer))
	if q.tail-q.head == size {
		for start := counter(); q.tail-q.head == size; sendSerial() {
			if counter()-start > frequency()/10 {
				q.broken = true // HDMI goes on without it
				return
			}
		}
	}
	q.buffer[q.tail%size] = ch
	q.tail++
}

// consoleRoom is how much a guest can print without waiting for the line.
func consoleRoom() int {
	q := &serialQueue
	if !onPi() || q.broken {
		return 1 << 20
	}
	return max(0, len(q.buffer)-int(q.tail-q.head)-16<<10) // the kernel's share
}

func sendSerial() {
	q := &serialQueue
	for q.head != q.tail && load32(uart+0x18)&(1<<5) == 0 {
		store32(uart, uint32(q.buffer[q.head%uint32(len(q.buffer))]))
		q.head++
	}
	if waiting := q.head != q.tail; waiting != q.waiting {
		q.waiting = waiting
		mask := uint32(1<<4 | 1<<6)
		if waiting {
			mask |= 1 << 5
		}
		store32(uart+0x38, mask)
	}
}

// flushConsole shows everything before the machine stops.
func flushConsole() {
	for drawScreen() {
	}
	q := &serialQueue
	for start := counter(); !q.broken && (q.head != q.tail || load32(uart+0x18)&(1<<3) != 0) && counter()-start < 4*frequency(); {
		sendSerial()
	}
}

// pollDevices serves what has no interrupt here, on CPU 0. It may bring the
// scheduler's next look forward.
func pollDevices(now uint64, deadline *uint64) {
	if !onPi() {
		return
	}
	second := frequency()
	sendSerial()
	if load32(uart+0x18)&(1<<4) == 0 {
		thisCPU().irqs |= irqSerial // should a board have another interrupt for it
	}
	card.watch()
	if devices.Count != 0 || usbReady {
		pollKeyboard()
		*deadline = min(*deadline, now+second/125)
	}
	if screen.Changed && pixels.base != 0 {
		if now >= pixels.next {
			// The other CPUs go on meanwhile. What they print after this
			// counts as a new change.
			screen.Changed = false
			unlock()
			more := drawScreen()
			lock()
			if more {
				screen.Changed = true
			} else {
				pixels.next = now + second/30
			}
		}
		*deadline = min(*deadline, max(pixels.next, now+second/1000))
	}
	if board == pi5 && link != nil {
		// Look often while frames arrive, which fills at most a tenth of
		// the ring, and rarely otherwise.
		pause := second / 1000
		if now-pi5NIC.last < second/50 {
			pause = second / 10000
		}
		*deadline = min(*deadline, now+pause)
	}
	setLight(now/second&1 == 0)
}

var usbReady bool // a controller runs, and a keyboard can still come

func pollKeyboard() {
	had := devices.Keyboard != nil
	devices.PollKeys(uint32(milliseconds()), route)
	if has := devices.Keyboard != nil; has == had {
		return
	} else if has {
		printText("\nUSB keyboard connected.\n")
	} else {
		printText("\nUSB keyboard disconnected.\n")
	}
	if attached == nil && foreground == nil {
		console.Redraw()
	}
}

func printUSB() {
	printNumber(uint64(devices.Count))
	printText(" USB devices, ")
	if devices.Keyboard == nil {
		printText("no ")
	}
	printText("keyboard (US layout)")
	if devices.Errors != 0 {
		printText(", errors ")
		printNumber(uint64(devices.Errors))
	}
	if devices.Keyboard != nil {
		printText(", presses ")
		printNumber(uint64(devices.HID.Presses))
	}
	put('\n')
}

// What the drivers shared with the kernel in kernel/pi expect.
const (
	ioBase  = directMap
	ramBase = directMap
	timer   = 0 // stands for a counter of microseconds
)

var devices usb.Bus

func read(addr uintptr) uint32 {
	if addr == timer {
		return uint32(counter() / (frequency() / 1000000))
	}
	return load32(addr)
}

func write(addr uintptr, value uint32) { store32(addr, value) }
func delayUS(us uint32)                { delayMicros(uint64(us)) }

func waitBits(addr uintptr, mask, want, timeout uint32) bool {
	start := read(timer)
	for load32(addr)&mask != want {
		if read(timer)-start >= timeout {
			return false
		}
	}
	return true
}
