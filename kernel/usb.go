//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/input"
	"github.com/adrianliechti/capybara/internal/usb"
)

// The USB ports, with a keyboard and disks. The drivers are in internal/usb and
// kernel/pi.

var devices usb.Bus

// The controllers have a lock of their own, since a guest's CPU waits for its
// disk while CPU 0 looks after the keyboard and the ports. Whoever has it does
// not wait for the kernel's.
var usbLock struct{ next, serving uint32 }

func lockUSB()   { acquire(&usbLock) }
func unlockUSB() { releaseLock(&usbLock) }

func breatheUSB() {
	unlockUSB()
	serve()
	lockUSB()
}

var (
	usbStarted bool
	usbReady   bool // a controller runs
	usbNext    uint64
	usbScan    uint64
)

// startUSB looks for the controllers and for what is connected.
func startUSB() {
	if !usbStarted {
		usbStarted = true
		usbReady = startControllers()
	}
}

// tellUSB says what was found. It is only news if something is wrong.
func tellUSB() {
	if devices.Errors == 0 {
		bootDetail(printUSB)
	} else {
		printUSB()
	}
}

func printUSB() {
	printNumber(uint64(devices.Count))
	printText(" USB devices, ")
	if devices.Keyboard == nil && devices.PS2.Found {
		printText("PS/2 ")
	} else if devices.Keyboard == nil {
		printText("no ")
	}
	printText("keyboard (")
	printText(devices.Layout())
	printText(" layout)")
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

// printDevices shows everything that is connected, also what has no driver.
func printDevices() {
	for i := 0; ; i++ {
		d := devices.Device(i)
		if d == nil {
			break
		}
		var route [35]byte
		printBytes(route[:usbRoute(route[:], d)])
		printText("  ")
		printHex4(d.Vendor)
		put(':')
		printHex4(d.Product)
		printText("  ")
		printText(d.Kind())
		put('\n')
	}
	describeTypeC()
}

func usbRoute(dst []byte, d *usb.Device) int {
	var hops [8]byte
	bus, ports := devices.Route(d, hops[:])
	n := decimal(dst, uint64(bus))
	for i, port := range ports {
		dst[n] = '.'
		if i == 0 {
			dst[n] = '-'
		}
		n++
		n += decimal(dst[n:], uint64(port))
	}
	return n
}

func printHex4(v uint16) {
	for shift := uint(16); shift != 0; {
		shift -= 4
		put("0123456789abcdef"[v>>shift&15])
	}
}

// pollUSB runs on CPU 0. Others can have the kernel while it waits for devices.
func pollUSB(now uint64) {
	if now < usbNext {
		return
	}
	usbNext = now + frequency()/1000
	had := devices.Keyboard != nil
	look := now >= usbScan
	letGo()
	readKeys(false)
	if look {
		takeSticks()
		for i := range units[:usbUnits] {
			if u := &units[i]; u.Device != nil {
				u.disk.Start()
			}
		}
	}
	takeBack()
	if !look {
		return
	}
	usbScan = counter() + frequency()/2
	news := pollUnits()
	if has := devices.Keyboard != nil; has != had {
		news = true
		if has {
			printText("\nUSB keyboard connected.\n")
		} else {
			printText("\nUSB keyboard disconnected.\n")
		}
	}
	if news {
		redraw()
	}
}

// redraw shows the prompt again after a message.
func redraw() {
	if attached != nil && attached.asks {
		route(keyNews)
		return
	}
	redrawPrompt()
}

// takeSticks looks at the ports, and has units for the disks that nobody has.
func takeSticks() {
	devices.CheckPorts(uint32(milliseconds()))
	for i := range units[:usbUnits] {
		if u := &units[i]; u.Device == nil {
			d := devices.NextDisk()
			if d == nil {
				return
			}
			n := copy(u.route[:], guest.USBPath)
			n += usbRoute(u.route[n:], d)
			if guest.USBRoute(u.route[:n]) != nil {
				u.routeSize = n
			}
			u.stick.Open(d)
			u.disk, u.Device, u.whole, u.slow = &u.stick, &u.stick, &u.stick, true
		}
	}
}

// pollWaiting is for CPU 0 while it waits for a disk.
func pollWaiting() {
	if !queuesSerial() {
		return
	}
	if usbReady {
		readKeys(true)
	}
	lock()
	sendSerial()
	unlock()
}

// F2 is a shortcut only at the idle overview. It must never interrupt a
// running command, setup, or a guest that owns the keyboard.
func readKeys(brief bool) {
	if key := devices.Keys(uint32(milliseconds()), routeKey, brief); key != 0 {
		lock()
		functionKey(key)
		unlock()
	}
	devices.Pointers(uint32(milliseconds()), pointedOnUSB, brief)
	if devices.Released {
		devices.Released = false
		pointedOnUSB(usb.Pointed{})
		pointedOnUSB(usb.Pointed{Absolute: true, X: inputs[input.Tablet].Place(input.X), Y: inputs[input.Tablet].Place(input.Y)})
	}
}

func functionKey(key byte) {
	if key == 2 && hdmi.panel.mode == firstPrompt && attached != nil && attached.hostShell() {
		route(keyStop)
	}
}

func routeKey(ch byte) {
	lock()
	route(ch)
	unlock()
}

// findUSBDisk looks for a disk that can be the main one, if there is no other.
func findUSBDisk() bool {
	startUSB()
	return usbReady && findMain(0, usbUnits, 2000, takeSticks)
}

// What the drivers in kernel/pi expect.
const timer = 0 // stands for a counter of microseconds

func read(addr uintptr) uint32 {
	if addr == timer {
		return uint32(counter() / (frequency() / 1000000))
	}
	return load32(addr)
}

func write(addr uintptr, value uint32) { store32(addr, value) }

func delayUS(us uint32) {
	for start := read(timer); read(timer)-start < us; {
		serve()
	}
}

func waitBits(addr uintptr, mask, want, timeout uint32) bool {
	start := read(timer)
	for load32(addr)&mask != want {
		if read(timer)-start >= timeout {
			return false
		}
		serve()
	}
	return true
}
