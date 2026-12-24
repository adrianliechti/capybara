//go:build baremetal

package main

const (
	archName    = "arm64"
	virtioSlots = 32
	uart        = deviceMap + 0x09000000
	virtioBase  = deviceMap + 0x0a000000
	systemOff   = 0x84000008
	systemReset = 0x84000009
)

func frequency() uint64
func power(function uint32)

func initConsole() {
	// PL011 at 24 MHz, 115200 8N1 with FIFOs. A received byte asserts the
	// level interrupt, at the latest after a timeout of 32 bit periods.
	store32(uart+0x30, 0)
	store32(uart+0x44, 0x7ff)
	store32(uart+0x24, 13)
	store32(uart+0x28, 1)
	store32(uart+0x34, 0)
	store32(uart+0x2c, 3<<5|1<<4)
	store32(uart+0x30, 0x301)
	store32(uart+0x38, 1<<4|1<<6)

	// IRQs stay masked in EL1 so WFI wakes without taking an exception.
	initInterrupts()
}

func serialReady() bool { return load32(uart+0x18)&(1<<4) == 0 }
func serialRead() byte  { return byte(load32(uart)) }

// serialRoom is how many bytes the transmit FIFO surely takes. Read the
// status only once for each 16, which every PL011 has room for when empty.
var serialRoom int

func serialWrite(ch byte) {
	if serialRoom == 0 {
		for load32(uart+0x18)&(1<<7) == 0 {
		}
		serialRoom = 16
	}
	serialRoom--
	store32(uart, uint32(ch))
}

func wallTime() uint64 { return uint64(load32(uart + 0x10000)) }

func enableNetworkIRQ(base uintptr) {
	// The virt machine wires MMIO slot i to interrupt 48+i.
	networkSPI = uint32(48 + (base-virtioBase)/0x200)
	enableSPI(uintptr(networkSPI))
}
