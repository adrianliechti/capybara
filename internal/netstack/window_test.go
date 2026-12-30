package netstack

import (
	"bytes"
	"testing"
)

// Count individual loans. Poison returned memory to catch a ring moved
// after it was released. Size alone would miss a double return.
type testWindows struct {
	live map[*byte]int
	full bool
}

func (p *testWindows) AcquireTCP(n int) []byte {
	if p.full {
		return nil
	}
	b := make([]byte, n)
	p.live[&b[0]] = n
	return b
}

func (p *testWindows) ReleaseTCP(b []byte) {
	if p.live[&b[0]] != len(b) {
		panic("bad TCP buffer release")
	}
	delete(p.live, &b[0])
	for i := range b {
		b[i] = 0xaa
	}
}

func delayedPeer(t *testing.T, delay uint64) (*peer, *Switch, *testWindows, int) {
	t.Helper()
	p := listen(t)
	store := &testWindows{live: make(map[*byte]int)}
	w := &Switch{LocalTCPBudget: 128 << 10, Buffers: store}
	if !w.Join(p.s) {
		t.Fatal("join")
	}
	t.Cleanup(func() {
		p.s.Reset()
		if len(store.live) != 0 || p.s.windowBytes != 0 {
			t.Error("unreleased TCP storage", len(store.live), p.s.windowBytes)
		}
	})
	w.PollMicros(1000000)
	p.shift = windowShift
	p.knock()
	w.PollMicros(1000000 + delay)
	p.send(ack, nil)
	i, err := p.s.Accept(p.fd)
	if err != 0 || len(store.live) != 0 {
		t.Fatal("handshake", err, len(store.live))
	}
	return p, w, store, i
}

// A full send ring wraps and has unacknowledged bytes. The first
// allocation fails. Closing the FD must keep a successful loan alive
// until all bytes and FIN have been transmitted.
func TestTCPWindowSend(t *testing.T) {
	p, w, store, i := delayedPeer(t, 10000)
	c := &p.s.sockets[i]
	c.txHead = len(c.tx) - 17
	c.cwnd = 96 << 10
	data := make([]byte, 80<<10)
	for j := range data {
		data[j] = byte(j*31 + j/256)
	}
	n, e := p.s.Write(i, data[:len(c.tx)], Endpoint{})
	if e != 0 || n != len(c.tx) || c.sent == 0 || c.sent >= n || w.SendDelay() == 0 {
		t.Fatal("unpaced first batch", n, e, c.sent)
	}
	store.full = true
	if k, e := p.s.Write(i, data[n:], Endpoint{}); k != 0 || e != Again || len(c.tx) != len(c.ownTX) {
		t.Fatal("failed growth changed queue", k, e)
	}
	store.full = false
	if k, e := p.s.Write(i, data[n:], Endpoint{}); k != len(data)-n || e != 0 || len(store.live) != 1 {
		t.Fatal("send growth", k, e)
	}
	p.s.Close(i)
	if len(store.live) != 1 {
		t.Fatal("released at close")
	}
	for steps := 0; !c.finSent; steps++ {
		if steps > 100 || w.SendDelay() == 0 {
			t.Fatal("stalled send", steps, c.sent)
		}
		w.PollMicros(w.micros + w.SendDelay())
	}
	got := make([]byte, 0, len(data))
	for len(got) < len(data) {
		b := p.take(ack | psh)
		if seq := u32(b[4:]); seq != p.ack+uint32(len(got)) {
			t.Fatal("out of order", seq)
		}
		got = append(got, b[20:]...)
	}
	p.take(ack | fin)
	if !bytes.Equal(got, data) {
		t.Fatal("moved queue changed")
	}
	p.ack += uint32(len(data) + 1)
	p.send(fin|ack, nil)
	p.take(ack)
	if len(store.live) != 0 || p.s.windowBytes != 0 {
		t.Fatal("send memory after ACK")
	}
}

// A read frees space, but an out-of-order span beyond the gap must
// survive both a wrap and a change of ring size.
func TestTCPWindowReceive(t *testing.T) {
	for _, tc := range []struct {
		name       string
		delay      uint64
		full, grow bool
	}{
		{"short", 500, false, false}, {"delayed", 10000, false, true}, {"full", 10000, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _, store, i := delayedPeer(t, tc.delay)
			c := &p.s.sockets[i]
			store.full = tc.full
			c.head = len(c.rx) - 15
			body := bytes.Repeat([]byte("ring"), len(c.rx)/8)
			c.receiveTCP(c.next, body, false)
			c.receiveTCP(c.next+4, []byte("tail"), false)
			got := make([]byte, len(body))
			if n, _, err := p.s.Receive(i, got, true, false); n != len(body) || err != 0 || len(store.live) != 0 {
				t.Fatal("peek", n, err)
			}
			if n, _, err := p.s.Read(i, got); n != len(body) || err != 0 || !bytes.Equal(body, got) {
				t.Fatal("read", n, err)
			}
			if (len(c.rx) > len(c.ownRX)) != tc.grow || (len(store.live) != 0) != tc.grow {
				t.Fatal("unexpected growth", len(c.rx))
			}
			c.receiveTCP(c.next, []byte("gap!"), false)
			if n, _, err := p.s.Read(i, got); n != 8 || err != 0 || string(got[:n]) != "gap!tail" {
				t.Fatal("reassembly", n, err)
			}
			p.s.SetAbortive(i, true)
			p.s.Close(i)
			if len(store.live) != 0 {
				t.Fatal("storage after reset")
			}
			fd, err := p.s.Open(UDP)
			if err != 0 || fd != i || len(c.rx) != len(c.ownRX) || c.used != 0 {
				t.Fatal("slot reuse", fd, err)
			}
		})
	}
}

// Competing hosts cannot commit the same spare capacity. A replacement
// ring counts against both limits while the old one is being copied.
func TestTCPWindowBudget(t *testing.T) {
	store := &testWindows{live: make(map[*byte]int)}
	w := &Switch{Buffers: store}
	var hosts [3]Stack
	for i := range hosts {
		s := &hosts[i]
		s.MAC[5] = byte(i + 1)
		if !w.Join(s) {
			t.Fatal("join", i)
		}
	}
	var rings [2][hostWindows / maxWindow][]byte
	for i := range rings {
		for j := range rings[i] {
			b := hosts[i].allocateWindow(maxWindow)
			if b == nil {
				t.Fatal("rejected early", i, j)
			}
			rings[i][j] = b
		}
		if hosts[i].allocateWindow(128<<10) != nil {
			t.Fatal("exceeded host limit", i)
		}
	}
	if w.windowBytes != totalWindows || hosts[2].allocateWindow(128<<10) != nil {
		t.Fatal("exceeded switch limit", w.windowBytes)
	}
	hosts[0].freeWindow(rings[0][0])
	rings[0][0] = hosts[2].allocateWindow(maxWindow)
	if rings[0][0] == nil {
		t.Fatal("space unavailable after return")
	}
	hosts[2].freeWindow(rings[0][0])
	rings[0][0] = nil
	for i, row := range rings {
		for _, b := range row {
			if b != nil {
				hosts[i].freeWindow(b)
			}
		}
	}
	if w.windowBytes != 0 || len(store.live) != 0 {
		t.Fatal("lost buffer", w.windowBytes)
	}
}

// The opposite stream in duplex traffic receives data. It needs its
// share of the NIC, but has no outgoing data sharing the measured rate.
func TestTCPWindowDuplex(t *testing.T) {
	p, w, _, i := delayedPeer(t, 10000)
	c := &p.s.sockets[i]
	c.txLen = 1
	w.share = 0
	w.bandwidth = 12000 // bytes/ms
	w.sampleAt = w.micros
	want := w.deliveryWindow(c)
	share := w.tcpShare()
	other, _ := host(16)
	if !w.Join(other) {
		t.Fatal("join")
	}
	q := &other.sockets[open(t, other, TCP)]
	q.delay, q.linkWindow, q.mss = c.delay, c.linkWindow, c.mss
	w.share = 0
	if got := w.deliveryWindow(c); got != want || w.tcpShare() != share/2 {
		t.Fatal("receiver reduced sender's rate", got, w.tcpShare())
	}
	q.txLen = 1
	w.share = 0
	if got := w.deliveryWindow(c); got != want/2 {
		t.Fatal("no sharing", got)
	}
	w.micros += sampleTime
	w.measureDelivery(1 << 20)
	if w.bandwidth > 15000 {
		t.Fatal("compressed ACK burst increased rate too fast", w.bandwidth)
	}
}

// Short paths stay within the controller's original flight limit. A
// single busy sender can borrow a bigger queue. It must also work with
// a full buffer pool or when the controller is shared.
func TestTCPShortSend(t *testing.T) {
	for _, tc := range []struct {
		name         string
		full, shared bool
		want         int
	}{
		{"single", false, false, firstWindow},
		{"pressure", true, false, len(BulkBuffer{})},
		{"shared", false, true, len(BulkBuffer{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, w, store, fd := delayedPeer(t, 500)
			store.full = tc.full
			p.s.AttachBulk(new(BulkBuffer))
			if tc.shared {
				q, _ := host(16)
				if !w.Join(q) {
					t.Fatal("second host")
				}
				i := open(t, q, TCP)
				q.sockets[i].linkWindow = 8192
				w.PollMicros(w.micros + 10)
			}
			c := &p.s.sockets[fd]
			c.cwnd = firstWindow
			c.txHead = len(c.tx) - 23
			b := make([]byte, firstWindow)
			for i := range b {
				b[i] = byte(i*13 + i/257)
			}
			n, e := p.s.Write(fd, b[:8192], Endpoint{})
			if e != 0 || n != 8192 || len(store.live) != 0 {
				t.Fatal("small write", n, e)
			}
			n, e = p.s.Write(fd, b[8192:], Endpoint{})
			if e != 0 || n+8192 != tc.want || len(c.tx) != tc.want || c.sent > w.tcpShare() || w.SendDelay() != 0 || p.s.windowBytes != w.windowBytes {
				t.Fatal("bad short-path queue", n, e, c.sent, len(c.tx), w.windowBytes)
			}
			if tx, rx := p.s.TCPBufferSizes(fd); tx != tc.want || rx != len(c.rx) {
				t.Fatal("active capacities", tx, rx)
			}
			if (len(store.live) == 1) != (tc.want == firstWindow) {
				t.Fatal("unexpected loan")
			}
			got := make([]byte, 0, tc.want)
			for len(got) < tc.want {
				end := len(got) + c.sent
				if end <= len(got) || c.sent > w.tcpShare() {
					t.Fatal("bad flight", c.sent)
				}
				for len(got) < end {
					frame := p.take(ack | psh)
					got = append(got, frame[20:]...)
				}
				p.ack += uint32(c.sent)
				p.send(ack, nil)
			}
			if !bytes.Equal(got, b[:tc.want]) || len(store.live) != 0 || w.windowBytes != 0 || len(c.tx) != len(c.ownTX) {
				t.Fatal("bad delivery or release")
			}
			if tx, rx := p.s.TCPBufferSizes(fd); tx != len(c.ownTX) || rx != len(c.rx) {
				t.Fatal("released capacities", tx, rx)
			}
		})
	}
}

// A delayed handshake alone cannot justify throttling an otherwise
// local transfer. One compressed ACK on a delayed path is not enough
// evidence to stop pacing, either.
func TestTCPDataRTTAfterSlowHandshake(t *testing.T) {
	for _, tc := range []struct {
		name   string
		flight [2]uint64
		pace   bool
	}{
		{"short", [2]uint64{200, 150}, false},
		{"compressed", [2]uint64{10000, 150}, true},
		{"delayed", [2]uint64{150, 10000}, true},
		{"boundary", [2]uint64{1000, minDelay / 2}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, w, _, i := delayedPeer(t, 10000)
			c := &p.s.sockets[i]
			data := make([]byte, c.mss)
			for _, delay := range tc.flight {
				if c.delay == 0 {
					t.Fatal("stopped pacing after only one data sample")
				}
				w.PollMicros(max(w.micros, c.nextSend))
				if n, e := p.s.Write(i, data, Endpoint{}); n != len(data) || e != 0 {
					t.Fatal("write", n, e)
				}
				frame := p.take(ack | psh)
				if len(frame)-20 != len(data) {
					t.Fatal("segment size", len(frame))
				}
				w.PollMicros(w.micros + delay)
				p.ack += uint32(len(data))
				p.send(ack, nil)
			}
			if (c.delay != 0) != tc.pace || !tc.pace && c.nextSend != 0 || c.sent != 0 || c.txLen != 0 {
				t.Fatal("wrong pacing state", c.delay, c.nextSend, c.sent, c.txLen)
			}
			if !tc.pace {
				c.cwnd = len(c.ownTX)
				n, e := p.s.Write(i, make([]byte, c.cwnd), Endpoint{})
				if n != c.cwnd || e != 0 || c.sent != n || w.SendDelay() != 0 {
					t.Fatal("still throttled after two short flights", n, e, c.sent, w.SendDelay())
				}
			}
		})
	}
}
