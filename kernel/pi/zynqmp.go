//go:build baremetal && arm64 && qemugem

package main

// Test platform with the same Cadence GEM descriptor format as RP1.
const (
	ramBase      = 0
	mailbox      = 0
	timer        = 0
	fixedDisplay = false
	uart         = 0xff000000
	uartData     = uart + 0x30
	uartStatus   = uart + 0x2c
	txFull       = 1 << 4
	rxEmpty      = 1 << 1
)

func boardName() string { return "QEMU ZynqMP  /  GEM" }
func initPins()         {}
func light(bool)        {}
func initSerial()       { write(uart, 0x14) }

func initIO() {
	startGEM(0xff0b0000, 0, 23, [6]byte{0x52, 0x54, 0, 0x12, 0x34, 0x56})
}
