package netstack

import "github.com/adrianliechti/capybara/internal/buffer"

// Nonblocking socket operations return a positive Linux errno or zero.
// A socket number is internal to the stack, independent of the process FD.
const (
	MaxSockets       = 16 // enough for one program at a time, see Attach
	Again            = 11
	BadFD            = 9
	Invalid          = 22
	BrokenPipe       = 32
	TooLarge         = 90
	AddrInUse        = 98
	AddrNotAvailable = 99
	NetDown          = 100
	Unreachable      = 101
	ResetByPeer      = 104
	NoBuffer         = 105
	Connected        = 106
	NotConnected     = 107
	TimedOut         = 110
	Refused          = 111
	InProgress       = 115

	Readable   = 1
	Writable   = 4
	Error      = 8
	Hangup     = 16
	ReadClosed = 0x2000
)

type Endpoint struct {
	IP   IP
	Port uint16
}

// Socket is the state of a socket, with its buffers.
type Socket struct {
	proto      byte
	rest       bool // gets what no other socket takes, see TakeRest
	port       uint16
	bound      IP     // zero accepts both the interface and local traffic
	scope      uint32 // loopback namespace
	broadcast  bool
	peer       Endpoint
	err        int
	head, used int
	tcp
	ownRX [128 << 10]byte
	ownTX [32 << 10]byte
}

// RX is a byte ring for TCP and a queue of length-prefixed records for
// datagrams. No process buffer or network DMA descriptor is retained.
func (c *Socket) push(b []byte) {
	tail := (c.head + c.used) % len(c.rx)
	n := buffer.Copy(c.rx[tail:], b)
	buffer.Copy(c.rx[:], b[n:])
	c.used += len(b)
}

func (c *Socket) pop(dst []byte, n int) {
	dst = dst[:min(n, len(dst))]
	k := buffer.Copy(dst, c.rx[c.head:])
	buffer.Copy(dst[k:], c.rx[:])
	c.head = (c.head + n) % len(c.rx)
	c.used -= n
}

func (s *Stack) Open(proto byte) (int, int) {
	return s.OpenIn(proto, 0)
}

// OpenIn keeps loopback private to a program and its children, even when
// several programs use the same interface.
func (s *Stack) OpenIn(proto byte, scope uint32) (int, int) {
	// Without an address, a program can already listen.
	if len(s.sockets) == 0 {
		return -1, NetDown
	}
	if proto != UDP && proto != TCP && proto != ICMP {
		return -1, Invalid
	}
	for i := range s.sockets {
		if s.sockets[i].proto == 0 {
			// The buffers keep what they had, which no one reads.
			c := &s.sockets[i]
			c.proto, c.port, c.peer, c.err, c.rest = proto, 0, Endpoint{}, 0, false
			c.bound, c.scope, c.broadcast = 0, scope, false
			c.head, c.used, c.tcp = 0, 0, tcp{rx: c.ownRX[:], tx: c.ownTX[:], keep: KeepAlive{Idle: 7200, Interval: 75, Count: 9}}
			s.top = max(s.top, i+1)
			return i, 0
		}
	}
	return -1, 24 // EMFILE
}

func (s *Stack) Valid(i int) bool {
	return i >= 0 && i < len(s.sockets) && s.sockets[i].proto != 0 && !s.sockets[i].closed
}

func (s *Stack) Bind(i int, local Endpoint) int {
	c := &s.sockets[i]
	if c.port != 0 {
		return Invalid
	}
	if c.rest {
		return 0
	}
	if local.IP != 0 && local.IP != s.Address && local.IP != Loopback {
		return AddrNotAvailable
	}
	for {
		port := local.Port
		if port == 0 {
			s.port |= 49152
			port = s.port
			s.port = (s.port + 1) | 49152
		}
		if (local.IP == Loopback || s.find(c.proto, port) == nil) &&
			(local.IP != 0 && local.IP != Loopback || s.localSocket(c.proto, c.scope, port) == nil) {
			c.port, c.bound, c.ephemeral = port, local.IP, local.Port == 0
			return 0
		}
		if local.Port != 0 {
			return AddrInUse
		}
	}
}

// TakeRest has a new socket get everything that is for a port without one of
// its own. A TCP socket then listens to all these ports. A connection that
// Accept returns is not open yet. The first Read or Write opens it, and Close
// refuses it. A UDP socket receives the port, as two bytes, in front of the
// data. To answer, open a socket at the port.
func (s *Stack) TakeRest(i int) int {
	c := &s.sockets[i]
	if c.port != 0 || c.proto == ICMP {
		return Invalid
	}
	if s.takesRest(c.proto) != nil {
		return AddrInUse
	}
	c.rest = true
	return 0
}

func (s *Stack) takesRest(proto byte) *Socket {
	for i := range s.sockets[:s.top] {
		if c := &s.sockets[i]; c.proto == proto && c.rest && !c.passive {
			return c
		}
	}
	return nil
}

func (s *Stack) find(proto byte, port uint16) *Socket {
	if port != 0 {
		for i := range s.sockets[:s.top] {
			c := &s.sockets[i]
			// Accepted connections share the port of their listener, and
			// must not prevent restarting it.
			if c.proto == proto && c.port == port && !c.passive && c.bound != Loopback {
				return c
			}
		}
	}
	return nil
}

// Listens tells whether a program accepts connections to a port.
func (s *Stack) Listens(port uint16) bool {
	c := s.find(TCP, port)
	return c != nil && c.state == listening
}

func (s *Stack) Local(i int) Endpoint {
	c := &s.sockets[i]
	if c.bound != 0 {
		return Endpoint{c.bound, c.port}
	}
	return Endpoint{s.Address, c.port}
}

func (s *Stack) Peer(i int) (Endpoint, int) {
	c := &s.sockets[i]
	if c.peer.IP == 0 || c.err != 0 || c.proto == TCP && c.state != established && !c.passive {
		return Endpoint{}, NotConnected
	}
	return c.peer, 0
}

// Listen accepts TCP connections from anywhere. Up to backlog of them wait
// for Accept. All connections of one listener take at most half the sockets.
func (s *Stack) Listen(i, backlog int) int {
	c := &s.sockets[i]
	if c.proto != TCP || c.state != 0 && c.state != listening {
		return Invalid
	}
	if c.port == 0 && c.unix == 0 {
		s.Bind(i, Endpoint{})
	}
	c.state, c.backlog = listening, min(max(backlog, 1), 16)
	return 0
}

// from says whether a connection came to a listener.
func (c *Socket) from(l *Socket) bool {
	if c.unix != 0 || l.unix != 0 {
		return c.proto == TCP && c.listener == l
	}
	return c.proto == TCP && c.passive && c.rest == l.rest && c.scope == l.scope &&
		(l.rest || c.port == l.port && (l.bound == 0 || c.bound == l.bound))
}

func (s *Stack) DeferAccept(i int) int32 { return s.sockets[i].deferAccept }

func (s *Stack) SetDeferAccept(i int, seconds int32) {
	s.sockets[i].deferAccept = max(seconds, 0)
}

// Both accept and poll wait for the first bytes, EOF or the listener's
// timeout. Still count a deferred connection against the backlog and
// return it to Close if no connection is ready.
func (s *Stack) pendingTCP(l *Socket) (found int, ready bool) {
	found = -1
	for i := range s.sockets[:s.top] {
		c := &s.sockets[i]
		if c.pending && c.from(l) {
			found = i
			if c.err == 0 && (c.state == knocking || c.state == established &&
				(c.used != 0 || c.eof || s.now-c.queuedAt >= uint64(l.deferAccept)*1000)) {
				return i, true
			}
		}
	}
	return found, false
}

func (s *Stack) Accept(i int) (int, int) {
	c := &s.sockets[i]
	if c.proto != TCP || c.state != listening {
		return -1, Invalid
	}
	j, ready := s.pendingTCP(c)
	if !ready {
		return -1, Again
	}
	s.sockets[j].pending, s.sockets[j].listener = false, nil
	return j, 0
}

func (s *Stack) Connect(i int, remote Endpoint) int {
	c := &s.sockets[i]
	if remote.IP == Loopback {
		return s.connectLocal(i, remote)
	}
	if c.bound == Loopback {
		return Unreachable
	}
	if !s.Up() {
		return NetDown
	}
	if err := s.checkDestination(c, remote.IP); err != 0 {
		return err
	}
	if remote.Port == 0 && c.proto != ICMP {
		return Unreachable
	}
	if c.port == 0 {
		s.Bind(i, Endpoint{})
	}
	if c.proto == TCP && c.state != 0 {
		return Connected
	}
	c.peer = remote
	if c.proto == TCP {
		c.state, c.mss = synSent, MTU-40
		s.startTCP(c, syn)
		return InProgress
	}
	return 0
}

func (s *Stack) Status(i int) int {
	return s.sockets[i].err
}

func (s *Stack) Protocol(i int) byte { return s.sockets[i].proto }

// TCPBufferSizes returns the current capacities in bytes, including any
// borrowed rings. Loopback sends go directly into the peer's receive ring.
func (s *Stack) TCPBufferSizes(i int) (send, receive int) {
	c := &s.sockets[i]
	if c.bound == Loopback && c.pair != 0 {
		return len(s.sockets[c.pair-1].rx), len(c.rx)
	}
	return len(c.tx), len(c.rx)
}

func (s *Stack) SetBroadcast(i int, on bool) { s.sockets[i].broadcast = on }
func (s *Stack) Broadcast(i int) bool        { return s.sockets[i].broadcast }

func (s *Stack) checkDestination(c *Socket, dst IP) int {
	if s.isBroadcast(dst) {
		if c.proto != UDP {
			return Unreachable
		}
		if !c.broadcast {
			return 13 // EACCES
		}
	} else if !unicast(dst) || dst == s.Address {
		return Unreachable
	}
	return 0
}

func (s *Stack) Stream(i int) bool {
	c := &s.sockets[i]
	return c.proto == TCP && c.unix != UnixPacket
}

func (s *Stack) Accepting(i int) bool { return s.sockets[i].state == listening }

// Available reports stream bytes or the size of the first datagram.
func (s *Stack) Available(i int) int {
	c := &s.sockets[i]
	if s.Stream(i) || c.used == 0 {
		return c.used
	}
	at := (c.head + 6) % len(c.rx)
	size := int(c.rx[at])<<8 | int(c.rx[(at+1)%len(c.rx)])
	if c.unix == UnixGram {
		at = (c.head + 4) % len(c.rx)
		size -= int(c.rx[at])<<8 | int(c.rx[(at+1)%len(c.rx)])
	}
	return size
}

func (s *Stack) Events(i int) uint32 {
	c := &s.sockets[i]
	if c.err != 0 {
		return Error | Hangup | Readable | Writable
	}
	var flags uint32
	if c.used > 0 {
		flags |= Readable
	}
	if c.proto != TCP {
		if c.unix == UnixGram && c.pair != 0 && s.sockets[c.pair-1].used+8 > len(c.rx) {
			return flags
		}
		return flags | Writable
	}
	if c.state == listening {
		if _, ready := s.pendingTCP(c); ready {
			return Readable
		}
		return 0
	}
	if c.state == established {
		if c.eof || c.readClosed {
			flags |= Readable | ReadClosed
			if c.shutdown {
				flags |= Hangup
			}
		}
		if c.bound == Loopback {
			minimum := 1
			if c.unix == UnixPacket {
				minimum = 8
			}
			if c.pair == 0 || c.shutdown || s.sockets[c.pair-1].used+minimum <= len(c.rx) {
				flags |= Writable
			}
		} else if c.txLen < len(c.tx) || c.shutdown {
			flags |= Writable
		}
	}
	return flags
}

func (s *Stack) Read(i int, dst []byte) (int, Endpoint, int) {
	return s.Receive(i, dst, false, false)
}

// Receive can inspect a message without consuming it and report the
// original length of a truncated datagram.
func (s *Stack) Receive(i int, dst []byte, peek, full bool) (int, Endpoint, int) {
	c := &s.sockets[i]
	if c.readClosed {
		return 0, c.peer, 0
	}
	head, used := c.head, c.used
	if c.used == 0 {
		if c.err != 0 {
			return 0, Endpoint{}, c.err
		}
		if c.eof || s.Stream(i) && len(dst) == 0 {
			return 0, c.peer, 0
		}
		s.answer(c)
		return 0, Endpoint{}, Again
	}
	if s.Stream(i) {
		n := min(c.used, len(dst))
		c.pop(dst, n)
		if peek {
			c.head, c.used = head, used
			return n, c.peer, 0
		}
		if n != 0 && (c.delay != 0 || s.lan.segmented(c)) {
			s.tuneReceive(c, n)
		}
		// Reopen a small or zero window immediately. Otherwise batch
		// window updates to avoid sending one ACK for every short read.
		if c.bound != Loopback && (c.room()-c.advertised >= c.mss || c.advertised < c.mss) {
			s.acknowledge(c)
		}
		return n, c.peer, 0
	}
	return c.readMessage(dst, nil, peek, full)
}

func (c *Socket) readMessage(dst, name []byte, peek, full bool) (int, Endpoint, int) {
	head, used := c.head, c.used
	var h [8]byte
	c.pop(h[:], 8)
	n := int(u16(h[6:]))
	if c.unix == UnixGram {
		size := int(u16(h[4:]))
		c.pop(name, size)
		n -= size
	}
	c.pop(dst, n)
	if peek {
		c.head, c.used = head, used
	}
	if !full {
		n = min(n, len(dst))
	}
	return n, Endpoint{IP(u32(h[:])), u16(h[4:])}, 0
}

func (s *Stack) Write(i int, data []byte, dst Endpoint) (int, int) {
	c := &s.sockets[i]
	if c.err != 0 {
		return 0, c.err
	}
	if c.unix == UnixGram {
		return s.SendUnixgram(i, -1, nil, data)
	}
	if c.proto == TCP {
		if c.bound == Loopback {
			return s.writeLocal(c, data)
		}
		return s.writeTCP(c, data)
	}
	if dst.IP == 0 {
		dst = c.peer
	}
	if dst.IP == Loopback {
		return s.sendLocal(i, dst, data)
	}
	if c.bound == Loopback {
		return 0, Unreachable
	}
	if !s.Up() {
		return 0, NetDown
	}
	if err := s.checkDestination(c, dst.IP); err != 0 {
		return 0, err
	}
	if c.port == 0 {
		s.Bind(i, Endpoint{})
	}
	if c.proto == ICMP {
		if len(data) < 8 || data[0] != 8 || data[1] != 0 {
			return 0, Invalid
		}
		if len(data) > MTU-20 {
			return 0, TooLarge
		}
		p := s.payload(len(data))
		copy(p, data)
		put16(p[2:], 0)
		put16(p[4:], c.port)
		put16(p[2:], checksum(p, 0))
		if !s.output(dst.IP, ICMP, len(p)) {
			return 0, NoBuffer
		}
	} else {
		if dst.Port == 0 {
			return 0, Invalid
		}
		if len(data) > MTU-28 {
			return 0, TooLarge
		}
		p := s.payload(8 + len(data))
		put16(p, c.port)
		put16(p[2:], dst.Port)
		put16(p[4:], uint16(len(p)))
		put16(p[6:], 0)
		copy(p[8:], data)
		sum := checksum(p, pseudo(s.Address, dst.IP, UDP, len(p)))
		if sum == 0 {
			sum = 0xffff
		}
		put16(p[6:], sum)
		if !s.output(dst.IP, UDP, len(p)) {
			return 0, NoBuffer
		}
	}
	return len(data), 0
}

// datagram queues what has arrived. Something else can go in front of it.
func (c *Socket) datagram(from Endpoint, front, data []byte) bool {
	size := len(front) + len(data)
	if c.peer.IP != 0 && c.peer != from || size > 65535 || size+8 > len(c.rx)-c.used {
		return false
	}
	var h [8]byte
	put32(h[:], uint32(from.IP))
	put16(h[4:], from.Port)
	put16(h[6:], uint16(size))
	c.push(h[:])
	c.push(front)
	c.push(data)
	return true
}

func (s *Stack) inputUDP(src, dst IP, data []byte) bool {
	if len(data) < 8 || int(u16(data[4:])) != len(data) ||
		u16(data[6:]) != 0 && checksum(data, pseudo(src, dst, UDP, len(data))) != 0 {
		return false
	}
	from := Endpoint{src, u16(data)}
	if c := s.find(UDP, u16(data[2:])); c != nil {
		return (c.bound == 0 || c.bound == dst) && c.datagram(from, nil, data[8:])
	}
	c := s.takesRest(UDP)
	return c != nil && c.datagram(from, data[2:4], data[8:])
}

func (s *Stack) inputICMP(src IP, data []byte) bool {
	if len(data) < 8 || checksum(data, 0) != 0 || data[1] != 0 {
		return false
	}
	switch data[0] {
	case 8: // echo request
		p := s.payload(len(data))
		copy(p, data)
		p[0] = 0
		put16(p[2:], 0)
		put16(p[2:], checksum(p, 0))
		return s.output(src, ICMP, len(p))
	case 0: // echo reply, demultiplex by kernel-assigned identifier
		c := s.find(ICMP, u16(data[4:]))
		return c != nil && c.datagram(Endpoint{IP: src}, nil, data)
	}
	return false
}

// CloseRead discards unread data while keeping the sequence space and
// the write half alive. Future incoming bytes still need acknowledging.
func (s *Stack) CloseRead(i int) int {
	c := &s.sockets[i]
	if c.proto != TCP || c.state != established || c.err != 0 {
		return NotConnected
	}
	c.readClosed = true
	c.pop(nil, c.used)
	if c.bound != Loopback {
		s.acknowledge(c)
	}
	return 0
}

// An unforwarded ephemeral listener on the shared stack is private.
// Delay that choice until listen, since bind(:0) is also used by dialers.
func (s *Stack) ListenLocal(i, backlog int) int {
	c := &s.sockets[i]
	if c.proto != TCP || c.bound != 0 || c.port != 0 && !c.ephemeral {
		return 13
	}
	if c.port == 0 {
		if err := s.Bind(i, Endpoint{IP: Loopback}); err != 0 {
			return err
		}
	}
	c.bound = Loopback
	return s.Listen(i, backlog)
}

func (s *Stack) Shutdown(i int) int {
	c := &s.sockets[i]
	if c.proto != TCP || c.state != established && (c.state != synReceived || c.pending) || c.err != 0 {
		return NotConnected
	}
	c.shutdown = true
	if c.bound == Loopback {
		if c.pair != 0 {
			s.sockets[c.pair-1].eof = true
		}
		return 0
	}
	s.flushTCP(c)
	return 0
}

// A zero linger interval requests a reset on the last close.
func (s *Stack) SetAbortive(i int, on bool) { s.sockets[i].abort = on }
func (s *Stack) Abortive(i int) bool        { return s.sockets[i].abort }

func (s *Stack) Close(i int) {
	c := &s.sockets[i]
	if c.proto == TCP && c.state == listening {
		for j, _ := s.pendingTCP(c); j >= 0; j, _ = s.pendingTCP(c) {
			s.disconnectLocal(&s.sockets[j])
			s.recycle(&s.sockets[j])
		}
	}
	if c.bound == Loopback {
		if c.unix == UnixGram {
			s.disconnectGram(i)
		} else {
			s.disconnectLocal(c)
		}
		s.recycle(c)
		return
	}
	if c.proto == TCP && c.state == knocking && c.err == 0 {
		s.segment(c, rst|ack, 0, 0, 0) // refused
	}
	if c.abort && c.proto == TCP && c.err == 0 && (c.state == established || c.state == synReceived) {
		s.segment(c, rst|ack, c.txNext(), 0, 0)
		s.recycle(c)
		return
	}
	if s.Shutdown(i) == 0 && !(c.eof && c.finAcked) {
		// The FD is no longer usable but queued bytes still need to be
		// sent, and FINs in either direction must be acknowledged.
		c.closed, c.expires = true, s.now+10000
	} else {
		s.recycle(c)
	}
}

// Reset releases all sockets, and tells the other ends of connections.
func (s *Stack) Reset() {
	for i := range s.sockets[:s.top] {
		if c := &s.sockets[i]; c.proto == TCP && c.bound != Loopback && c.err == 0 && (c.state == established || c.state == synReceived) {
			s.segment(c, rst|ack, c.txNext(), 0, 0)
		}
		s.recycle(&s.sockets[i])
	}
	for i := range s.pending {
		s.pending[i].hop = 0
	}
}
