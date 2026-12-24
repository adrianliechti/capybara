package netstack

// TCP supports active opens, listeners and single-client LAN listeners.
// RX keeps out-of-order data in the receive ring. Only contiguous bytes
// reach a reader and advance the cumulative ACK.
// TX retains bytes until acknowledged. We advertise no SACK. The window counts
// units of 4 bytes if both ends can do that. To a client that cannot, some
// large servers first send an empty segment and wait for the answer.
const (
	windowShift = 2
	plainWindow = 65535 // the largest without that

	synSent     = 1
	established = 2
	listening   = 3
	synReceived = 4
	knocking    = 5 // a SYN that nobody has answered, see TakeRest
	fin         = 1
	syn         = 2
	rst         = 4
	psh         = 8
	ack         = 16
)

type tcp struct {
	keep                         KeepAlive
	probes                       int32
	probeAt                      uint64
	state                        byte
	readClosed, ephemeral, abort bool
	pair                         int // index plus one of a loopback peer
	unix                         byte
	listener                     *Socket // only while queued for Unix accept
	reassembly
	duplicates                               byte
	passive, pending                         bool
	backlog                                  int    // of a listener
	deferAccept                              int32  // seconds to wait for data
	queuedAt                                 uint64 // when the handshake completed
	retransmits                              uint32
	seq, next                                uint32 // first unacknowledged TX byte, next expected RX byte
	window, advertised, mss, cwnd            int
	scaled                                   bool // both windows count larger units
	peerShift                                byte // of the other end's unit
	txHead, txLen, sent                      int
	eof, shutdown, finSent, finAcked, closed bool
	timer, rto, expires                      uint64
	retries                                  int
}

func (s *Stack) startTCP(c *Socket, flags byte) {
	s.sequence += 65537
	c.seq = s.sequence + uint32(s.now)*250
	c.rto, c.timer = 500, s.now+500
	s.segment(c, flags, c.seq, 0, 0)
}

// answer opens a connection whose listener wanted to decide on it.
func (s *Stack) answer(c *Socket) {
	if c.proto == TCP && c.state == knocking {
		c.state = synReceived
		s.startTCP(c, syn|ack)
	}
}

func (c *Socket) txNext() uint32 {
	next := c.seq + uint32(c.sent)
	if c.finSent && !c.finAcked {
		next++
	}
	return next
}

// room is the window to advertise.
func (c *Socket) room() int {
	free := len(c.rx) - c.used
	if !c.scaled {
		return min(free, plainWindow)
	}
	return free >> windowShift << windowShift
}

func (s *Stack) segment(c *Socket, flags byte, seq uint32, offset, size int) {
	h := 20
	offer := flags == syn || flags&syn != 0 && c.scaled
	if flags&syn != 0 {
		h += 4
	}
	if offer {
		h += 4
	}
	p := s.payload(h + size)
	clear(p[:h])
	put16(p, c.port)
	put16(p[2:], c.peer.Port)
	put32(p[4:], seq)
	put32(p[8:], c.next)
	p[12], p[13] = byte(h/4)<<4, flags
	c.advertised = c.room()
	switch {
	case flags&syn != 0: // which always counts bytes
		c.advertised = min(c.advertised, plainWindow)
		put16(p[14:], uint16(c.advertised))
		p[20], p[21] = 2, 4 // MSS
		put16(p[22:], MTU-40)
	case c.scaled:
		put16(p[14:], uint16(c.advertised>>windowShift))
	default:
		put16(p[14:], uint16(c.advertised))
	}
	if offer {
		p[24], p[25], p[26], p[27] = 1, 3, 3, windowShift
	}
	if size > 0 {
		start := (c.txHead + offset) % len(c.tx)
		n := copy(p[h:], c.tx[start:])
		copy(p[h+n:], c.tx[:])
	}
	put16(p[16:], checksum(p, pseudo(s.Address, c.peer.IP, TCP, len(p))))
	s.output(c.peer.IP, TCP, len(p))
}

// refuse tells the other end that there is no such connection, maybe because
// this machine started again. Or it would try for minutes before it opens
// another one. A SYN to a closed port gets no answer.
func (s *Stack) refuse(port uint16, peer Endpoint, seq uint32) {
	p := s.payload(20)
	clear(p)
	put16(p, port)
	put16(p[2:], peer.Port)
	put32(p[4:], seq)
	p[12], p[13] = 5<<4, rst
	put16(p[16:], checksum(p, pseudo(s.Address, peer.IP, TCP, len(p))))
	s.output(peer.IP, TCP, len(p))
}

func (s *Stack) acknowledge(c *Socket) {
	s.segment(c, ack, c.txNext(), 0, 0)
}

func (s *Stack) writeTCP(c *Socket, data []byte) (int, int) {
	if c.state == knocking || c.state == synReceived {
		s.answer(c)
		return 0, Again
	}
	if c.state != established {
		return 0, NotConnected
	}
	if c.shutdown {
		return 0, BrokenPipe
	}
	n := min(len(c.tx)-c.txLen, len(data))
	if n == 0 && len(data) != 0 {
		return 0, Again
	}
	tail := (c.txHead + c.txLen) % len(c.tx)
	first := copy(c.tx[tail:], data[:n])
	copy(c.tx[:], data[first:n])
	c.txLen += n
	s.flushTCP(c)
	return n, 0
}

func (s *Stack) flushTCP(c *Socket) {
	limit := min(c.window, c.cwnd)
	for c.sent < min(c.txLen, limit) {
		n := min(c.mss, limit-c.sent, c.txLen-c.sent)
		s.segment(c, ack|psh, c.txNext(), c.sent, n)
		c.sent += n
	}
	if c.shutdown && !c.finSent && c.sent == c.txLen && c.sent < limit {
		s.segment(c, ack|fin, c.txNext(), 0, 0)
		c.finSent = true
	}
	if c.timer == 0 && (c.txLen != 0 || c.shutdown && !c.finAcked) {
		c.timer = s.now + c.rto
	}
}

func (s *Stack) tickTCP(c *Socket) {
	if c.keep.Enabled && c.timer == 0 {
		s.keepAlive(c)
	}
	if c.pending && c.err != 0 {
		c.proto = 0
		return
	}
	if c.closed && (c.err != 0 || c.eof && c.finAcked || s.now >= c.expires) {
		c.proto = 0
		return
	}
	if c.err != 0 || c.timer == 0 || s.now < c.timer {
		return
	}
	if c.state == knocking || c.state == synReceived && c.retries >= 3 {
		s.giveUp(c, TimedOut) // release the listener after an incomplete handshake
		return
	}
	if c.retries >= 6 {
		c.err = TimedOut
		return
	}
	s.Retransmits++
	c.retransmits++
	c.retries++
	c.duplicates = 0
	c.rto = min(4000, c.rto*2)
	c.timer = s.now + c.rto
	c.cwnd = c.mss
	switch {
	case c.state == synSent:
		s.segment(c, syn, c.seq, 0, 0)
	case c.state == synReceived:
		s.segment(c, syn|ack, c.seq, 0, 0)
	case c.txLen != 0:
		if c.sent == 0 {
			c.sent = 1 // probe a zero window
		}
		s.segment(c, ack|psh, c.seq, 0, min(c.mss, c.sent))
	case c.finSent && !c.finAcked:
		s.segment(c, ack|fin, c.seq, 0, 0)
	default:
		s.acknowledge(c)
	}
}

// giveUp ends a connection that never opened. Only a program that has it
// needs to know why.
func (s *Stack) giveUp(c *Socket, err int) {
	if c.pending {
		c.proto = 0
	} else {
		c.err = err
	}
}

// A listener shares its port with the accepted socket. Always match the
// full tuple first, even for a closed socket draining its last bytes.
func (s *Stack) lookupTCP(port uint16, peer Endpoint) *Socket {
	var listener *Socket
	for i := range s.sockets[:s.top] {
		c := &s.sockets[i]
		if c.proto != TCP || c.bound == Loopback {
			continue
		}
		if c.port == port && c.peer == peer {
			return c
		}
		if c.state == listening && (c.port == port || c.rest && listener == nil) {
			listener = c
		}
	}
	if listener == nil || s.full(listener) {
		return nil
	}
	return listener
}

func (s *Stack) full(listener *Socket) bool {
	waiting, connections := 0, 0
	for i := range s.sockets[:s.top] {
		if c := &s.sockets[i]; c.from(listener) {
			connections++
			if c.pending {
				waiting++
			}
		}
	}
	return waiting >= listener.backlog || connections >= len(s.sockets)/2
}

// takeOptions reads what the other end can do from its SYN.
func (c *Socket) takeOptions(options []byte) {
	c.mss, c.scaled, c.peerShift = 536, false, 0
	for len(options) > 0 && options[0] != 0 {
		if options[0] == 1 {
			options = options[1:]
			continue
		}
		if len(options) < 2 || options[1] < 2 || int(options[1]) > len(options) {
			return
		}
		switch {
		case options[0] == 2 && options[1] == 4:
			c.mss = min(MTU-40, max(64, int(u16(options[2:]))))
		case options[0] == 3 && options[1] == 3:
			c.scaled, c.peerShift = true, min(options[2], 14)
		}
		options = options[options[1]:]
	}
}

func (s *Stack) inputTCP(src IP, b []byte) bool {
	if len(b) < 20 || checksum(b, pseudo(src, s.Address, TCP, len(b))) != 0 {
		return false
	}
	h := int(b[12]>>4) * 4
	if h < 20 || h > len(b) {
		return false
	}
	peer := Endpoint{src, u16(b)}
	c := s.lookupTCP(u16(b[2:]), peer)
	seq, a, flags := u32(b[4:]), u32(b[8:]), b[13]
	if (c == nil || c.state == listening) && flags&(ack|rst) == ack {
		s.refuse(u16(b[2:]), peer, a)
		return false
	}
	if c == nil || c.err != 0 {
		return false
	}
	switch c.state {
	case listening:
		if flags&(syn|ack|rst|fin) != syn || peer.Port == 0 {
			return false
		}
		i, err := s.OpenIn(TCP, c.scope)
		if err != 0 {
			return false
		}
		child := &s.sockets[i]
		child.keep = c.keep
		child.port, child.peer, child.rest, child.bound = u16(b[2:]), peer, c.rest, c.bound
		child.state, child.passive, child.pending = knocking, true, true
		child.next = seq + 1
		child.takeOptions(b[20:h])
		if child.timer = s.now + 30000; !child.rest {
			s.answer(child)
		}
		return true
	case knocking: // The other end repeats its SYN.
		if flags&rst != 0 && seq == c.next {
			s.giveUp(c, ResetByPeer)
		}
		return true
	case synReceived:
		if flags&rst != 0 {
			if seq == c.next {
				s.giveUp(c, ResetByPeer)
			}
			return true
		}
		if flags&(syn|ack|fin) == syn && seq+1 == c.next {
			s.segment(c, syn|ack, c.seq, 0, 0)
			return true
		}
		if flags&(syn|ack) != ack || seq != c.next || a != c.seq+1 {
			return false
		}
		c.seq, c.cwnd = a, 4*c.mss
		c.state, c.timer, c.rto, c.retries = established, 0, 500, 0
		c.queuedAt = s.now
		// The final ACK can carry both data and FIN.
	case synSent:
		if flags&ack != 0 && a != c.seq+1 {
			// The other end still has a connection of the same ports.
			if flags&rst == 0 {
				s.refuse(c.port, peer, a)
			}
			return false
		}
		if flags&ack == 0 {
			return false
		}
		if flags&rst != 0 {
			c.err = Refused
			return true
		}
		if flags&syn == 0 || flags&fin != 0 {
			return false
		}
		c.seq, c.next = a, seq+1
		c.takeOptions(b[20:h])
		c.cwnd, c.window = 4*c.mss, int(u16(b[14:]))
		c.state, c.timer, c.rto, c.retries = established, 0, 500, 0
		c.activeAt(s.now)
		s.acknowledge(c)
		return true
	}
	if flags&rst != 0 {
		// A Mac that has closed a connection answers what it still gets with
		// the number of its FIN, not the one after it.
		if seq == c.next || c.eof && seq == c.next-1 {
			c.err = ResetByPeer
		}
		return true
	}
	if flags&ack == 0 || flags&syn != 0 || int32(a-c.txNext()) > 0 {
		s.acknowledge(c)
		return false
	}

	if int32(seq-c.next) > 0 || int32(seq-c.next)+int32(len(b)-h) < 0 {
		// A gap does not let a segment change the transmit window. An empty
		// segment of the past asks whether our window is open again, or whether
		// this end is still there.
		c.receiveTCP(seq, b[h:], flags&fin != 0)
		s.acknowledge(c)
		return false
	}

	// Sequence numbers wrap modulo 2^32. Distances within either
	// window are small enough for a signed 32-bit comparison.
	if advanced := int32(a - c.seq); advanced >= 0 {
		if c.keep.Enabled {
			c.activeAt(s.now)
		}
		window := int(u16(b[14:])) << c.peerShift
		if advanced == 0 && c.sent > 0 && h == len(b) && flags == ack && c.window == window && window != 0 {
			// Three duplicate ACKs are evidence of a lost segment. Resend
			// the hole once without waiting for the retransmission timer.
			if c.duplicates < 3 {
				c.duplicates++
				if c.duplicates == 3 {
					s.Retransmits++
					c.retransmits++
					c.cwnd = max(2*c.mss, c.sent/2)
					c.timer = s.now + c.rto
					s.segment(c, ack|psh, c.seq, 0, min(c.sent, c.mss))
				}
			}
		} else {
			c.duplicates = 0
		}
		c.window = window
		if advanced > 0 {
			n := min(int(advanced), c.sent)
			if int(advanced) > n {
				c.finAcked = true
			}
			c.seq = a
			c.txHead = (c.txHead + n) % len(c.tx)
			c.txLen -= n
			c.sent -= n
			c.cwnd = min(len(c.tx), c.cwnd+min(n, c.mss))
			c.timer, c.rto, c.retries = 0, 500, 0
		}
	}

	data := b[h:]
	if len(data) != 0 || flags&fin != 0 {
		c.receiveTCP(seq, data, flags&fin != 0)
		s.acknowledge(c)
	}
	s.flushTCP(c)
	return true
}
