//go:build baremetal

package main

func load32(addr uintptr) uint32
func store32(addr uintptr, value uint32)
func barrier()
func waitIRQ()
func counter() uint64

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
	serialWrite(ch)
	sentCR = ch == '\r'
}

func get() byte {
	q := &pendingInput
	if q.head != q.tail {
		ch := q.buf[q.head%uint64(len(q.buf))]
		q.head++
		return ch
	}
	for {
		if ch, ok := serialInput(); ok {
			return ch
		}
		serviceNetwork()
		idle()
	}
}

// serialInput reads a byte that the UART's interrupt announced.
func serialInput() (byte, bool) {
	if irqs&irqSerial == 0 {
		return 0, false
	}
	if serialReady() {
		return serialRead(), true
	}
	irqs &^= irqSerial
	return 0, false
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

func printException(code, pc, addr, extra uint64) {
	printText(exceptionLabel)
	printHex(code)
	printText(" PC=")
	printHex(pc)
	printText(addressLabel)
	printHex(addr)
	printText(extraLabel)
	printHex(extra)
}

func fault(code, pc, addr, extra uint64) {
	printText("\nKernel exception")
	printException(code, pc, addr, extra)
	put('\n')
	power(systemOff)
}
