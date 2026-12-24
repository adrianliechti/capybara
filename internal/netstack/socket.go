package netstack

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
	port       uint16
	peer       Endpoint
	err        int
	head, used int
	tcp
	rx [32768]byte
	tx [16384]byte
}

// RX is a byte ring for TCP and a queue of length-prefixed records for
// datagrams. No process buffer or network DMA descriptor is retained.
func (c *Socket) push(b []byte) {
	tail := (c.head + c.used) % len(c.rx)
	n := copy(c.rx[tail:], b)
	copy(c.rx[:], b[n:])
	c.used += len(b)
}

func (c *Socket) pop(dst []byte, n int) {
	dst = dst[:min(n, len(dst))]
	k := copy(dst, c.rx[c.head:])
	copy(dst[k:], c.rx[:])
	c.head = (c.head + n) % len(c.rx)
	c.used -= n
}

func (s *Stack) Open(proto byte) (int, int) {
	if !s.Up() {
		return -1, NetDown
	}
	if proto != UDP && proto != TCP && proto != ICMP {
		return -1, Invalid
	}
	for i := range s.sockets {
		if s.sockets[i].proto == 0 {
			// The buffers keep what they had, which no one reads.
			c := &s.sockets[i]
			c.proto, c.port, c.peer, c.err = proto, 0, Endpoint{}, 0
			c.head, c.used, c.tcp = 0, 0, tcp{}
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
	if local.IP != 0 && local.IP != s.Address {
		return AddrNotAvailable
	}
	for {
		port := local.Port
		if port == 0 {
			port = s.port
			s.port = (s.port + 1) | 49152
		}
		if s.find(c.proto, port) == nil {
			c.port = port
			return 0
		}
		if local.Port != 0 {
			return AddrInUse
		}
	}
}

func (s *Stack) find(proto byte, port uint16) *Socket {
	if port != 0 {
		for i := range s.sockets[:s.top] {
			c := &s.sockets[i]
			// Accepted connections share the port of their listener, and
			// must not prevent restarting it.
			if c.proto == proto && c.port == port && !c.passive {
				return c
			}
		}
	}
	return nil
}

func (s *Stack) Local(i int) Endpoint {
	return Endpoint{s.Address, s.sockets[i].port}
}

func (s *Stack) Peer(i int) (Endpoint, int) {
	c := &s.sockets[i]
	if c.peer.IP == 0 || c.err != 0 || c.proto == TCP && c.state != established {
		return Endpoint{}, NotConnected
	}
	return c.peer, 0
}

// ListenLocal accepts TCP connections from the interface's IPv4 subnet.
// A listener owns one connection at a time, including the handshake.
func (s *Stack) ListenLocal(i int) int {
	c := &s.sockets[i]
	if c.proto != TCP || c.port == 0 || c.state != 0 || s.Mask == 0 {
		return Invalid
	}
	c.state = listening
	return 0
}

// Listen accepts TCP connections from anywhere. Up to backlog of them wait
// for Accept. All connections of one listener take at most half the sockets.
func (s *Stack) Listen(i, backlog int) int {
	c := &s.sockets[i]
	if c.proto != TCP || c.state != 0 && c.state != listening || c.state == listening && c.backlog == 0 {
		return Invalid
	}
	if c.port == 0 {
		s.Bind(i, Endpoint{})
	}
	c.state, c.backlog = listening, min(max(backlog, 1), 16)
	return 0
}

// pendingTCP prefers a connection that Accept can return.
func (s *Stack) pendingTCP(port uint16) int {
	found := -1
	for i := range s.sockets[:s.top] {
		c := &s.sockets[i]
		if c.proto == TCP && c.port == port && c.pending {
			if found = i; c.state == established && c.err == 0 {
				break
			}
		}
	}
	return found
}

func (s *Stack) Accept(i int) (int, int) {
	c := &s.sockets[i]
	if c.proto != TCP || c.state != listening {
		return -1, Invalid
	}
	j := s.pendingTCP(c.port)
	if j < 0 || s.sockets[j].state != established || s.sockets[j].err != 0 {
		return -1, Again
	}
	s.sockets[j].pending = false
	return j, 0
}

func (s *Stack) Connect(i int, remote Endpoint) int {
	c := &s.sockets[i]
	if !unicast(remote.IP) || remote.IP == s.Address || remote.Port == 0 && c.proto != ICMP {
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
		return flags | Writable
	}
	if c.state == listening {
		j := s.pendingTCP(c.port)
		if j >= 0 && s.sockets[j].state == established && s.sockets[j].err == 0 {
			return Readable
		}
		return 0
	}
	if c.state == established {
		if c.eof {
			flags |= Readable | ReadClosed
			if c.shutdown {
				flags |= Hangup
			}
		}
		if c.txLen < len(c.tx) || c.shutdown {
			flags |= Writable
		}
	}
	return flags
}

func (s *Stack) Read(i int, dst []byte) (int, Endpoint, int) {
	c := &s.sockets[i]
	if c.used == 0 {
		if c.err != 0 {
			return 0, Endpoint{}, c.err
		}
		if c.eof || c.proto == TCP && len(dst) == 0 {
			return 0, c.peer, 0
		}
		return 0, Endpoint{}, Again
	}
	if c.proto == TCP {
		n := min(c.used, len(dst))
		c.pop(dst, n)
		// Reopen a small or zero window immediately. Otherwise batch
		// window updates to avoid sending one ACK for every short read.
		if len(c.rx)-c.used-c.advertised >= c.mss || c.advertised < c.mss {
			s.acknowledge(c)
		}
		return n, c.peer, 0
	}
	var h [8]byte
	c.pop(h[:], 8)
	n := int(u16(h[6:]))
	c.pop(dst, n)
	return min(n, len(dst)), Endpoint{IP(u32(h[:])), u16(h[4:])}, 0
}

func (s *Stack) Write(i int, data []byte, dst Endpoint) (int, int) {
	c := &s.sockets[i]
	if c.err != 0 {
		return 0, c.err
	}
	if c.proto == TCP {
		return s.writeTCP(c, data)
	}
	if dst.IP == 0 {
		dst = c.peer
	}
	if !unicast(dst.IP) || dst.IP == s.Address {
		return 0, Unreachable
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

func (c *Socket) datagram(from Endpoint, data []byte) bool {
	if c.peer.IP != 0 && c.peer != from || len(data)+8 > len(c.rx)-c.used {
		return false
	}
	var h [8]byte
	put32(h[:], uint32(from.IP))
	put16(h[4:], from.Port)
	put16(h[6:], uint16(len(data)))
	c.push(h[:])
	c.push(data)
	return true
}

func (s *Stack) inputUDP(src IP, data []byte) bool {
	if len(data) < 8 || int(u16(data[4:])) != len(data) ||
		u16(data[6:]) != 0 && checksum(data, pseudo(src, s.Address, UDP, len(data))) != 0 {
		return false
	}
	c := s.find(UDP, u16(data[2:]))
	return c != nil && c.datagram(Endpoint{src, u16(data)}, data[8:])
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
		return c != nil && c.datagram(Endpoint{IP: src}, data)
	}
	return false
}

func (s *Stack) Shutdown(i int) int {
	c := &s.sockets[i]
	if c.proto != TCP || c.state != established || c.err != 0 {
		return NotConnected
	}
	c.shutdown = true
	s.flushTCP(c)
	return 0
}

func (s *Stack) Close(i int) {
	c := &s.sockets[i]
	if c.proto == TCP && c.state == listening {
		for j := s.pendingTCP(c.port); j >= 0; j = s.pendingTCP(c.port) {
			s.sockets[j].proto = 0
		}
	}
	if s.Shutdown(i) == 0 && !(c.eof && c.finAcked) {
		// The FD is no longer usable but queued bytes still need to be
		// sent, and FINs in either direction must be acknowledged.
		c.closed, c.expires = true, s.now+10000
	} else {
		c.proto = 0
	}
}

// Reset releases all sockets.
func (s *Stack) Reset() {
	for i := range s.sockets[:s.top] {
		if s.Valid(i) {
			s.Close(i)
		}
		s.sockets[i].proto = 0
	}
	for i := range s.pending {
		s.pending[i].hop = 0
	}
}
