//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/usb"

var devices usb.Bus
var printUSBHost func()

func delayUS(us uint32) {
	start := read(timer)
	for read(timer)-start < us {
	}
}

func waitBits(addr uintptr, mask, want, timeout uint32) bool {
	start := read(timer)
	for read(addr)&mask != want {
		if read(timer)-start >= timeout {
			return false
		}
	}
	return true
}

// Extend the 1 MHz counter without 64-bit division on ARMv7. Call frequently
// enough to observe every wrap, including while waiting for network input.
var ticks uint64
var lastUS, fraction uint32

func millis() uint64 {
	now := read(timer)
	delta := now - lastUS + fraction
	lastUS = now
	ticks += uint64(delta / 1000)
	fraction = delta % 1000
	return ticks
}

func number(n uint32) {
	if n >= 10 {
		number(n / 10)
	}
	put('0' + byte(n%10))
}

func printUSB() {
	text("USB     ")
	number(uint32(devices.Count))
	if devices.Count == 1 {
		text(" device, ")
	} else {
		text(" devices, ")
	}
	if devices.Keyboard != nil {
		text("keyboard detected (US)")
	} else {
		text("no keyboard detected")
	}
	if devices.Errors != 0 {
		text(", errors ")
		number(uint32(devices.Errors))
	}
	put('\n')
	if printUSBHost != nil {
		printUSBHost()
	}
	if devices.Keyboard == nil {
		text("Plug in a USB keyboard to type here.\n")
	} else {
		printKeyboard()
	}
}

func hexDigits(value uint32, digits uint32) {
	const hex = "0123456789abcdef"
	for digits > 0 {
		digits--
		put(hex[value>>(digits*4)&15])
	}
}

func printKeyboard() {
	d := devices.Keyboard
	if d == nil {
		return
	}
	if d.Bolt() {
		text("Logi Bolt ")
	} else {
		text("HID ")
	}
	hexDigits(uint32(d.Vendor), 4)
	put(':')
	hexDigits(uint32(d.Product), 4)
	text("  endpoint ")
	hexDigits(uint32(d.In.Address), 2)
	if d.ReportSize() == 16 {
		text("  16-byte bitmap\n")
	} else {
		text("  8-byte boot\n")
	}
}

func printUSBStatus() {
	printUSB()
	if devices.Keyboard == nil {
		return
	}
	s := &devices.HID
	text("Input   ")
	if s.Control {
		text("control")
	} else {
		text("interrupt")
	}
	text("  polls ")
	number(s.Polls)
	text("  presses ")
	number(s.Presses)
	text("\nIRQ     reports ")
	number(s.Reports)
	text("  last size ")
	number(uint32(s.LastSize))
	text("  short ")
	number(s.Short)
	text("  errors ")
	number(s.Errors)
	text("\nControl reads ")
	number(s.Probes)
	text("  errors ")
	number(s.ProbeErrors)
	text("  keys down ")
	number(s.Down)
	put('\n')
}

// Only the separately built USB test image opts in to starting the LAN
// console on the first lease. Losing that lease still closes the listener.
var usbDebug string
var usbRemotePending bool
var usbCheckAt uint32

func initUSBTest() {
	text("\nUSB test image. Tap a, b and c separately.\n")
	usbCheckAt = uint32(millis()) + 5000
	if network.Up() {
		remoteCommand([]byte("on"))
	} else if nic.ethernet != nil {
		usbRemotePending = true
		text("Waiting for DHCP to start the plain TCP console.\n")
	}
}

func pollUSBTest(now uint32) {
	start := usbRemotePending && network.Up()
	check := usbCheckAt != 0 && int32(now-usbCheckAt) >= 0 && devices.Keyboard != nil
	if !start && !check {
		return
	}
	cursor(false)
	put('\n')
	if check {
		usbCheckAt = 0
		printUSBStatus()
	}
	if start {
		usbRemotePending = false
		remoteCommand([]byte("on"))
	}
	console.Redraw()
	cursor(true)
}
