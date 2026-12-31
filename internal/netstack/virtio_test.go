package netstack

import (
	"bytes"
	"testing"
)

type segments struct {
	gather
	mss int
}

func (g *segments) SendSegments(h, a, b []byte, mss int) bool {
	g.mss = mss
	return g.SendTCP(h, a, b)
}

func TestVirtIOSend(t *testing.T) {
	for _, mode := range []string{"accepted", "declined", "local", "detached"} {
		t.Run(mode, func(t *testing.T) {
			p, w := batchPeer(t)
			g := &segments{}
			g.accept = mode != "declined"
			w.Connect(p.w)
			w.Segments = g
			p.s.link = w
			other, _ := host(21)
			if mode == "local" {
				other.MAC = p.mac
			}
			if !w.Join(other) {
				t.Fatal("join")
			}
			if mode == "detached" {
				w.Leave(p.s)
			}
			w.Attach(make([]Frame, 5))
			c := &p.s.sockets[p.fd]
			c.txHead = len(c.tx) - 23
			data := bytes.Repeat([]byte{3, 7, 1, 8, 9}, 901)
			sent := p.s.Sent
			if n, e := p.s.Write(p.fd, data, Endpoint{}); n != len(data) || e != 0 || c.sent != n || p.s.Sent-sent != 4 {
				t.Fatal("send", n, e, c.sent, p.s.Sent-sent)
			}
			switch mode {
			case "accepted":
				h := g.header
				if g.calls != 1 || len(h) != 54 || g.mss != 1460 || u32(h[38:]) != p.ack ||
					int(u16(h[16:])) != 40+len(data) || checksum(h[14:34], 0) != 0 ||
					u16(h[50:]) != ^checksum(nil, pseudo(p.s.Address, p.remote.IP, TCP, len(data)+20)) ||
					!bytes.Equal(g.first, data[:23]) || !bytes.Equal(g.second, data[23:]) {
					t.Fatal("incorrect segmentation request")
				}
				p.quiet()
				// Duplicate ACKs still repair only the first MSS, in software.
				for range 3 {
					p.send(ack, nil)
				}
				b := p.take(ack | psh)
				if u32(b[4:]) != p.ack || !bytes.Equal(b[20:], data[:1460]) || g.calls != 1 {
					t.Fatal("bad repair")
				}
				p.quiet()
			case "local":
				if g.calls != 0 || w.tail-w.head != 4 {
					t.Fatal("bypassed a local destination")
				}
				p.quiet()
			default:
				if (mode == "declined") != (g.calls != 0) {
					t.Fatal("detached host used controller")
				}
				for i := 0; i < len(data); i += c.mss {
					b := p.take(ack | psh)
					if u32(b[4:]) != p.ack+uint32(i) || !bytes.Equal(b[20:], data[i:min(i+c.mss, len(data))]) {
						t.Fatal("fallback")
					}
				}
			}
			w.Connect(p.w)
			if w.Segments != nil {
				t.Fatal("stale controller")
			}
		})
	}
}

// Construct a receive buffer independently of the sender. Start just
// below sequence wrap and provide a partial checksum for the controller.
func (p *peer) virtio(data []byte) []byte {
	b := make([]byte, VirtIOHeader+54+len(data))
	copy(b, []byte{1, 1, 54, 0, 180, 5, 34, 0, 16, 0, 1, 0})
	f := b[VirtIOHeader:]
	copy(f, p.s.MAC[:])
	copy(f[6:], p.mac[:])
	put16(f[12:], etherIP)
	ip := f[14:]
	ip[0], ip[8], ip[9] = 0x45, 64, TCP
	put16(ip[2:], uint16(len(ip)))
	put32(ip[12:], uint32(p.remote.IP))
	put32(ip[16:], uint32(p.s.Address))
	put16(ip[10:], checksum(ip[:20], 0))
	q := ip[20:]
	put16(q, p.remote.Port)
	put16(q[2:], p.s.Local(p.fd).Port)
	put32(q[4:], p.seq)
	put32(q[8:], p.ack)
	q[12], q[13] = 0x50, ack|psh
	put16(q[14:], p.window)
	put16(q[16:], ^checksum(nil, pseudo(p.remote.IP, p.s.Address, TCP, len(q))))
	copy(q[20:], data)
	return b
}

func TestVirtIOReceive(t *testing.T) {
	p, w := batchPeer(t)
	data := bytes.Repeat([]byte("abcde"), 13099) // 65535-byte IPv4 packet
	b := p.virtio(data)
	var h [VirtIOHeader]byte
	for i := range h {
		h[i] = 0xff
	}
	VirtIOTCP(h[:], 1460)
	if !bytes.Equal(h[:], []byte{1, 1, 54, 0, 180, 5, 34, 0, 16, 0, 0, 0}) {
		t.Fatal("bad virtio header", h)
	}
	c := &p.s.sockets[p.fd]
	c.head = len(c.rx) - 17
	// Plain inputs must never gain permission to exceed the MTU.
	w.InputChecked(b[VirtIOHeader:], true)
	for i := 0; i <= VirtIOHeader+54; i++ {
		w.InputVirtIO(b[:i])
	}
	w.InputVirtIO(b[:len(b)-1])
	for _, m := range []struct {
		index int
		value byte
	}{
		{0, 4}, {1, 4}, {1, 0}, {4, 181}, {6, 35}, {8, 17}, {10, 2}, {11, 1},
		{26, 0x44}, {32, 0x20}, {35, UDP}, {58, 0x40}, {59, syn | ack}, {59, rst},
	} {
		copyB := bytes.Clone(b)
		copyB[m.index] = m.value
		w.InputVirtIO(copyB)
	}
	b[4], b[5] = 0, 0
	w.InputVirtIO(b)
	b[4], b[5] = 180, 5
	b[36] ^= 1
	w.InputVirtIO(b)
	b[36] ^= 1
	// A valid full checksum cannot substitute for NEEDS_CSUM on GSO.
	for _, flag := range []byte{0, dataValid} {
		full := bytes.Clone(b)
		full[0] = flag
		q := full[VirtIOHeader+34:]
		put16(q[16:], checksum(q, 0))
		w.InputVirtIO(full)
	}
	// A partial TCP checksum must contain the IPv4 pseudo-header sum.
	b[VirtIOHeader+50] ^= 1
	w.InputVirtIO(b)
	b[VirtIOHeader+50] ^= 1
	if c.used != 0 || c.next != p.seq || c.err != 0 {
		t.Fatal("accepted a malformed group")
	}
	p.quiet()
	w.InputVirtIO(b)
	p.seq += uint32(len(data))
	p.expectACK()
	got := make([]byte, len(data))
	if n, _, err := p.s.Read(p.fd, got); err != 0 || n != len(data) || !bytes.Equal(got, data) {
		t.Fatal("receive group", n, err)
	}
}

func TestVirtIOPartialUDP(t *testing.T) {
	p, w := batchPeer(t)
	fd := open(t, p.s, UDP)
	if p.s.Bind(fd, Endpoint{Port: 1234}) != 0 {
		t.Fatal("bind")
	}
	b := p.virtio(nil)
	b[1], b[8] = 0, 6
	ip := b[VirtIOHeader+14:]
	ip[9] = UDP
	put16(ip[10:], 0)
	put16(ip[10:], checksum(ip[:20], 0))
	u := ip[20:]
	clear(u)
	put16(u, 3000)
	put16(u[2:], 1234)
	put16(u[4:], uint16(len(u)))
	put16(u[6:], ^checksum(nil, pseudo(p.remote.IP, p.s.Address, UDP, len(u))))
	put16(u[8:], checksum(u, 0)) // Force a zero sum, transmitted as 0xffff.
	w.InputVirtIO(b)
	var got [12]byte
	if n, _, e := p.s.Read(fd, got[:]); n != len(got) || e != 0 || u16(u[6:]) != 0xffff || !bytes.Equal(got[:], u[8:]) {
		t.Fatal("UDP checksum", n, e)
	}
}

// Use the scaled, short path selected for an external VirtIO peer.
// A short RTT must not activate pacing or relax the memory limits.
func TestVirtIOWindow(t *testing.T) {
	p, w, pool, fd := delayedPeer(t, 1)
	c := &p.s.sockets[fd]
	if c.delay != 0 || !c.scaled || c.linkWindow == 0 {
		t.Fatal("test needs a local connection")
	}
	base := w.wireWindow(c)
	w.Segments = &segments{}
	if !w.segmented(c) || w.wireWindow(c) != min(16*base, maxWindow) {
		t.Fatal("unexpected segmented share", base, w.wireWindow(c))
	}
	original := len(c.rx)
	pool.full = true
	p.s.tuneReceive(c, original)
	if len(c.rx) != original || p.s.windowBytes != 0 || w.windowBytes != 0 {
		t.Fatal("borrowed under pressure")
	}
	pool.full = false
	p.s.tuneReceive(c, original)
	if len(c.rx) != 2*original || len(pool.live) != 1 {
		t.Fatal("failed to grow a busy receive ring")
	}
	c.scaled = false
	if w.segmented(c) || w.wireWindow(c) != base {
		t.Fatal("unscaled growth")
	}
	c.scaled = true
	c.delay = minDelay
	if w.segmented(c) || w.wireWindow(c) != min(maxWindow, base*minDelay/1000) {
		t.Fatal("used fast-path share during pacing")
	}
	c.delay = 0
	w.CoalesceTCP = true
	w.Connect(p.w)
	if w.Segments != nil || w.CoalesceTCP || w.wireWindow(c) != base {
		t.Fatal("stale capabilities after reconnect")
	}
}

// Leave ordinary links and paced connections alone. On MMIO, send a
// cumulative ACK on the last completed descriptor even for a short run.
func TestTCPCompletedBatch(t *testing.T) {
	p, w := batchPeer(t)
	c := &p.s.sockets[p.fd]
	w.CoalesceTCP = true
	w.LocalTCPBudget = 128 << 10
	c.scaled = true
	c.linkWindow = w.LocalTCPBudget
	c.advertised = c.room()
	send := func() {
		p.send(ack, make([]byte, MTU-40))
		p.seq += MTU - 40
	}
	w.BeginInput()
	for range 15 {
		send()
		p.quiet()
	}
	send()
	p.expectACK()
	for range 3 {
		send()
		p.quiet()
	}
	w.EndInput()
	p.expectACK()
	p.quiet()
	w.BeginInput()
	send()
	p.quiet()
	p.fullSegment() // PSH ends a run
	p.expectACK()
	p.quiet()
	send()
	p.quiet()
	p.seq += 8
	p.send(ack, []byte("gap"))
	p.seq -= 8
	p.expectACK()
	p.expectACK()
	p.send(ack, []byte("12345678"))
	p.seq += 11
	p.expectACK()
	w.EndInput()
	p.quiet()
}

func TestTCPBatchLimits(t *testing.T) {
	for _, mode := range []string{"ordinary", "unscaled", "routed", "narrow", "paced", "filling"} {
		t.Run(mode, func(t *testing.T) {
			p, w := batchPeer(t)
			c := &p.s.sockets[p.fd]
			w.CoalesceTCP = mode != "ordinary"
			w.LocalTCPBudget = 128 << 10
			c.scaled = mode != "unscaled"
			if mode != "routed" {
				c.linkWindow = w.LocalTCPBudget
			}
			c.advertised = c.room()
			switch mode {
			case "paced":
				c.delay = minDelay
			case "narrow":
				c.advertised = 4096
			case "filling":
				c.used = len(c.rx) - 2*(MTU-40)
			}
			w.BeginInput()
			send := func() { p.send(ack, make([]byte, MTU-40)); p.seq += MTU - 40 }
			send()
			if mode != "paced" && mode != "filling" {
				p.quiet()
				send()
			}
			p.expectACK()
			w.EndInput()
			p.quiet()
		})
	}
}

func TestTCPBatchPush(t *testing.T) {
	p, w := batchPeer(t)
	c := &p.s.sockets[p.fd]
	w.CoalesceTCP = true
	w.LocalTCPBudget = 128 << 10
	c.linkWindow = w.LocalTCPBudget
	c.scaled = true
	data := make([]byte, 2*c.mss+3)
	if n, e := p.s.Write(p.fd, data, Endpoint{}); n != len(data) || e != 0 {
		t.Fatal(n, e)
	}
	for range 2 {
		if len(p.take(ack)) != 20+c.mss {
			t.Fatal("short middle segment")
		}
	}
	if len(p.take(ack|psh)) != 23 {
		t.Fatal("tail")
	}
	p.quiet()
}

// Outgoing full-sized packets still need their entire payload even
// while a hole in the other direction calls for a selective ACK.
func TestTCPBatchDuplex(t *testing.T) {
	p, w := batchPeer(t)
	c := &p.s.sockets[p.fd]
	w.CoalesceTCP = true
	w.LocalTCPBudget = 128 << 10
	c.linkWindow = w.LocalTCPBudget
	c.scaled, c.sack = true, true
	p.seq += 11
	p.send(ack, []byte("tail"))
	p.seq -= 11
	if b := p.expectACK(); len(b) != 32 || c.count != 1 {
		t.Fatal("missing selective ACK")
	}
	data := bytes.Repeat([]byte{3, 5, 7}, c.mss)
	if n, e := p.s.Write(p.fd, data, Endpoint{}); n != len(data) || e != 0 {
		t.Fatal(n, e)
	}
	for i := range 3 {
		flags := byte(ack)
		if i == 2 {
			flags |= psh
		}
		b := p.take(flags)
		if len(b) != 20+c.mss || b[12]>>4 != 5 || !bytes.Equal(b[20:], data[i*c.mss:(i+1)*c.mss]) {
			t.Fatal("data segment lost space to ACK options")
		}
	}
	p.quiet()
}
