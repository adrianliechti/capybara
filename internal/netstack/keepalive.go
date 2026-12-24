package netstack

// KeepAlive values are in seconds as in TCP_KEEPIDLE and TCP_KEEPINTVL.
type KeepAlive struct {
	Idle, Interval, Count int32
	Enabled               bool
}

func (s *Stack) KeepAlive(i int) KeepAlive { return s.sockets[i].keep }

func (s *Stack) SetKeepAlive(i int, opt KeepAlive) int {
	c := &s.sockets[i]
	if c.proto != TCP || opt.Idle < 1 || opt.Idle > 32767 || opt.Interval < 1 || opt.Interval > 32767 || opt.Count < 1 || opt.Count > 127 {
		return Invalid
	}
	c.keep = opt
	c.activeAt(s.now)
	return 0
}

func (c *Socket) activeAt(now uint64) {
	c.probes = 0
	c.probeAt = now + uint64(c.keep.Idle)*1000
}

// Probe idle connections at SND.NXT-1 (RFC 9293, section 3.8.4).
// A connection with unacknowledged data has its own retransmission timer.
func (s *Stack) keepAlive(c *Socket) {
	if c.state != established || c.bound == Loopback || c.closed || c.eof || c.err != 0 || s.now < c.probeAt {
		return
	}
	if c.probes >= c.keep.Count {
		c.err = TimedOut
		return
	}
	s.segment(c, ack, c.txNext()-1, 0, 0)
	c.probes++
	c.probeAt = s.now + uint64(c.keep.Interval)*1000
}
