//go:build baremetal && arm

package main

import "unsafe"

// The BCM2836 (Pi 2) and BCM2837 (QEMU's raspi3b) share this peripheral map.
const (
	ramBase      = 0
	fixedDisplay = false
	gpio         = 0x3f200000
	uart         = 0x3f201000
	uartHz       = 48000000
	timer        = 0x3f003004
	mailbox      = 0x3f00b880
)

func boardName() string {
	if unsafe.Sizeof(uintptr(0)) == 8 {
		return "QEMU raspi3b  /  ARM64"
	}
	return "Raspberry Pi 2 Model B  /  ARMv7"
}

func initPins() {
	// GPIO 47 drives ACT. Select ALT0 for the PL011 on GPIO 14 and 15.
	write(gpio+0x10, read(gpio+0x10)&^(7<<21)|1<<21)
	write(gpio+0x04, read(gpio+0x04)&^(63<<12)|4<<12|4<<15)
}

func light(on bool) {
	if on {
		write(gpio+0x20, 1<<15) // GPSET1
	} else {
		write(gpio+0x2c, 1<<15) // GPCLR1
	}
}
