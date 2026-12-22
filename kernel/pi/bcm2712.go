//go:build baremetal && arm64

package main

// These peripherals are on the BCM2712 itself. UART10 is the dedicated
// three-pin debug port. They work before RP1 is available.
const (
	ramBase      = 0
	fixedDisplay = true
	gpio         = 0x107d517c00
	uart         = 0x107d001000
	uartHz       = 9216000
	timer        = 0x107c003004
	mailbox      = 0x107c013880
	act          = 1 << 9
)

func boardName() string { return "Raspberry Pi 5  /  ARM64" }

func initPins() {
	// Active-low ACT is pin 9 on the always-on GPIO bank. Preserve the
	// direction and state of every other line in the bank.
	write(gpio+8, read(gpio+8)&^act)
}

func light(on bool) {
	value := read(gpio + 4)
	if on {
		value &^= act
	} else {
		value |= act
	}
	write(gpio+4, value)
}
