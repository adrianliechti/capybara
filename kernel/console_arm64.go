//go:build baremetal

package main

const (
	archName    = "arm64"
	virtioSlots = 32
	uart        = 0x09000000
	virtioBase  = 0x0a000000
	systemOff   = 0x84000008
	systemReset = 0x84000009
)

func frequency() uint64
func power(function uint32)

func initConsole() {
	// PL011 at 24 MHz, 115200 8N1. With FIFO disabled one byte
	// asserts the RX level interrupt until the data register is read.
	store32(uart+0x30, 0)
	store32(uart+0x44, 0x7ff)
	store32(uart+0x24, 13)
	store32(uart+0x28, 1)
	store32(uart+0x2c, 3<<5)
	store32(uart+0x30, 0x301)
	store32(uart+0x38, 1<<4)

	// IRQs stay masked in EL1 so WFI wakes without taking an exception.
	initInterrupts()
}

func serialReady() bool { return load32(uart+0x18)&(1<<4) == 0 }
func serialRead() byte  { return byte(load32(uart)) }
func serialWrite(ch byte) {
	for load32(uart+0x18)&(1<<5) != 0 {
	}
	store32(uart, uint32(ch))
}

func wallTime() uint64 { return uint64(load32(0x09010000)) }

func enableNetworkIRQ(base uintptr) {
	// The virt machine wires MMIO slot i to interrupt 48+i.
	enableSPI(48 + (base-virtioBase)/0x200)
}
