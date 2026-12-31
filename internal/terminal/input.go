package terminal

// Termios is the 36-byte Linux TCGETS layout on both supported CPUs.
type Termios struct {
	Input, Output, Control, Local uint32
	Line                          byte
	Chars                         [19]byte
}

const (
	ignoreCR = 0x80
	crToNL   = 0x100
	nlToCR   = 0x40
	utf8     = 0x4000

	signals  = 1
	canon    = 2
	echo     = 8
	echoE    = 16
	echoK    = 32
	echoNL   = 64
	noFlush  = 128
	echoCtl  = 512
	echoKE   = 2048
	extended = 32768
)

const (
	intr = iota
	quit
	erase
	kill
	eof
	vtime
	vmin
	_
	_
	_
	susp
	eol
	_
	_
	wordErase
	literal
	eol2
)

// In canonical mode a read ends at the first completed line. Keep the
// boundaries in the ring so a change to the control keys cannot move them.
// EOF terminates a line without contributing a byte, even on an empty line.
const (
	lineEnd   = 1 << 8
	endFile   = 1 << 9
	inputSize = 4096
)

type Input struct {
	mode            Termios
	data            [inputSize]uint16
	head, end, tail uint64 // consumed, ready to read, typed
	quoted          bool
}

func (q *Input) Init(tty bool) {
	q.Flush()
	q.mode = Termios{}
	q.mode.Chars[vmin] = 1
	if tty {
		q.mode = Termios{
			Input:   crToNL | utf8,
			Output:  5,    // OPOST | ONLCR
			Control: 0xbf, // B38400 | CS8 | CREAD
			Local:   signals | canon | echo | echoE | echoK | echoCtl | echoKE | extended,
			Chars:   [19]byte{3, 28, 127, 21, 4, 0, 1, 0, 17, 19, 26, 0, 18, 15, 23, 22},
		}
	}
}

func (q *Input) Flush() {
	q.head, q.end, q.tail, q.quoted = 0, 0, 0, false
}

func (q *Input) Mode() Termios { return q.mode }

// CRLF reports whether OPOST and ONLCR are both enabled.
func (q *Input) CRLF() bool { return q.mode.Output&5 == 5 }

func (q *Input) Set(mode Termios) {
	if (q.mode.Local^mode.Local)&canon != 0 {
		// Make existing input available immediately in either direction.
		// A pending EOF is a delimiter, never a NUL in a raw byte stream.
		to := q.head
		for i := q.head; i < q.tail; i++ {
			if ch := q.data[i%inputSize]; ch&endFile == 0 {
				q.data[to%inputSize] = ch & 255
				to++
			}
		}
		if mode.Local&canon != 0 && to != q.head {
			q.data[(to-1)%inputSize] |= lineEnd
		}
		q.end, q.tail, q.quoted = to, to, false
	}
	q.mode = mode
}

func (q *Input) Space() uint64 { return uint64(len(q.data)) - (q.tail - q.head) }

// Available counts the bytes reported by FIONREAD. An empty EOF makes
// the descriptor readable, but contributes nothing to this count.
func (q *Input) Available() uint64 {
	n := q.end - q.head
	if q.mode.Local&canon != 0 {
		for i := q.head; i < q.end; i++ {
			if q.data[i%inputSize]&endFile != 0 {
				n--
			}
		}
	}
	return n
}

// Pending includes EOF markers. Incomplete lines are invisible.
func (q *Input) Pending() uint64 { return q.end - q.head }

func (q *Input) Readable() bool {
	if q.mode.Local&canon == 0 && q.mode.Chars[vtime] == 0 {
		return q.Pending() >= max(1, uint64(q.mode.Chars[vmin]))
	}
	return q.Pending() != 0
}

// Wait returns whether a blocking read needs more input, and the timeout
// in tenths of a second. VMIN with VTIME starts the inter-byte timer only
// after the first byte. With VMIN zero the timer starts at read entry.
func (q *Input) Wait(size uint64) (bool, uint64) {
	n := q.Pending()
	if q.mode.Local&canon != 0 {
		return n == 0, 0
	}
	need, delay := min(size, uint64(q.mode.Chars[vmin])), uint64(q.mode.Chars[vtime])
	if need == 0 {
		return n == 0 && delay != 0, delay
	}
	if n == 0 {
		return true, 0
	}
	return n < need, delay
}

// Read copies at most one line, or any available bytes in raw mode.
func (q *Input) Read(dst []byte) (int, bool) {
	n := 0
	for q.head != q.end {
		ch := q.data[q.head%inputSize]
		if ch&endFile != 0 {
			q.head++
			return n, true
		}
		if n == len(dst) {
			break
		}
		dst[n] = byte(ch)
		q.head++
		n++
		if ch&lineEnd != 0 {
			return n, true
		}
	}
	return n, q.head == q.end
}

func (q *Input) caret(ch byte) bool {
	return q.mode.Local&echoCtl != 0 && (ch < 32 && ch != '\t' && ch != '\n' || ch == 127)
}

func (q *Input) show(ch byte, out func(byte)) {
	if q.caret(ch) {
		out('^')
		ch ^= 64
	}
	out(ch)
}

func (q *Input) backspace(out func(byte)) {
	for q.tail > q.end {
		q.tail--
		ch := byte(q.data[q.tail%inputSize])
		if q.mode.Input&utf8 != 0 && ch&0xc0 == 0x80 {
			continue
		}
		if q.mode.Local&(echo|echoE) == echo|echoE {
			width := 1
			if q.caret(ch) {
				width++
			}
			for range width {
				out('\b')
				out(' ')
				out('\b')
			}
		}
		break
	}
}

func (q *Input) signal(ch byte) byte {
	if q.mode.Local&signals != 0 && ch != 0 {
		switch ch {
		case q.mode.Chars[intr]:
			return 2
		case q.mode.Chars[quit]:
			return 3
		case q.mode.Chars[susp]:
			return 20
		}
	}
	return 0
}

// Accepts says whether Put has room for a byte. One that sends a signal
// needs none, so it reaches a program that has stopped reading.
func (q *Input) Accepts(ch byte) bool { return q.Space() != 0 || !q.quoted && q.signal(ch) != 0 }

// Put accepts a byte from the serial console or the remote terminal.
// It returns the signal for the foreground group, if any.
func (q *Input) Put(ch byte, out func(byte)) byte {
	m := &q.mode
	cooked := m.Local&canon != 0
	c := uint16(ch)
	if !q.quoted {
		if ch == '\r' {
			if m.Input&ignoreCR != 0 {
				return 0
			}
			if m.Input&crToNL != 0 {
				c, ch = '\n', '\n'
			}
		} else if ch == '\n' && m.Input&nlToCR != 0 {
			c, ch = '\r', '\r'
		}
		if sig := q.signal(ch); sig != 0 {
			if m.Local&noFlush == 0 {
				q.Flush()
			}
			if m.Local&echo != 0 {
				q.show(ch, out)
			}
			return sig
		}
		if cooked {
			switch {
			case ch == '\n' || ch != 0 && (ch == m.Chars[eol] || m.Local&extended != 0 && ch == m.Chars[eol2]):
				c |= lineEnd
			case ch != 0 && ch == m.Chars[eof]:
				c = endFile
			case ch != 0 && ch == m.Chars[erase]:
				q.backspace(out)
				return 0
			case ch != 0 && ch == m.Chars[kill]:
				if m.Local&echoKE != 0 {
					for q.tail > q.end {
						q.backspace(out)
					}
				} else {
					q.tail = q.end
					if m.Local&(echo|echoK) == echo|echoK {
						out('\n')
					}
				}
				return 0
			case ch != 0 && m.Local&extended != 0 && ch == m.Chars[wordErase]:
				word := false
				for q.tail > q.end {
					b := byte(q.data[(q.tail-1)%inputSize])
					if b == ' ' || b == '\t' {
						if word {
							break
						}
					} else {
						word = true
					}
					q.backspace(out)
				}
				return 0
			case ch != 0 && m.Local&extended != 0 && ch == m.Chars[literal]:
				q.quoted = true
				return 0
			}
		}
	}
	q.quoted = false
	// Even a full canonical line must still be able to accept Enter.
	if q.Space() == 0 || cooked && c < 256 && q.Space() == 1 {
		return 0
	}
	if c != endFile && (m.Local&echo != 0 || cooked && ch == '\n' && m.Local&echoNL != 0) {
		q.show(ch, out)
	}
	q.data[q.tail%inputSize] = c
	q.tail++
	if !cooked || c >= 256 {
		q.end = q.tail
	}
	return 0
}
