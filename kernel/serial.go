//go:build baremetal

package main

// Real serial lines take 87 microseconds for a byte, and the kernel must not
// wait for them. Output goes to a queue, which the UART's interrupt empties.
const serialSize = 128 << 10

var serialQueue struct {
	buffer     *[serialSize]byte
	head, tail uint32
	waiting    bool // for the interrupt that says there is room
	broken     bool
}

// serialRoom is how many bytes the UART's FIFO surely takes. The kernel reads
// only once for each 16 whether it is empty, which every one has room for.
var serialRoom int

// serialWrite also shows the byte on a screen. QEMU's own machines have a line
// that takes everything at once.
func serialWrite(ch byte) {
	if queuesSerial() {
		showText(ch)
		queueSerial(ch)
		return
	}
	if serialRoom == 0 {
		for !serialEmpty() {
		}
		serialRoom = 16
	}
	serialRoom--
	serialSend(ch)
	showText(ch)
}

func queueSerial(ch byte) {
	q := &serialQueue
	if q.broken {
		return
	}
	const size = uint32(len(q.buffer))
	if q.tail-q.head == size {
		for start := counter(); q.tail-q.head == size; sendSerial() {
			if counter()-start > frequency()/10 {
				q.broken = true // the screen goes on without it
				return
			}
		}
	}
	q.buffer[q.tail%size] = ch
	q.tail++
}

// consoleRoom is how much a guest can print without waiting for the line.
func consoleRoom() int {
	q := &serialQueue
	if !queuesSerial() || q.broken {
		return 1 << 20
	}
	return max(0, len(q.buffer)-int(q.tail-q.head)-16<<10) // the kernel's share
}

func sendSerial() {
	q := &serialQueue
	for q.head != q.tail && !serialFull() {
		serialSend(q.buffer[q.head%uint32(len(q.buffer))])
		serialRoom-- // which only some UARTs look at
		q.head++
	}
	if waiting := q.head != q.tail; waiting != q.waiting {
		q.waiting = waiting
		serialNotify(waiting)
	}
}

// showConsole has the output so far arrive, before something takes long.
func showConsole() {
	if queuesSerial() || pixels.base != 0 {
		flushConsole()
	}
}

// stay ends the machine after a message, which would go with it from a screen.
func stay() {
	if keepsScreen() {
		flushConsole()
		for {
			waitIRQ()
		}
	}
	power(systemOff)
}

// flushConsole shows everything before the machine stops.
func flushConsole() {
	for drawScreen() {
	}
	q := &serialQueue
	for start := counter(); !q.broken && (q.head != q.tail || !serialIdle()) && counter()-start < 4*frequency(); {
		sendSerial()
	}
}
