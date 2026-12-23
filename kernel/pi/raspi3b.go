//go:build baremetal && arm64 && qemuraspi

package main

// Test platform for the raw image, ARM64 startup and firmware framebuffer,
// which QEMU's other machines lack. Its USB controller is not the Pi 5's.
const (
	ramBase      = 0
	fixedDisplay = false
	gpio         = 0x3f200000
	uart         = 0x3f201000
	uartHz       = 48000000
	timer        = 0x3f003004
	mailbox      = 0x3f00b880
)

func boardName() string { return "QEMU raspi3b  /  ARM64" }
func light(bool)        {}
func initIO()           {}

func initPins() {
	// Select ALT0 for the PL011 on GPIO 14 and 15.
	write(gpio+0x04, read(gpio+0x04)&^(63<<12)|4<<12|4<<15)
}
