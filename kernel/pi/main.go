//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/piboot"
	"github.com/adrianliechti/capybara/internal/shell"
)

func read(addr uintptr) uint32
func write(addr uintptr, val uint32)
func barrier()

var serialFailed bool

func put(b byte) {
	if remote.capture {
		remotePut(b)
		return
	}
	if b == '\n' {
		put('\r')
	}
	// A stuck serial transmitter should not freeze the HDMI console.
	if !serialFailed {
		start := read(timer)
		for read(uartStatus)&txFull != 0 {
			if read(timer)-start > 100000 {
				serialFailed = true
				break
			}
		}
		if !serialFailed {
			write(uartData, uint32(b))
		}
	}
	screen(b)
}

func text(s string) {
	for i := 0; i < len(s); i++ {
		put(s[i])
	}
}

var disk piboot.RAMDisk
var volume fs.Volume
var console shell.Shell

func discard(byte) {}

// Exercise the real parser and both WFS1 directory snapshots on each boot.
// Only this newly formatted RAM disk is eligible for the destructive test.
func selfTest() bool {
	if volume.Format(&disk) != fs.OK || volume.Mount(&disk) != fs.OK {
		return false
	}
	console.FS, console.Put = &volume, discard
	const commands = "write test Pi\nappend test  OK\nmv test verified\n"
	for i := 0; i < len(commands); i++ {
		console.Feed(commands[i])
	}
	if volume.Mount(&disk) != fs.OK {
		return false
	}
	data, err := volume.Read([]byte("verified"))
	if err != fs.OK || string(data) != "Pi OK" || volume.Remove([]byte("verified")) != fs.OK {
		return false
	}
	_, err = volume.Read([]byte("verified"))
	return err == fs.NotFound
}

func feed(b byte) {
	cursor(false)
	console.Feed(b)
	cursor(true)
}

func main() {
	initPins()
	light(true)
	initSerial()
	if mailbox != 0 && !initDisplay() {
		text("HDMI unavailable. Continuing on serial.\n")
	}
	ink = accent
	text("CAPYBARA OS  /  ")
	text(boardName())
	text("\n\n")
	if !selfTest() {
		text("FAIL    WFS1 file test failed.\n")
		poll(3)
		return
	}
	text("PASS    WFS1 write, append, rename, remount, read and delete\n\n")
	ink = muted
	text("Files live in RAM until power-off. Two ACT flashes mean PASS.\n")

	initIO()
	printUSB()
	initNetwork()
	ink = fg
	console = shell.Shell{FS: &volume, Put: put, Standalone: true, Network: networkCommand, Remote: remoteCommand, USB: printUSBStatus}
	if usbDebug == "1" {
		initUSBTest()
	}
	text("\nType help for commands.\n\n")
	console.Prompt()
	cursor(true)
	poll(2)
}

// Poll the keyboard, serial console and network while signalling on ACT.
// Unsigned differences survive wraparound of the 1 MHz system timer.
func poll(flashes uint32) {
	barrier()
	start := read(timer)
	last := false
	light(false)
	for {
		elapsed := read(timer) - start
		if elapsed >= 2400000 {
			start += 2400000
			continue
		}
		on := elapsed < flashes*400000 && elapsed%400000 < 180000
		if on != last {
			light(on)
			last = on
		}
		if flashes == 2 && !serialFailed && read(uartStatus)&rxEmpty == 0 {
			feed(byte(read(uartData)))
		}
		if flashes == 2 {
			hadKeyboard := devices.Keyboard != nil
			now := uint32(millis())
			devices.PollKeys(now, feed)
			if hadKeyboard != (devices.Keyboard != nil) {
				cursor(false)
				if hadKeyboard {
					text("\nUSB keyboard disconnected.\n")
				} else {
					text("\nUSB keyboard detected (US).\n")
					printKeyboard()
					usbCheckAt = now + 5000
				}
				console.Redraw()
				cursor(true)
			}
			serviceNetwork()
			if usbDebug == "1" {
				pollUSBTest(now)
			}
			pollRemote()
		}
	}
}
