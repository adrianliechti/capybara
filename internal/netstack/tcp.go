package netstack

import "github.com/adrianliechti/capybara/internal/buffer"

// TCP supports active opens, listeners and single-client LAN listeners.
// RX keeps out-of-order data in the receive ring. Only contiguous bytes
// reach a reader and advance the cumulative ACK.
// TX retains bytes until cumulatively acknowledged. The window counts
// units of 64 bytes if both ends can do that. To a client that cannot, some
// large servers first send an empty segment and wait for the answer.
const (
	windowShift = 6
	plainWindow = 65535 // the largest without that
	initialRTO  = 500   // milliseconds
	maxRTO      = 4000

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
	keep    KeepAlive
	probeAt uint64
	probes  int32

	state, unix, duplicates, retries         byte
	peerShift                                byte // peer's window scale
	readClosed, ephemeral, abort             bool
	passive, pending, scaled, sack           bool
	triedBulk, repeatedLoss                  bool
	eof, shutdown, finSent, finAcked, closed bool

	pair     int     // index plus one of a loopback peer
	listener *Socket // only while queued for Unix accept
	reassembly
	deferAccept int32  // seconds to wait for data
	backlog     int    // of a listener
	queuedAt    uint64 // when the handshake completed
	retransmits uint32
	seq, next   uint32 // first unacknowledged TX byte, next expected RX byte

	delay                         uint32 // minimum RTT on a paced connection in microseconds
	readAt, readBytes             uint32 // start (milliseconds) and progress of the current receive sample
	window, advertised, mss, cwnd int
	linkWindow                    int // optional limit on a small controller
	txHead, txLen, sent           int
	rx, tx                        []byte
	nextSend                      uint64 // earliest paced send in microseconds

	recovering, threshold, credit int
	lossUntil                     uint64
	timer, rto, expires           uint64
	sentAt                        uint64 // microseconds at SYN or start of a timed flight
	baseRTO                       uint64
	timed                         int    // bytes left through the one being timed
	srtt, rttvar                  int    // microseconds
	repaired, reported            uint32 // offsets from the cumulative ACK during recovery
}

// Cache a count until the next poll, connection or new send queue.
// All active connections on the wire need room in a small NIC ring.
// Only paced senders share the measured delivery rate. Counting a
// receiver a second time here would throttle both ends of duplex I/O.
func (w *Switch) tcpShare() int {
	if w.share != 0 {
		return w.share
	}
	active := 0
	w.senders = 0
	for _, h := range w.hosts {
		if h == nil {
			continue
		}
		for i := range h.sockets[:h.top] {
			c := &h.sockets[i]
			if c.proto != TCP || c.err != 0 {
				continue
			}
			if c.delay != 0 && c.txLen != 0 {
				w.senders++
			}
			if c.linkWindow != 0 && (!c.closed || c.txLen != 0) {
				active++
			}
		}
	}
	w.share = max(MTU-40, w.LocalTCPBudget/max(1, active))
	return w.share
}

func (s *Stack) startTCP(c *Socket, flags byte) {
	if w := s.lan; w != nil && w.LocalTCPBudget > 0 && c.peer.IP&s.Mask == s.Address&s.Mask && !w.Has(c.peer.IP, s) {
		// Leave room for concurrent handshakes before the first data ACK.
		c.linkWindow = min(w.LocalTCPBudget, max(4096, w.LocalTCPBudget/16))
		w.share = 0
	}
	c.sentAt = s.tcpTime()
	s.sequence += 65537
	c.seq = s.sequence + uint32(s.now)*250
	c.baseRTO, c.rto, c.timer = initialRTO, initialRTO, s.now+initialRTO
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
	if c.linkWindow > 0 {
		free = min(free, c.linkWindow)
	}
	if !c.scaled {
		return min(free, plainWindow)
	}
	return free >> windowShift << windowShift
}

func (s *Stack) tcpHeader(c *Socket, flags byte, seq uint32, size int) int {
	if s.pendingACK == c && flags&ack != 0 {
		s.pendingACK = nil // also covered by a piggybacked ACK
	}
	h := 20
	offer := flags == syn || flags&syn != 0 && c.scaled
	if flags&syn != 0 {
		h += 4
	}
	if offer {
		h += 4
	}
	permit := flags == syn || flags&syn != 0 && c.sack
	if permit {
		h += 4
	} else if size == 0 && flags == ack && c.sack && c.count != 0 {
		// Only pure ACKs have room for SACK options. A data segment
		// without PSH can still fill the entire MTU.
		h += 4 + 8*min(int(c.count), 4)
	}
	p := s.payload(h)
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
	if permit {
		copy(p[h-4:h], []byte{1, 1, 4, 2}) // SACK permitted
	} else if flags == ack && h > 20 {
		c.writeSACK(p[20:h])
	}
	return h
}

func (s *Stack) segment(c *Socket, flags byte, seq uint32, offset, size int) {
	h := s.tcpHeader(c, flags, seq, size)
	p := s.payload(h + size)
	if s.lan != nil && s.lan.TCPOutput != nil && s.wireTCP(c, h, offset, size, false) {
		return
	}
	if size > 0 {
		start := (c.txHead + offset) % len(c.tx)
		n := buffer.Copy(p[h:], c.tx[start:])
		buffer.Copy(p[h+n:], c.tx[:])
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

// Once the normal send ring limits the congestion window, one busy
// sender can use a larger ring. Check once per burst. A connection
// closed by its application can still need its bytes for retransmission.
func (s *Stack) tryBulk(c *Socket) {
	c.triedBulk = true
	// A single sender on a short link can use the controller's share
	// without increasing the fixed memory reserved for every host.
	// Fall back to the shared ring if the bounded pool is full.
	if w := s.lan; c.delay == 0 && c.linkWindow != 0 && w.Buffers != nil && w.wireWindow(c) >= firstWindow {
		s.growSend(c)
		if len(c.tx) > len(c.ownTX) {
			return
		}
	}
	if s.bulk == nil {
		return
	}
	for i := range s.sockets[:s.top] {
		q := &s.sockets[i]
		if q != c && q.proto == TCP && q.txLen != 0 && q.err == 0 {
			return
		}
	}
	// Move the entire queue, including the unacknowledged prefix.
	n := buffer.Copy(s.bulk[:c.txLen], c.tx[c.txHead:])
	buffer.Copy(s.bulk[n:c.txLen], c.tx[:])
	c.tx, c.txHead = s.bulk[:], 0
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
	if len(data) > len(c.tx)-c.txLen && c.window > len(c.tx) {
		// Only expand an existing loan once the congestion window
		// can use it. Otherwise tryBulk handles the first loan.
		local := s.lan.segmented(c) && len(c.tx) >= firstWindow &&
			len(c.tx) < s.lan.wireWindow(c) && c.cwnd >= len(c.tx)*3/4
		paced := c.delay != 0 && len(c.tx) < maxWindow && c.cwnd >= len(c.tx)/2 &&
			s.lan.deliveryWindow(c) > len(c.tx)/2
		if local || paced {
			s.growSend(c)
		}
		if !c.triedBulk && len(c.tx) == len(c.ownTX) && c.cwnd >= len(c.tx) {
			s.tryBulk(c)
		}
	}
	n := min(len(c.tx)-c.txLen, len(data))
	if n == 0 && len(data) != 0 {
		return 0, Again
	}
	if c.delay != 0 && c.txLen == 0 {
		s.lan.share = 0
	}
	tail := (c.txHead + c.txLen) % len(c.tx)
	first := buffer.Copy(c.tx[tail:], data[:n])
	buffer.Copy(c.tx[:], data[first:n])
	c.txLen += n
	s.flushTCP(c)
	return n, 0
}

func (s *Stack) coalesce(c *Socket) bool {
	return s.lan != nil && s.lan.CoalesceTCP && c.scaled && c.linkWindow > 0 && c.delay == 0
}

func (s *Stack) flushTCP(c *Socket) {
	limit := min(c.window, c.cwnd)
	if c.linkWindow > 0 && c.txLen > 0 {
		limit = min(limit, s.lan.wireWindow(c))
	}
	before := c.sent
	end := min(c.txLen, limit)
	if c.delay != 0 && before < end {
		end = s.pace(c, end)
	}
	for c.sent < end {
		// A TSO group still spends the ordinary congestion and receive
		// window. Never combine repairs or a paced stream.
		left := end - c.sent
		if left > c.mss && c.delay == 0 && s.lan != nil && s.lan.Segments != nil {
			n := min(44*c.mss, left) // at most 64240 bytes with our MTU
			h := s.tcpHeader(c, ack|psh, c.txNext(), n)
			if s.wireTCP(c, h, c.sent, n, true) {
				c.sent += n
				continue
			}
		}
		n := min(c.mss, left)
		flags := byte(ack | psh)
		if left > n && s.coalesce(c) {
			// Push the last packet in this run, including short tails.
			flags = ack
		}
		s.segment(c, flags, c.txNext(), c.sent, n)
		c.sent += n
	}
	if c.sent > before && c.timed == 0 && c.recovering == 0 {
		c.sentAt, c.timed = s.tcpTime(), c.sent
	}
	if c.shutdown && !c.finSent && c.sent == c.txLen && c.sent < limit {
		s.segment(c, ack|fin, c.txNext(), 0, 0)
		c.finSent = true
	}
	if c.timer == 0 && (c.txLen != 0 || c.shutdown && !c.finAcked) {
		c.timer = s.now + c.rto
	}
}

// Time the last byte of one batch per flight. Retransmitting cancels
// the measurement because the ACK could be for either transmission.
func (c *Socket) measureRTT(n int, now uint64) {
	if c.timed == 0 {
		return
	}
	c.timed = max(0, c.timed-n)
	if c.timed != 0 {
		return
	}
	// Handshakes can take longer than the shortest data RTT.
	r := int(max(1, now-c.sentAt))
	if c.delay != 0 {
		// A scheduling pause during the handshake can put a short
		// connection on the paced path. Require a fresh data sample
		// and a prior smoothed RTT below half the entry threshold.
		if now > c.sentAt && r < minDelay/2 && c.srtt > 0 && c.srtt < minDelay/2 {
			c.delay, c.nextSend = 0, 0
		} else if r < int(c.delay) {
			c.delay = uint32(max(1000, r))
		}
	}
	if c.srtt == 0 {
		c.srtt, c.rttvar = r, r/2
	} else {
		diff := max(c.srtt-r, r-c.srtt)
		c.rttvar = (3*c.rttvar + diff) / 4
		c.srtt = (7*c.srtt + r) / 8
	}
	// During slow start, the queue can double before the average
	// catches up. Allow twice the latest sample within our timer bounds.
	us := max(2*r, c.srtt+4*c.rttvar)
	c.baseRTO = min(maxRTO, max(initialRTO, uint64(us+999)/1000))
}

// A loss cuts the sending rate once per flight. Count outstanding
// bytes at that point, excluding FIN and any data sent during recovery.
// The count works across both sequence number and ring wraparound.
func (c *Socket) loss(now uint64) {
	c.timed = 0
	c.threshold = max(2*c.mss, c.sent/2)
	c.recovering, c.credit = c.sent, 0
	c.repaired, c.reported = 0, 0
	c.repeatedLoss, c.lossUntil = now < c.lossUntil, now+initialRTO
}

// Grow by at most one segment per ACK in slow start. After a loss,
// grow by one segment per window of acknowledged data. On a short
// link parallel senders can fill the same queue again within 500 ms.
// Only then slow the increase to one segment per eight windows.
func (c *Socket) growWindow(n int, now uint64) {
	if n == 0 || c.cwnd >= len(c.tx) {
		return
	}
	if c.threshold == 0 || c.cwnd < c.threshold {
		c.cwnd = min(len(c.tx), c.cwnd+min(n, c.mss))
		return
	}
	target := c.cwnd
	if c.repeatedLoss && now < c.lossUntil {
		target *= 8
	}
	c.credit += n
	if c.credit >= target {
		c.credit %= target
		c.cwnd = min(len(c.tx), c.cwnd+c.mss)
	}
}

// A partial ACK during recovery identifies the next hole (RFC 6582).
// A repair already sent in response to a selective ACK is still in
// flight. Never release its data before the cumulative ACK arrives.
func (s *Stack) repairTCP(c *Socket) {
	if c.window == 0 || c.recovering == 0 || c.repaired != 0 {
		return
	}
	n := min(c.mss, c.recovering, c.window)
	if c.sack {
		c.repaired = uint32(n)
	}
	s.retransmit(c, 0, n)
}

func (s *Stack) retransmit(c *Socket, offset, size int) {
	s.Retransmits++
	c.retransmits++
	c.timer = s.now + c.rto
	s.segment(c, ack|psh, c.seq+uint32(offset), offset, size)
}

func (s *Stack) tickTCP(c *Socket) {
	if c.keep.Enabled && c.timer == 0 {
		s.keepAlive(c)
	}
	if c.pending && c.err != 0 {
		s.recycle(c)
		return
	}
	if c.closed && (c.err != 0 || c.eof && c.finAcked || s.now >= c.expires) {
		s.recycle(c)
		return
	}
	if c.nextSend != 0 && c.err == 0 && c.sent < c.txLen {
		s.flushTCP(c)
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
	c.repaired, c.reported = 0, 0
	c.rto = min(maxRTO, c.rto*2)
	c.timer = s.now + c.rto
	switch {
	case c.state == synSent:
		s.segment(c, syn, c.seq, 0, 0)
	case c.state == synReceived:
		s.segment(c, syn|ack, c.seq, 0, 0)
	case c.txLen != 0 && c.window == 0:
		// Probe without reducing the congestion window. The peer may
		// accept the byte or reopen its window without acknowledging it.
		c.timed = 0
		c.sent = max(1, c.sent)
		if c.recovering == 0 {
			c.recovering = c.sent
		}
		s.segment(c, ack|psh, c.seq, 0, 1)
	case c.txLen != 0:
		c.loss(s.now)
		c.cwnd = c.mss
		s.segment(c, ack|psh, c.seq, 0, min(c.mss, c.sent, c.window))
	case c.finSent && !c.finAcked:
		s.segment(c, ack|fin, c.seq, 0, 0)
	default:
		// Only FIN is waiting for space. An in-window ACK would
		// elicit no reply if the peer's window update was lost.
		s.segment(c, ack, c.seq-1, 0, 0)
	}
}

// giveUp ends a connection that never opened. Only a program that has it
// needs to know why.
func (s *Stack) giveUp(c *Socket, err int) {
	if c.pending {
		s.recycle(c)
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
	c.mss, c.scaled, c.peerShift, c.sack = 536, false, 0, false
	for len(options) > 0 {
		var opt []byte
		opt, options = nextOption(options)
		switch {
		case len(opt) == 4 && opt[0] == 2:
			c.mss = min(MTU-40, max(64, int(u16(opt[2:]))))
		case len(opt) == 3 && opt[0] == 3:
			c.scaled, c.peerShift = true, min(opt[2], 14)
		case len(opt) == 2 && opt[0] == 4:
			c.sack = true
		}
	}
}

func (s *Stack) inputTCP(src IP, b []byte) bool { return s.receiveTCP(src, b, false) }

func (s *Stack) receiveTCP(src IP, b []byte, checked bool) bool {
	if len(b) < 20 || !checked && checksum(b, pseudo(src, s.Address, TCP, len(b))) != 0 {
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
		s.observePath(c)
		c.state, c.timer, c.rto, c.retries = established, 0, initialRTO, 0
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
		s.observePath(c)
		c.state, c.timer, c.rto, c.retries = established, 0, initialRTO, 0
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
	// Preserve the duplicate ACK for a gap or a retransmission. First
	// acknowledge the preceding in-order data, then report the gap.
	if s.pendingACK == c && seq != c.next {
		s.acknowledge(c)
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
		previous := c.window
		c.window = window
		if advanced == 0 && c.recovering != 0 && c.sack && h > 20 && h == len(b) && flags == ack {
			s.repairSACK(c, b[20:h])
		}
		if advanced == 0 && c.sent > 0 && c.recovering == 0 && h == len(b) && flags == ack && previous == window && window != 0 {
			// Three duplicate ACKs are evidence of a lost segment. Resend
			// the hole once without waiting for the retransmission timer.
			c.duplicates++
			if c.duplicates == 3 {
				c.loss(s.now)
				c.cwnd = c.threshold
				s.repairTCP(c)
			}
		} else {
			c.duplicates = 0
		}
		if advanced > 0 {
			n := min(int(advanced), c.sent)
			if int(advanced) > n {
				c.finAcked = true
			}
			c.seq = a
			c.txHead = (c.txHead + n) % len(c.tx)
			c.txLen -= n
			if c.txLen == 0 && (c.triedBulk || len(c.tx) > len(c.ownTX)) {
				s.releaseSend(c)
			}
			c.sent -= n
			if c.delay != 0 && c.recovering == 0 && n != 0 {
				s.lan.measureDelivery(n)
			}
			c.measureRTT(n, s.tcpTime())
			c.timer, c.rto, c.retries = 0, c.baseRTO, 0
			if c.recovering == 0 {
				c.growWindow(n, s.now)
			} else {
				c.recovering = max(0, c.recovering-n)
				c.repaired = uint32(max(0, int(c.repaired)-n))
				c.reported = uint32(max(0, int(c.reported)-n))
				s.repairTCP(c)
			}
		} else if previous == 0 && (c.txLen != 0 || c.shutdown && !c.finSent) {
			// A peer answering probes may keep its window closed. Keep
			// the backoff, but count only unanswered probes as failures.
			c.retries = 0
			if window != 0 {
				c.timer, c.rto = 0, c.baseRTO
				c.repaired, c.reported = 0, 0
				s.repairTCP(c)
			}
		}
	}

	data := b[h:]
	if len(data) != 0 || flags&fin != 0 {
		if c.delay != 0 && len(data) != 0 {
			s.lan.inboundAt = s.lan.micros
		}
		before := c.next
		// Only combine full in-order segments already in this batch.
		// Normally acknowledge every second segment. On a busy local
		// stream, a single cumulative ACK can cover a longer run.
		// EndInput flushes it before waiting for another frame.
		deferACK := s.lan != nil && s.lan.batch && c.delay == 0 &&
			seq == before && len(data) == MTU-40 && flags&^(ack|psh) == 0 && c.count == 0 && !c.hasFIN
		if deferACK {
			limit := 2
			if s.coalesce(c) && c.sent == 0 && h == 20 && c.advertised >= 12*(MTU-40) {
				limit = 16
				if flags&psh != 0 {
					limit = 1
				}
			}
			if s.pendingACK == nil {
				s.pendingCount = 0
			}
			deferACK = (s.pendingACK == nil || s.pendingACK == c) && s.pendingCount+1 < limit
		}
		c.receiveTCP(seq, data, flags&fin != 0)
		if c.linkWindow > 0 && c.next != before {
			// Grow by at most the amount received. If our share fell,
			// retire only whole advertised units to preserve the right edge.
			n := int(c.next - before)
			consumed := n
			if c.scaled {
				consumed = n >> windowShift << windowShift
			}
			share := s.lan.wireWindow(c)
			c.linkWindow = max(c.advertised-consumed, min(c.linkWindow+n, share))
		}
		if deferACK && c.next-before == uint32(len(data)) && c.room() >= 2*(MTU-40) {
			s.pendingACK = c
			s.pendingCount++
		} else {
			s.acknowledge(c)
		}
	}
	s.flushTCP(c)
	return true
}

// Only group packets on a resolved, external unicast route.
// Queued ARP packets and traffic between guests need software checksums.
func (s *Stack) wireTCP(c *Socket, header, offset, size int, group bool) bool {
	w := s.lan
	dst := c.peer.IP
	if !group && (w.count != 1 || w.hosts[0] != s) {
		return false
	}
	if !unicast(dst) || s.isBroadcast(dst) {
		return false
	}
	hop := dst
	if hop&s.Mask != s.Address&s.Mask {
		hop = s.Gateway
	}
	if hop == 0 {
		return false
	}
	for i := range s.neighbors {
		e := &s.neighbors[i]
		if e.ip == hop && e.expires > s.now && e.mac[0]&1 == 0 {
			if group && !w.external(s, e.mac) {
				return false
			}
			s.ethernet(e.mac, etherIP)
			ip := s.buildIP(dst, TCP, header+size)
			var a, b []byte
			if size > 0 {
				start := (c.txHead + offset) % len(c.tx)
				n := min(size, len(c.tx)-start)
				a, b = c.tx[start:start+n], c.tx[:size-n]
			}
			if group {
				put16(ip[10:], checksum(ip, 0))
				put16(s.payload(header)[16:], ^checksum(nil, pseudo(s.Address, dst, TCP, header+size)))
				if !w.Segments.SendSegments(s.frame[:34+header], a, b, c.mss) {
					return false
				}
				packets := (size + c.mss - 1) / c.mss
				s.nextID += uint16(packets - 1)
				s.Sent += uint64(packets)
				return true
			}
			if !w.TCPOutput.SendTCP(s.frame[:34+header], a, b) {
				return false
			}
			s.Sent++
			return true
		}
	}
	return false
}
