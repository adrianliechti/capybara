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
		q.head++
	}
	if waiting := q.head != q.tail; waiting != q.waiting {
		q.waiting = waiting
		serialNotify(waiting)
	}
}

// flushConsole shows everything before the machine stops.
func flushConsole() {
	// A slow disk operation may flush the serial line while another
	// CPU is presenting a frame. Leave that display to its owner.
	if pixels.base != 0 && !pixels.drawing && (window.owner == nil || dying != 0) {
		if pixels.restore || window.owner != nil {
			pixels.clear()
			pixels.restore = false
		}
		for drawScreen() {
		}
		pixels.present()
	}
	q := &serialQueue
	for start := counter(); !q.broken && (q.head != q.tail || !serialIdle()) && counter()-start < 4*frequency(); {
		sendSerial()
	}
}
