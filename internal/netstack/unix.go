package netstack

// Unix sockets reuse the local receive rings and listener queues. They
// never bind a port or match an incoming IP packet. The caller resolves
// names to socket numbers in its own namespace.
const (
	UnixStream = 1
	UnixGram   = 2
	UnixPacket = 5
)

func (s *Stack) OpenUnix(scope uint32, kind byte) (int, int) {
	proto := byte(TCP)
	switch kind {
	case UnixGram:
		proto = UDP
	case UnixStream, UnixPacket:
	default:
		return -1, Invalid
	}
	i, err := s.OpenIn(proto, scope)
	if err == 0 {
		c := &s.sockets[i]
		c.bound, c.passive, c.unix = Loopback, true, kind
	}
	return i, err
}

func (s *Stack) join(a, b int) {
	c, d := &s.sockets[a], &s.sockets[b]
	c.state, c.pair, d.state, d.pair = established, b+1, established, a+1
}

// UnixPeer returns the receiving slot of a connected local socket,
// including a server end that is still waiting for accept.
func (s *Stack) UnixPeer(i int) int {
	if !s.Valid(i) || s.sockets[i].unix == 0 {
		return -1
	}
	return s.sockets[i].pair - 1
}

func (s *Stack) SocketPair(scope uint32, kind byte) (int, int, int) {
	a, err := s.OpenUnix(scope, kind)
	if err != 0 {
		return -1, -1, err
	}
	b, err := s.OpenUnix(scope, kind)
	if err != 0 {
		s.Close(a)
		return -1, -1, err
	}
	s.join(a, b)
	return a, b, 0
}

// ConnectUnix returns the new server end, or the existing receiving
// socket for datagrams. A pending stream can already receive data.
func (s *Stack) ConnectUnix(i, listener int) (int, int) {
	c, l := &s.sockets[i], &s.sockets[listener]
	if c.unix == 0 || c.unix != l.unix || c.scope != l.scope {
		return -1, Refused
	}
	if c.unix == UnixGram {
		if l.pair != 0 && l.pair != i+1 {
			return -1, 1 // EPERM
		}
		c.pair, c.err = listener+1, 0
		return listener, 0
	}
	if c.state != 0 {
		return -1, Connected
	}
	if l.state != listening {
		return -1, Refused
	}
	if s.full(l) {
		return -1, Again
	}
	j, err := s.OpenUnix(c.scope, c.unix)
	if err != 0 {
		return -1, err
	}
	s.join(i, j)
	s.sockets[j].pending, s.sockets[j].listener = true, l
	return j, 0
}

// An unconnected datagram receiver can have many writers. Invalidate
// their destinations before this slot can be allocated to another socket.
func (s *Stack) disconnectGram(i int) {
	for j := range s.sockets[:s.top] {
		c := &s.sockets[j]
		if c.proto != 0 && c.unix == UnixGram && c.pair == i+1 {
			c.pair, c.err = 0, Refused
		}
	}
}

// For local messages the port field in the ring stores the length of
// the source address. Copy that address along with the bytes, since the
// sender may be gone by the time the receiver inspects it.
func (c *Socket) queueMessage(name, data []byte) (int, int) {
	if len(name)+len(data) > 65535 {
		return 0, TooLarge
	}
	if !c.datagram(Endpoint{Port: uint16(len(name))}, name, data) {
		return 0, Again
	}
	return len(data), 0
}

func (s *Stack) SendUnixgram(i, to int, name, data []byte) (int, int) {
	c := &s.sockets[i]
	if to < 0 {
		if c.err != 0 {
			return 0, c.err
		}
		to = c.pair - 1
	}
	if !s.Valid(to) {
		return 0, NotConnected
	}
	d := &s.sockets[to]
	if c.unix != UnixGram || d.unix != UnixGram || c.scope != d.scope {
		return 0, Refused
	}
	if d.pair != 0 && d.pair != i+1 {
		return 0, 1 // EPERM
	}
	return d.queueMessage(name, data)
}

func (s *Stack) ReceiveUnixgram(i int, dst, name []byte, peek, full bool) (int, int, int) {
	c := &s.sockets[i]
	if c.unix != UnixGram {
		return 0, 0, Invalid
	}
	if c.used == 0 {
		if c.err != 0 {
			return 0, 0, c.err
		}
		return 0, 0, Again
	}
	n, from, err := c.readMessage(dst, name, peek, full)
	return n, int(from.Port), err
}
