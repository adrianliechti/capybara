package netstack

// TCPInfo returns the original 104 bytes of Linux tcp_info on the two
// little-endian targets. Leave unmeasured fields at zero.
func (s *Stack) TCPInfo(i int) [26]uint32 {
	c := &s.sockets[i]
	var b [26]uint32
	b[0] = c.linuxTCPState()
	if c.state == listening {
		// For listeners Linux reports queue length and backlog instead
		// of the numbers of unacknowledged and SACKed segments.
		for j := range s.sockets[:s.top] {
			if q := &s.sockets[j]; q.pending && q.from(c) && q.state == established && q.err == 0 {
				b[6]++
			}
		}
		b[7] = uint32(c.backlog)
		return b
	}
	b[0] |= uint32(c.retries)<<16 | uint32(c.probes)<<24
	if c.scaled {
		b[1] = 4<<8 | uint32(c.peerShift|windowShift<<4)<<16
	}
	if c.sack {
		b[1] |= 2 << 8 // TCPI_OPT_SACK
	}
	b[2] = uint32(c.rto) * 1000 // microseconds
	b[4], b[15], b[21] = uint32(c.mss), MTU, MTU-40
	b[17], b[18] = uint32(c.srtt), uint32(c.rttvar)
	if c.bound == Loopback {
		b[4] = MTU - 40
		b[24] = uint32(len(c.rx) - c.used)
	} else {
		b[24] = uint32(c.room())
	}
	if c.mss != 0 {
		b[6] = uint32((c.sent + c.mss - 1) / c.mss)
		b[19] = uint32(c.threshold / c.mss)
		b[20] = uint32(c.cwnd / c.mss)
	}
	b[25] = c.retransmits
	return b
}

func (c *Socket) linuxTCPState() uint32 {
	if c.err != 0 {
		return 7 // CLOSE
	}
	switch c.state {
	case listening:
		return 10 // LISTEN
	case synSent:
		return 2 // SYN_SENT
	case synReceived, knocking:
		return 3 // SYN_RECV
	case established:
		switch {
		case c.shutdown && c.eof:
			if c.finAcked || c.bound == Loopback {
				return 7
			}
			return 11 // CLOSING
		case c.eof:
			return 8 // CLOSE_WAIT
		case c.shutdown:
			if c.finAcked || c.bound == Loopback {
				return 5 // FIN_WAIT2
			}
			return 4 // FIN_WAIT1
		}
		return 1 // ESTABLISHED
	}
	return 7
}
