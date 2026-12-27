//go:build baremetal

package main

func load32(addr uintptr) uint32
func store32(addr uintptr, value uint32)
func barrier()
func waitIRQ()
func counter() uint64

var sentCR bool

// attached is the guest that has the console. Without one it is the shell's.
// foreground is a utility that the shell waits for.
var attached, foreground *process

// redirect receives kernel messages about a process that may not have the
// console.
var redirect *process

const (
	keyInterrupt = 3  // Ctrl-C stops a utility
	keyDetach    = 20 // Ctrl-T returns to the shell
	keyStop      = 29 // Ctrl-] ends a guest, whatever Linux does with its line
)

// Keep bytes for the next shell command, including piped command lines
// that arrive during a download.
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

// typed says whether the shell has input to handle.
func typed() bool {
	return attached == nil && foreground == nil && pendingInput.head != pendingInput.tail
}

// get waits for the shell's next byte and runs the guests meanwhile.
func get() byte {
	for !typed() {
		step()
	}
	q := &pendingInput
	ch := q.buf[q.head%uint64(len(q.buf))]
	q.head++
	return ch
}

func serviceConsole() {
	for {
		ch, ok := serialInput()
		if !ok {
			return
		}
		route(ch)
	}
}

// route hands input to whom it is for, also during guest startup.
func route(ch byte) {
	p := attached
	if hostTarget && ch != 0 && hdmi.panel.mode == firstPrompt {
		hdmi.panel.mode = compact
		screen.Changed = true
	}
	switch {
	case foreground != nil && ch == keyInterrupt:
		pendingInput.head = pendingInput.tail
		printText("^C\n")
		foreground.exited, foreground.exitCode = true, 130
	case p == nil || foreground != nil:
		queueInput(ch)
	case ch == 0 && p.hostShell() && p.logged == 0:
		// Ignore a leading UART NUL before the local shell's first
		// output. Otherwise the line discipline echoes ^@ at boot.
		return
	case ch == keyStop && !p.asks:
		if p.hostShell() {
			p.host.returnHome = false // explicit request for recovery
		} else {
			printText("\nGuest stopped.\n")
		}
		p.exited, p.exitCode = true, endedStopped
		p.kick()
	case ch == keyDetach && !p.asks && !p.hostShell():
		attached = nil
		printText("\nDetached from process ")
		printNumber(uint64(p.slot + 1))
		printText(".\n")
		console.Prompt()
	default:
		if p.hostShell() && !p.exited && ch != 0 && pixels.base != 0 {
			p.host.returnHome = true
		}
		p.consoleByte(ch)
		p.kick()
	}
}

// attach gives a guest the console, with what was typed after the command.
func (p *process) attach() {
	attached = p
	q := &pendingInput
	for n := q.tail - q.head; n != 0 && q.head != q.tail; n-- {
		ch := q.buf[q.head%uint64(len(q.buf))]
		q.head++
		route(ch)
	}
}

// Keep unread bytes in the log until the foreground launcher takes them.
func (p *process) consoleLimit(n uint64) uint64 {
	if attached == p {
		n = min(n, uint64(consoleRoom()/2))
	}
	if hostTarget && p.streaming {
		n = min(n, consoleOutput-min(consoleOutput, p.logged-p.delivered))
	}
	return n
}

// Keep one stream bit per byte so foreground commands can pipe guest
// output without sending the launcher's progress reports down the pipe.
type consoleErrors [consoleOutput / 64]uint64

func (e *consoleErrors) at(pos uint64) uint64 {
	return e[pos%consoleOutput/64] >> (pos % 64) & 1
}

func (p *process) emit(ch byte) {
	p.emitStream(ch, false)
}

// emitStream writes to a guest's console, and to the real one if it has that.
func (p *process) emitStream(ch byte, diagnostic bool) {
	if s := p.host; s != nil && s.owner != 0 {
		if s.room() >= 2 {
			if ch == '\n' && p.input.CRLF() {
				s.emit('\r', false)
			}
			s.emit(ch, false)
		}
		return
	}
	if hostTarget && p.streaming {
		word := &p.diagnostics[p.logged%consoleOutput/64]
		mask := uint64(1) << (p.logged % 64)
		if diagnostic {
			*word |= mask
		} else {
			*word &^= mask
		}
	}
	p.log[p.logged%consoleOutput] = ch
	p.logged++
	if attached == p {
		if ch == '\n' && p.native() && !p.input.CRLF() {
			serialByte(ch)
		} else {
			serialPut(ch)
		}
	}
}

func put(ch byte) {
	if capture.active && thisCPU().index == 0 {
		if capture.size < len(remote.output) {
			remote.output[capture.size] = ch
			capture.size++
		}
	} else if redirect != nil && !redirect.tool {
		redirect.emit(ch)
	} else {
		serialPut(ch)
	}
}

func serialPut(ch byte) {
	if ch == '\n' && !sentCR {
		serialPut('\r')
	}
	serialByte(ch)
}

func serialByte(ch byte) {
	serialWrite(ch)
	tail.Put(ch)
	sentCR = ch == '\r'
}

// serialInput reads a byte that the UART's interrupt announced.
func serialInput() (byte, bool) {
	c := thisCPU()
	if c.irqs&irqSerial == 0 {
		return 0, false
	}
	if serialReady() {
		return serialRead(), true
	}
	c.irqs &^= irqSerial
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
