package netstack

const Loopback IP = 0x7f000001

// SocketPair joins two stream buffers directly, without allocating a port
// or publishing a listener. Both ends stay invisible to network traffic.
func (s *Stack) SocketPair(scope uint32) (int, int, int) {
	a, err := s.OpenIn(TCP, scope)
	if err != 0 {
		return -1, -1, err
	}
	b, err := s.OpenIn(TCP, scope)
	if err != 0 {
		s.Close(a)
		return -1, -1, err
	}
	for _, i := range [2]int{a, b} {
		c := &s.sockets[i]
		c.bound, c.state, c.passive = Loopback, established, true
	}
	s.sockets[a].pair, s.sockets[b].pair = b+1, a+1
	return a, b, 0
}

// Loopback never uses the Ethernet transmit buffer. The receiving TCP
// socket's ring is the send window. A read makes room for the writer again.
func (s *Stack) localSocket(proto byte, scope uint32, port uint16) *Socket {
	for i := range s.sockets[:s.top] {
		c := &s.sockets[i]
		if c.proto == proto && c.scope == scope && !c.passive && c.port == port &&
			(c.bound == 0 || c.bound == Loopback) {
			return c
		}
	}
	return nil
}

func (s *Stack) connectLocal(i int, remote Endpoint) int {
	c := &s.sockets[i]
	if c.rest || c.proto == ICMP || remote.Port == 0 || c.bound != 0 && c.bound != Loopback {
		return Unreachable
	}
	if c.state != 0 {
		return Connected
	}
	if c.port == 0 {
		s.Bind(i, Endpoint{IP: Loopback})
	}
	c.bound = Loopback
	if c.proto == UDP {
		c.peer = remote
		return 0
	}
	l := s.localSocket(TCP, c.scope, remote.Port)
	if l == nil || l.state != listening || s.full(l) {
		return Refused
	}
	j, err := s.OpenIn(TCP, c.scope)
	if err != 0 {
		return err
	}
	d := &s.sockets[j]
	d.keep = l.keep
	d.bound, d.port, d.peer = Loopback, remote.Port, s.Local(i)
	d.passive, d.pending, d.state, d.pair = true, true, established, i+1
	c.peer, c.state, c.pair = remote, established, j+1
	return 0
}

func (s *Stack) disconnectLocal(c *Socket) {
	if c.pair != 0 {
		peer := &s.sockets[c.pair-1]
		peer.pair, peer.eof = 0, true
		if c.pending || c.used != 0 {
			peer.err = ResetByPeer
		}
		c.pair = 0
	}
}

func (s *Stack) writeLocal(c *Socket, data []byte) (int, int) {
	if c.state != established {
		return 0, NotConnected
	}
	if c.shutdown || c.pair == 0 {
		return 0, BrokenPipe
	}
	d := &s.sockets[c.pair-1]
	if d.readClosed {
		return len(data), 0
	}
	n := min(len(data), len(d.rx)-d.used)
	if n == 0 && len(data) != 0 {
		return 0, Again
	}
	d.push(data[:n])
	return n, 0
}

func (s *Stack) sendLocal(i int, dst Endpoint, data []byte) (int, int) {
	c := &s.sockets[i]
	if c.proto != UDP || c.rest || c.bound != 0 && c.bound != Loopback {
		return 0, Unreachable
	}
	if dst.Port == 0 {
		return 0, Invalid
	}
	if len(data) > len(c.rx)-8 {
		return 0, TooLarge
	}
	if c.port == 0 {
		s.Bind(i, Endpoint{})
	}
	if d := s.localSocket(UDP, c.scope, dst.Port); d != nil {
		d.datagram(Endpoint{Loopback, c.port}, nil, data)
	}
	return len(data), 0
}
