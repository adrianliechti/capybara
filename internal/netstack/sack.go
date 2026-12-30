package netstack

// nextOption skips padding. A malformed length ends option processing.
func nextOption(b []byte) (option, rest []byte) {
	for len(b) > 0 && b[0] == 1 {
		b = b[1:]
	}
	if len(b) < 2 || b[0] == 0 || b[1] < 2 || int(b[1]) > len(b) {
		return nil, nil
	}
	return b[:b[1]], b[b[1]:]
}

// RFC 2018. Report the range containing the latest arrival first,
// followed by the lowest remaining ranges. Up to four fit in a pure
// ACK. Never make a full-size data segment larger than the MTU.
func (c *Socket) writeSACK(b []byte) {
	b[0], b[1], b[2], b[3] = 1, 1, 5, byte(len(b)-2)
	b = b[4:]
	for i := 0; len(b) > 0; i++ {
		j := i
		if i == 0 {
			j = int(c.recent)
		} else if i <= int(c.recent) {
			j = i - 1
		}
		span := c.spans[j]
		put32(b, c.next+span.start)
		put32(b[4:], c.next+span.end)
		b = b[8:]
	}
}

// Use the lowest block wholly inside this flight. Blocks below the
// cumulative ACK can be duplicate reports (DSACK), not new delivery.
func (c *Socket) firstSACK(b []byte) span {
	var first span
	for len(b) > 0 {
		var opt []byte
		opt, b = nextOption(b)
		if len(opt) < 10 || opt[0] != 5 || len(opt)%8 != 2 {
			continue
		}
		for ranges := opt[2:]; len(ranges) > 0; ranges = ranges[8:] {
			a, z := u32(ranges)-c.seq, u32(ranges[4:])-c.seq
			if a > 0 && a < z && z <= uint32(c.recovering) && (first.start == 0 || a < first.start) {
				first = span{a, z}
			}
		}
	}
	return first
}

// Three duplicate ACKs still trigger the first retransmission and the
// congestion response. On a burst loss, a growing SACK block can clock
// out further repairs of the leading hole. Send at most one segment per
// new report, and at most half the contiguous bytes reported delivered.
// Only a cumulative ACK releases data. Timeout forgets all reports.
func (s *Stack) repairSACK(c *Socket, options []byte) {
	if c.repaired == 0 || c.window == 0 {
		return
	}
	part := c.firstSACK(options)
	if part.end <= c.reported || part.end-part.start <= uint32(2*c.mss) {
		return
	}
	c.reported = part.end
	offset := int(c.repaired)
	end := min(int(part.start), c.window, c.cwnd, int(part.end-part.start)/2)
	if end <= offset {
		return
	}
	size := min(c.mss, end-offset)
	if size < c.mss && end < int(part.start) {
		return
	}
	c.repaired += uint32(size)
	s.retransmit(c, offset, size)
}
