//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/usb"

var devices usb.Bus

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
		text("keyboard ready (US)")
	} else {
		text("no keyboard detected")
	}
	if devices.Errors != 0 {
		text(", errors ")
		number(uint32(devices.Errors))
	}
	put('\n')
	if devices.Keyboard == nil {
		text("Plug in a USB keyboard to type here.\n")
	}
}
