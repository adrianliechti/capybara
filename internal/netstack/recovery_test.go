package netstack

import (
	"bytes"
	"testing"
)

// Two more holes in the flight that triggered recovery. The first ACK
// crosses sequence zero, the next also covers a buffered segment.
func TestTCPBurstRecovery(t *testing.T) {
	for _, cause := range []string{"duplicates", "timeout"} {
		t.Run(cause, func(t *testing.T) {
			p := dial(t)
			p.establish()
			c := &p.s.sockets[p.fd]
			size := c.mss
			data := make([]byte, 4*size)
			for i := range data {
				data[i] = byte(i + i/size)
			}
			if n, err := p.s.Write(p.fd, data, Endpoint{}); n != len(data) || err != 0 {
				t.Fatal(n, err)
			}
			for range 4 {
				p.take(ack | psh)
			}
			if cause == "timeout" {
				p.s.Poll(500)
			} else {
				for range 3 {
					p.send(ack, nil)
				}
			}
			first := p.ack
			for _, offset := range []int{0, size, 3 * size} {
				if offset != 0 {
					p.ack = first + uint32(offset)
					p.send(ack, nil)
				}
				packet := p.take(ack | psh)
				if u32(packet[4:]) != p.ack || !bytes.Equal(packet[20:], data[offset:offset+size]) {
					t.Fatalf("wrong retransmission at byte %d", offset)
				}
				for range 5 {
					p.send(ack, nil)
				}
				if len(p.w.frames) != 0 {
					t.Fatalf("repeated a retransmission at byte %d", offset)
				}
			}
			p.ack += uint32(size)
			p.send(ack, nil)
			p.s.Poll(6000)
			if c.sent != 0 || c.txLen != 0 || len(p.w.frames) != 0 || p.s.Retransmits != 3 || p.s.TCPInfo(p.fd)[25] != 3 {
				t.Fatal("incomplete recovery", c.sent, c.txLen, p.s.Stats)
			}
		})
	}
}

// A persist probe can reach a receiver with no space. If the next
// window update doesn't acknowledge it, byte zero still has to go first.
func TestTCPReopenAfterProbe(t *testing.T) {
	p := dial(t)
	p.window = 0
	p.establish()
	buf := []byte("restart")
	window := p.s.TCPInfo(p.fd)[20]
	p.s.Write(p.fd, buf, Endpoint{})
	// Longer than the retry limit of a peer that has stopped responding.
	for _, now := range []uint64{500, 1500, 3500, 7500, 11500, 15500, 19500, 23500} {
		p.s.Poll(now)
		if got := p.take(ack | psh); u32(got[4:]) != p.ack || !bytes.Equal(got[20:], buf[:1]) {
			t.Fatal("bad persist probe")
		}
		p.send(ack, nil) // still closed
	}
	if p.s.Status(p.fd) != 0 || p.s.TCPInfo(p.fd)[20] != window {
		t.Fatal("treated flow control as loss")
	}
	p.window = 32
	p.send(ack, nil)
	for len(buf) != 0 {
		b := p.take(ack | psh)
		n := len(b) - 20
		if u32(b[4:]) != p.ack || n == 0 || n > len(buf) || !bytes.Equal(b[20:], buf[:n]) {
			t.Fatal("skipped an unacknowledged byte after the window reopened")
		}
		p.ack += uint32(n)
		buf = buf[n:]
		p.send(ack, nil)
	}
	p.s.Poll(30000)
	if len(p.w.frames) != 0 || p.s.sockets[p.fd].txLen != 0 {
		t.Fatal("unnecessary repair after the final ACK")
	}
}

// With only FIN left to send, a lost window update still needs a probe.
func TestTCPPersistFIN(t *testing.T) {
	p := dial(t)
	p.window = 0
	p.establish()
	if err := p.s.Shutdown(p.fd); err != 0 {
		t.Fatal(err)
	}
	for _, now := range []uint64{500, 1500, 3500, 7500, 11500, 15500, 19500} {
		p.s.Poll(now)
		if b := p.take(ack); len(b) != 20 || u32(b[4:]) != p.ack-1 {
			t.Fatal("expected an empty probe one byte behind the next sequence number")
		}
		p.send(ack, nil)
	}
	p.window = 1
	p.send(ack, nil)
	if b := p.take(ack | fin); u32(b[4:]) != p.ack {
		t.Fatal("wrong FIN sequence")
	}
	p.ack++
	p.send(ack, nil)
	p.s.Poll(30000)
	if len(p.w.frames) != 0 || !p.s.sockets[p.fd].finAcked {
		t.Fatal("FIN was not acknowledged")
	}
}

func TestTCPPersistSilentPeer(t *testing.T) {
	p := dial(t)
	p.window = 0
	p.establish()
	p.s.Write(p.fd, []byte("later"), Endpoint{})
	for _, now := range []uint64{500, 1500, 3500, 7500, 11500, 15500} {
		p.s.Poll(now)
		p.take(ack | psh)
	}
	p.s.Poll(19500)
	if len(p.w.frames) != 0 || p.s.Status(p.fd) != TimedOut {
		t.Fatal("silent peer kept the connection indefinitely")
	}
}

// A partial ACK can close or shrink the receive window during a repair.
// The old flight ends in a short segment. Do not include any later write
// in that retransmission even when both occupy the same ring.
func TestTCPRecoveryWindow(t *testing.T) {
	p := dial(t)
	p.establish()
	c := &p.s.sockets[p.fd]
	c.txHead = len(c.tx) - 11
	n := c.mss
	old := bytes.Repeat([]byte{1}, 3*n+17)
	p.s.Write(p.fd, old, Endpoint{})
	for range 4 {
		p.take(ack | psh)
	}
	for range 3 {
		p.send(ack, nil)
	}
	p.take(ack | psh)
	later := bytes.Repeat([]byte{2}, 3*n)
	p.s.Write(p.fd, later, Endpoint{})
	p.window = 0
	p.ack += uint32(3 * n)
	p.send(ack, nil)
	if len(p.w.frames) != 0 {
		t.Fatal("sent through a closed window")
	}
	p.window = 5
	p.send(ack, nil)
	if b := p.take(ack | psh); u32(b[4:]) != p.ack || !bytes.Equal(b[20:], old[:5]) {
		t.Fatal("exceeded a small window")
	}
	p.ack += 5
	p.window = 65535
	p.send(ack, nil)
	if b := p.take(ack | psh); u32(b[4:]) != p.ack || !bytes.Equal(b[20:], old[:12]) {
		t.Fatal("repair extended past the loss")
	}
	p.ack += 12
	p.send(ack, nil)
	if c.cwnd != 2*n || p.s.TCPInfo(p.fd)[19] != 2 || c.recovering != 0 || p.s.Retransmits != 3 {
		t.Fatal("wrong window after recovery", c.cwnd)
	}
	// Congestion avoidance grants one extra segment only after a full
	// window has been acknowledged. The new bytes arrive just once.
	for pos := 0; pos < len(later); {
		b := p.take(ack | psh)
		if u32(b[4:]) != p.ack || len(b) == 20 || !bytes.HasPrefix(later[pos:], b[20:]) {
			t.Fatal("wrong segment after recovery", pos)
		}
		pos += len(b) - 20
		p.ack += uint32(len(b) - 20)
		p.send(ack, nil)
		if want := (2 + pos/(2*n)) * n; c.cwnd != want {
			t.Fatalf("window after %d bytes = %d, want %d", pos, c.cwnd, want)
		}
	}
	if len(p.w.frames) != 0 || c.txLen != 0 {
		t.Fatal("sent extra data")
	}
}

func TestTCPRepeatedLoss(t *testing.T) {
	p := dial(t)
	p.establish()
	c := &p.s.sockets[p.fd]
	n := c.mss
	// Model a fast retransmit followed by a complete recovery ACK.
	recoveredFlight := func(now uint64) {
		c.sent = 8 * n
		c.loss(now)
		c.cwnd, c.recovering, c.sent = c.threshold, 0, 0
	}
	recoveredFlight(10)
	c.growWindow(4*n, 11)
	if c.cwnd != 5*n {
		t.Fatal("slow growth after an isolated loss")
	}
	recoveredFlight(20)
	for range 7 {
		c.growWindow(4*n, 21)
	}
	if c.cwnd != 4*n {
		t.Fatal("increased too soon after repeated loss")
	}
	c.growWindow(4*n, 22)
	if c.cwnd != 5*n {
		t.Fatal("stopped increasing after repeated loss")
	}
	c.growWindow(5*n, 20+initialRTO)
	if c.cwnd != 6*n {
		t.Fatal("slow growth persisted beyond the loss interval")
	}
}

// A small receive ring sees both incoming data and the ACKs of outgoing
// data. Its limit applies only to a peer reached directly on the wire.
func TestTCPLocalWindow(t *testing.T) {
	const limit = 2048
	for _, path := range []string{"wire", "routed", "switch", "unlimited"} {
		t.Run(path, func(t *testing.T) {
			p := listen(t)
			sw := &Switch{LocalTCPBudget: limit}
			sw.Join(p.s)
			switch path {
			case "routed":
				p.remote.IP = 0xcb007106
			case "switch":
				sw.Join(&Stack{Config: Config{Address: p.remote.IP, MAC: p.mac}})
			case "unlimited":
				sw.LocalTCPBudget = 0
			}
			p.send(syn, nil)
			b := p.take(syn | ack)
			window, flight := 65535, 4096
			if path == "wire" {
				window, flight = limit, limit
			}
			if got := int(u16(b[14:])); got != window {
				t.Fatalf("SYN window %d, want %d", got, window)
			}
			p.seq++
			p.ack = u32(b[4:]) + 1
			p.send(ack, nil)
			fd, err := p.s.Accept(p.fd)
			if err != 0 {
				t.Fatal(err)
			}
			if n, err := p.s.Write(fd, make([]byte, 4096), Endpoint{}); n != 4096 || err != 0 {
				t.Fatal("write", n, err)
			}
			var sent int
			for len(p.w.frames) > 0 {
				sent += len(p.take(ack|psh)) - 20
			}
			if sent != flight {
				t.Fatalf("sent %d unacknowledged bytes, want %d", sent, flight)
			}
		})
	}
}

// A second connection needs a share of the ring. Advertised space on
// the first connection remains valid while the peer fills it.
func TestTCPSharingWindow(t *testing.T) {
	p := listen(t)
	p.shift = windowShift
	sw := &Switch{LocalTCPBudget: 8192}
	sw.Join(p.s)
	accept := func(p *peer) int {
		t.Helper()
		p.knock()
		p.send(ack, nil)
		fd, err := p.s.Accept(p.fd)
		if err != 0 {
			t.Fatal("accept", err)
		}
		return fd
	}
	receive := func(n, want int) {
		t.Helper()
		p.send(ack, make([]byte, n))
		p.seq += uint32(n)
		b := p.take(ack)
		if got := int(u16(b[14:])) << windowShift; got != want || u32(b[8:]) != p.seq {
			t.Fatalf("ACK %d window %d, want ACK %d window %d", u32(b[8:]), got, p.seq, want)
		}
	}
	accept(p)
	for i := 1; i <= 4; i++ {
		receive(1024, 4096+i*1024)
	}
	q := *p
	q.remote.Port++
	fd := accept(&q)
	receive(1, 8192) // rounding the new window down would retract three bytes
	for i := 1; i <= 4; i++ {
		receive(1024, 8192-i*1024)
	}
	receive(1024, 4096)
	q.s.Close(fd)
	q.take(ack | fin)
	sw.Poll(1)
	receive(1024, 5120)
}

// A second flight can still be in a slow queue after the initial 500 ms.
// Only an ACK covering the measured byte gives an unambiguous sample.
func TestTCPRoundTripTimeout(t *testing.T) {
	for _, cause := range []string{"duplicates", "timeout"} {
		t.Run(cause, func(t *testing.T) {
			p := dial(t)
			p.establish()
			const mss = 1460
			write := func() {
				t.Helper()
				if n, err := p.s.Write(p.fd, make([]byte, 2*mss), Endpoint{}); n != 2*mss || err != 0 {
					t.Fatal("write", n, err)
				}
				p.take(ack | psh)
				p.take(ack | psh)
			}
			advance := func(now uint64, n uint32) {
				t.Helper()
				p.s.Poll(now)
				p.ack += n
				p.send(ack, nil)
				if len(p.w.frames) != 0 {
					t.Fatalf("premature retransmission at %d ms", now)
				}
			}
			write()
			advance(100, mss)
			if p.s.TCPInfo(p.fd)[17] != 0 {
				t.Fatal("took a sample on a partial ACK")
			}
			advance(300, mss)
			if info := p.s.TCPInfo(p.fd); info[17] != 300000 || info[18] != 150000 || info[2] != 900000 {
				t.Fatal("first sample", info)
			}
			write()
			advance(1050, 2*mss)
			before := p.s.TCPInfo(p.fd)
			if before[17] != 356250 || before[18] != 225000 || before[2] != 1500000 {
				t.Fatal("smoothed sample", before)
			}
			write()
			now := 1050 + uint64(before[2])/1000
			if cause == "duplicates" {
				now = 1100
				p.s.Poll(now)
				for range 3 {
					p.send(ack, nil)
				}
			} else {
				p.s.Poll(now - 1)
				if len(p.w.frames) != 0 {
					t.Fatal("timeout too soon")
				}
				p.s.Poll(now)
			}
			p.take(ack | psh)
			advance(now+10, 2*mss)
			if info := p.s.TCPInfo(p.fd); info[17] != before[17] || info[18] != before[18] || info[25] != 1 {
				t.Fatal("counted a retransmission as a round trip", info)
			}
		})
	}
}
