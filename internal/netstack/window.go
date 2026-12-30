package netstack

import "github.com/adrianliechti/capybara/internal/buffer"

// TCPBuffers supplies optional storage shared by all hosts on the switch.
// AcquireTCP returns exactly size bytes or nil. A refused growth leaves
// queued bytes and the current advertised window intact.
type TCPBuffers interface {
	AcquireTCP(size int) []byte
	ReleaseTCP(b []byte)
}

const (
	totalWindows = 32 << 20  // shared by all hosts on the switch
	firstWindow  = 128 << 10 // also fits a short link with a single sender
	maxWindow    = 2 << 20   // per ring, fits the negotiated scale
	hostWindows  = 16 << 20  // shared by all sockets of a host
	minDelay     = 4000      // microseconds, start pacing and receive growth beyond this RTT
	sampleTime   = 1500      // microseconds, enough to span a batch of ACKs
	staleSample  = initialRTO * 1000
)

func (s *Stack) tcpTime() uint64 {
	if s.lan != nil {
		return s.lan.micros
	}
	return s.now * 1000
}

// A handshake is a bidirectional sample, including on a receive-only
// connection. Never infer a delay from a retransmitted handshake.
func (s *Stack) observePath(c *Socket) {
	if s.lan == nil || s.lan.Buffers == nil || c.retries != 0 || !c.scaled || s.lan.Has(c.peer.IP, s) {
		return
	}
	if us := s.lan.micros - c.sentAt; us >= minDelay && us < staleSample {
		c.delay = uint32(us)
		// A routed connection also crosses the physical controller.
		if c.linkWindow == 0 && s.lan.LocalTCPBudget > 0 {
			c.linkWindow = min(len(c.rx), max(c.advertised, c.mss))
			s.lan.share = 0
		}
	}
}

func (s *Stack) allocateWindow(size int) []byte {
	if size+s.windowBytes > hostWindows || size+s.lan.windowBytes > totalWindows {
		return nil
	}
	b := s.lan.Buffers.AcquireTCP(size)
	s.windowBytes += len(b)
	s.lan.windowBytes += len(b)
	return b
}

func (s *Stack) freeWindow(b []byte) {
	s.windowBytes -= len(b)
	s.lan.windowBytes -= len(b)
	s.lan.Buffers.ReleaseTCP(b)
}

// Copy a ring in logical order into a larger, disjoint allocation.
func moveRing(dst, src []byte, head, n int) {
	first := buffer.Copy(dst[:n], src[head:])
	buffer.Copy(dst[first:n], src)
}

// Retain the unacknowledged prefix, including any losses being repaired.
// New transmit rings are all larger than the fixed, shared bulk ring.
func (s *Stack) growSend(c *Socket) {
	b := s.allocateWindow(min(maxWindow, max(firstWindow, 2*len(c.tx))))
	if b == nil {
		return
	}
	moveRing(b, c.tx, c.txHead, c.txLen)
	s.releaseSend(c)
	c.tx = b
}

func (s *Stack) releaseSend(c *Socket) {
	if len(c.tx) > len(BulkBuffer{}) {
		s.freeWindow(c.tx)
	}
	c.tx, c.txHead, c.triedBulk = c.ownTX[:], 0, false
}

// Grow for readers that consumed half the ring within two round trips
// or within one clock tick on a short path with segmentation.
// Spans beyond a hole retain their offsets relative to the next ACK.
func (s *Stack) tuneReceive(c *Socket, n int) {
	if len(c.rx) == maxWindow || c.eof || c.readClosed {
		return
	}
	if c.readBytes == 0 {
		c.readAt = uint32(s.now)
	}
	c.readBytes += uint32(n)
	if int(c.readBytes) < len(c.rx)/2 {
		return
	}
	c.readBytes = 0
	if uint32(s.now)-c.readAt > max(1, 2*c.delay/1000) || c.linkWindow != 0 && len(c.rx) >= s.lan.wireWindow(c) {
		return
	}
	b := s.allocateWindow(2 * len(c.rx))
	if b == nil {
		return
	}
	end := c.used
	if c.count != 0 {
		end += int(c.spans[c.count-1].end)
	}
	moveRing(b, c.rx, c.head, end)
	if len(c.rx) > len(c.ownRX) {
		s.freeWindow(c.rx)
	}
	c.rx, c.head = b, 0
}

// The last close can precede the last ACK. Recycle the buffers only
// when the connection itself leaves the socket table.
func (s *Stack) recycle(c *Socket) {
	if s.pendingACK == c {
		s.pendingACK = nil
	}
	if len(c.rx) > len(c.ownRX) {
		s.freeWindow(c.rx)
		c.rx = c.ownRX[:]
	}
	s.releaseSend(c)
	c.proto = 0
}

// Data sharing the return path can hold ACKs in the queue and release
// them together. Let the effect expire after one delivery sample.
func (w *Switch) reverseTraffic() bool {
	return w.inboundAt != 0 && w.micros-w.inboundAt < sampleTime
}

// Limit bursts by the current congestion window and the RTT. An idle
// application cannot accumulate a whole window of transmission credit.
func (s *Stack) pace(c *Socket, end int) int {
	w := s.lan
	estimate := w.deliveryWindow(c)
	end = min(end, estimate)
	if c.sent >= end {
		return c.sent // wait for ACKs
	}
	now := w.micros
	if now >= c.nextSend {
		rtt := max(int(c.delay), c.srtt)
		// Express rates as bytes per RTT. Probe for more bandwidth
		// faster in slow start. Limit the extra traffic across senders.
		rate := 2 * c.cwnd
		if c.threshold != 0 {
			rate = c.cwnd * 5 / 4
		}
		// Allow about two extra 16-segment batches per RTT in total.
		// When ACKs compete with data, probe with just one batch.
		probe := 48 << 10
		if w.reverseTraffic() {
			probe /= 2
		}
		rate = min(rate, estimate+min(estimate/2, probe/max(w.senders, 1)))
		// Batch at most 200 microseconds of data or 16 segments,
		// leaving room in the descriptor ring for inbound ACKs.
		burst := min(16, max(1, rate*200/rtt/c.mss)) * c.mss
		if c.linkWindow > 0 {
			burst = min(burst, max(c.mss, w.tcpShare()/2))
		}
		size := min(burst, end-c.sent)
		duration := max(1, size*rtt/rate)
		if c.linkWindow > 0 {
			// Leave 15% beyond one millisecond per ring share for
			// overhead and scheduling variation.
			duration = max(duration, size*1150/w.tcpShare())
		}
		c.nextSend = max(c.nextSend+uint64(duration), now+uint64(duration)*7/8)
		if c.sent+size == end {
			return end
		}
		end = c.sent + size
	} else {
		end = c.sent
	}
	if w.nextSend == 0 || w.nextSend > c.nextSend {
		w.nextSend = c.nextSend
	}
	return end
}

// SendDelay is the time until the earliest paced transmission in
// microseconds. Zero means that no short timer is needed.
func (w *Switch) SendDelay() uint64 {
	if w.nextSend == 0 {
		return 0
	}
	return max(1, w.nextSend-w.micros)
}

// Measure aggregate delivery over a short interval to smooth out
// batches of ACKs arriving for different connections.
func (w *Switch) measureDelivery(n int) {
	elapsed := w.micros - w.sampleAt
	if w.sampleAt == 0 || elapsed >= staleSample {
		w.sampleAt = w.micros
		w.bandwidth, w.delivered = 0, 0
		return
	}
	w.delivered += n
	if elapsed < sampleTime {
		return
	}
	sample := w.delivered * 1000 / int(elapsed)
	if sample > w.bandwidth {
		// Give a possible burst of compressed ACKs half the weight
		// of a sample from a quiet return path.
		increase := (sample - w.bandwidth + 1) / 2
		if w.reverseTraffic() {
			increase = (increase + 1) / 2
		}
		w.bandwidth += min(increase, max(MTU/4, w.bandwidth/4))
	} else {
		w.bandwidth = (7*w.bandwidth + sample) / 8
	}
	w.sampleAt, w.delivered = w.micros, 0
}

// Limit total bytes in flight by the measured bandwidth-delay product,
// allowing up to 32 KiB of growth per round trip across all senders.
func (w *Switch) deliveryWindow(c *Socket) int {
	if w.bandwidth == 0 || w.micros-w.sampleAt >= staleSample {
		return maxWindow
	}
	w.tcpShare()
	n := w.bandwidth * int(c.delay) / 1000
	n += min(n/2, 32<<10)
	return max(4*c.mss, n/max(w.senders, 1))
}

func (w *Switch) segmented(c *Socket) bool {
	return c.delay == 0 && c.linkWindow != 0 && c.scaled && w != nil && w.Segments != nil && w.Buffers != nil
}

// On a short path all outstanding data can arrive as one burst.
// Count 16 KiB per descriptor with segmentation instead of 1 KiB.
// Paced paths use the original share per millisecond of RTT.
func (w *Switch) wireWindow(c *Socket) int {
	n := w.tcpShare()
	if w.segmented(c) {
		return min(maxWindow, n*16)
	}
	if c.delay == 0 {
		return n
	}
	return min(maxWindow, n*int(c.delay)/1000)
}
