//go:build baremetal

package main

const (
	uart        = 0x09000000
	virtioBase  = 0x0a000000
	systemOff   = 0x84000008
	systemReset = 0x84000009
)

func load32(addr uintptr) uint32
func store32(addr uintptr, value uint32)
func barrier()
func waitIRQ()
func power(function uint32)
func counter() uint64
func frequency() uint64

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

var sentCR bool

// A shell utility has no console input. Keep bytes typed during a
// download for the next shell command, including piped command lines.
var pendingInput struct {
	buf        [4096]byte
	head, tail uint64
}

func queueInput(ch byte) {
	q := &pendingInput
	if q.tail-q.head < uint64(len(q.buf)) {
		q.buf[q.tail%uint64(len(q.buf))] = ch
		q.tail++
	}
}

func put(ch byte) {
	if ch == '\n' && !sentCR {
		put('\r')
	}
	for load32(uart+0x18)&(1<<5) != 0 {
	}
	store32(uart, uint32(ch))
	sentCR = ch == '\r'
}

func get() byte {
	q := &pendingInput
	if q.head != q.tail {
		ch := q.buf[q.head%uint64(len(q.buf))]
		q.head++
		return ch
	}
	for load32(uart+0x18)&(1<<4) != 0 {
		serviceNetwork()
		waitIRQ()
	}
	return byte(load32(uart))
}

func printText(s string) {
	for i := 0; i < len(s); i++ {
		put(s[i])
	}
}

func printHex(n uint64) {
	printText("0x")
	for shift := 60; shift >= 0; shift -= 4 {
		put("0123456789abcdef"[n>>shift&15])
	}
}

func fault(esr, pc, addr, link uint64) {
	printText("\nKernel exception ESR=")
	printHex(esr)
	printText(" PC=")
	printHex(pc)
	printText(" FAR=")
	printHex(addr)
	printText(" LR=")
	printHex(link)
	put('\n')
	power(systemOff)
}
