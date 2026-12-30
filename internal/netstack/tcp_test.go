package netstack

import (
	"bytes"
	"testing"
)

// A scripted TCP peer. It sends valid wire packets with selected sequence
// numbers and ACKs so tests can reproduce loss, duplicates and reordering.
type peer struct {
	t        *testing.T
	s        *Stack
	w        *wire
	fd       int
	remote   Endpoint
	mac      MAC
	seq, ack uint32
	window   uint16
	shift    byte // of its window, if it can do that
}

func dial(t *testing.T) *peer {
	s, w := host(15)
	p := &peer{t: t, s: s, w: w, fd: open(t, s, TCP), remote: Endpoint{s.Gateway, 443}, mac: MAC{2, 0, 0, 0, 0, 2}, seq: 0xfffffff8, window: 65535}
	s.neighbors[0] = neighbor{p.remote.IP, p.mac, 60000}
	s.sequence = 0xfffefff8 // both byte streams wrap shortly after the SYN
	if s.Connect(p.fd, p.remote) != InProgress || s.Events(p.fd) != 0 {
		t.Fatal("connect did not start asynchronously")
	}
	synPacket := p.take(syn)
	p.ack = u32(synPacket[4:]) + 1
	return p
}

func (p *peer) take(flags byte) []byte {
	p.t.Helper()
	f := p.w.take(p.t, etherIP)
	h, b := f[14:34], f[34:]
	if checksum(h, 0) != 0 || h[9] != TCP || checksum(b, pseudo(p.s.Address, p.remote.IP, TCP, len(b))) != 0 ||
		u16(b[2:]) != p.remote.Port || b[13] != flags {
		p.t.Fatalf("invalid segment: %x", b[:20])
	}
	return b
}

func (p *peer) send(flags byte, data []byte) {
	p.sendOptions(flags, data, nil)
}

func (p *peer) sendOptions(flags byte, data, options []byte) {
	size := 20 + len(options)
	if flags&syn != 0 {
		size += 4
	}
	if flags&syn != 0 && p.shift != 0 {
		size += 4
	}
	b := make([]byte, size+len(data))
	put16(b, p.remote.Port)
	put16(b[2:], p.s.Local(p.fd).Port)
	put32(b[4:], p.seq)
	put32(b[8:], p.ack)
	b[12], b[13] = byte(size/4)<<4, flags
	put16(b[14:], p.window)
	if flags&syn != 0 {
		copy(b[20:], []byte{2, 4, 5, 180}) // MSS 1460
		if p.shift != 0 {
			copy(b[24:], []byte{3, 3, p.shift, 0})
		}
	}
	copy(b[size-len(options):size], options)
	copy(b[size:], data)
	put16(b[16:], checksum(b, pseudo(p.remote.IP, p.s.Address, TCP, len(b))))
	p.s.inputTCP(p.remote.IP, b)
}

func (p *peer) establish() {
	p.send(syn|ack, nil)
	p.seq++
	got := p.take(ack)
	if u32(got[8:]) != p.seq || u32(got[4:]) != p.ack || p.s.Events(p.fd) != Writable {
		p.t.Fatal("bad handshake")
	}
}

func TestTCPReceive(t *testing.T) {
	p := dial(t)
	p.establish()
	p.seq += 3
	p.send(ack, []byte("def")) // waiting for abc
	p.seq -= 3
	if u32(p.take(ack)[8:]) != p.seq || p.s.Events(p.fd)&Readable != 0 {
		t.Fatal("accepted a gap")
	}
	p.send(ack, []byte("abcd"))
	p.take(ack)
	p.seq += 3
	p.send(ack, []byte("def")) // overlaps d
	p.take(ack)
	p.seq += 3
	p.send(ack|fin, []byte("gh"))
	p.seq += 3
	if u32(p.take(ack)[8:]) != p.seq || p.s.Events(p.fd)&ReadClosed == 0 {
		t.Fatal("incorrect FIN sequence")
	}
	var b [20]byte
	n, _, err := p.s.Read(p.fd, b[:])
	if err != 0 || string(b[:n]) != "abcdefgh" {
		t.Fatalf("read %q, errno %d", b[:n], err)
	}
	if n, _, err := p.s.Read(p.fd, b[:]); err != 0 || n != 0 {
		t.Fatal("missing EOF")
	}
	// A peer FIN closes only our read side.
	if n, err := p.s.Write(p.fd, []byte("ok"), Endpoint{}); err != 0 || n != 2 {
		t.Fatal("lost write side")
	}
	p.take(psh | ack)
	p.s.Close(p.fd)
	if u32(p.take(ack | fin)[4:]) != p.ack+2 {
		t.Fatal("FIN preceded data")
	}
	p.ack += 3
	p.send(ack, nil)
	p.s.Poll(1)
	if p.s.find(TCP, p.s.Local(p.fd).Port) != nil {
		t.Fatal("closed connection retained")
	}
}

func TestTCPFlowControlAndRetransmit(t *testing.T) {
	p := dial(t)
	p.window = 100
	p.establish()
	payload := bytes.Repeat([]byte("123456789"), 4000)
	n, err := p.s.Write(p.fd, payload, Endpoint{})
	if err != 0 || n != 32768 || p.s.Events(p.fd)&Writable != 0 {
		t.Fatal("bad write limit")
	}
	if _, err := p.s.Write(p.fd, payload, Endpoint{}); err != Again {
		t.Fatal("write past buffer")
	}
	first := p.take(psh | ack)
	if !bytes.Equal(first[20:], payload[:100]) || len(p.w.frames) != 0 {
		t.Fatal("peer window exceeded")
	}
	p.s.Poll(499)
	if len(p.w.frames) != 0 {
		t.Fatal("premature retransmit")
	}
	p.s.Poll(500)
	if !bytes.Equal(first, p.take(psh|ack)) {
		t.Fatal("failed to resend unacknowledged bytes")
	}
	p.window = 0
	p.ack += 100
	p.send(ack, nil)
	if p.s.Events(p.fd)&Writable == 0 {
		t.Fatal("write readiness missing after ACK")
	}
	p.s.Poll(1000)
	if got := p.take(psh | ack); len(got) != 21 || got[20] != payload[100] {
		t.Fatal("bad zero window probe")
	}
	p.window = 65535
	p.ack++
	p.send(ack, nil)
	if n, err := p.s.Write(p.fd, payload[32768:32869], Endpoint{}); err != 0 || n != 101 {
		t.Fatal("cannot wrap transmit ring")
	}
	end := 32869
	for pos := 101; pos < end; {
		segment := p.take(psh | ack)
		n := len(segment) - 20
		if u32(segment[4:]) != p.ack || n == 0 || n > 1460 || !bytes.Equal(segment[20:], payload[pos:pos+n]) {
			t.Fatalf("wrong bytes at offset %d", pos)
		}
		pos += n
		p.ack += uint32(n)
		p.send(ack, nil)
	}
	if p.s.Retransmits != 2 || len(p.w.frames) != 0 {
		t.Fatal("unexpected final retransmissions")
	}
}

func TestTCPErrors(t *testing.T) {
	p := dial(t)
	p.send(rst|ack, nil)
	if p.s.Status(p.fd) != Refused || p.s.Events(p.fd)&Error == 0 {
		t.Fatal("connection refusal lost")
	}
	p = dial(t)
	p.establish()
	p.seq++
	p.send(rst, nil)
	if p.s.Status(p.fd) != 0 {
		t.Fatal("out-of-window reset accepted")
	}
	p.seq--
	p.send(rst, nil)
	if _, _, err := p.s.Read(p.fd, nil); err != ResetByPeer {
		t.Fatal("reset lost")
	}
	p = dial(t)
	for i := 1; i <= 7; i++ {
		p.s.Poll(uint64(i) * 5000)
	}
	if p.s.Status(p.fd) != TimedOut || p.s.Retransmits != 6 {
		t.Fatal("SYN timeout")
	}
}

func listen(t *testing.T) *peer {
	t.Helper()
	s, w := host(15)
	p := &peer{t: t, s: s, w: w, fd: open(t, s, TCP), remote: Endpoint{s.Gateway, 45678}, mac: MAC{2, 0, 0, 0, 0, 2}, seq: 0xfffffffe, window: 65535}
	s.neighbors[0] = neighbor{p.remote.IP, p.mac, 60000}
	if s.Bind(p.fd, Endpoint{Port: 2323}) != 0 || s.Listen(p.fd, 1) != 0 {
		t.Fatal("listen")
	}
	return p
}

func (p *peer) knock() {
	p.t.Helper()
	p.send(syn, nil)
	b := p.take(syn | ack)
	if u32(b[8:]) != p.seq+1 || u16(b) != 2323 || !bytes.Equal(b[20:24], []byte{2, 4, 5, 180}) {
		p.t.Fatal("invalid SYN/ACK")
	}
	p.seq++
	p.ack = u32(b[4:]) + 1
}

func TestDeferredTCPAccept(t *testing.T) {
	p := listen(t)
	s, l := p.s, p.fd
	s.SetDeferAccept(l, 3)
	p.knock()
	s.Poll(500)
	p.take(syn | ack) // retransmitted before the handshake completed
	p.send(ack, nil)
	s.Poll(3499)
	if _, err := s.Accept(l); err != Again || s.Events(l) != 0 {
		t.Fatal("empty connection delivered before the timeout")
	}
	if info := s.TCPInfo(l); info[0] != 10 || info[6] != 1 || info[7] != 1 {
		t.Fatal("listener queue", info)
	}
	s.Poll(3500)
	if s.Events(l) != Readable {
		t.Fatal("timeout did not wake listener")
	}
	fd, err := s.Accept(l)
	if err != 0 {
		t.Fatal(err)
	}
	if info := s.TCPInfo(fd); info[0]&255 != 1 || info[2] != 500000 || info[4] == 0 ||
		info[15] != MTU || info[20] != 4 || info[25] != 1 {
		t.Fatal("connection statistics", info)
	}
	p = listen(t)
	s, l = p.s, p.fd
	s.SetDeferAccept(l, 10)
	p.knock()
	p.send(ack, nil)
	p.send(ack|psh, []byte("query"))
	if s.Events(l) != Readable {
		t.Fatal("first data did not wake listener")
	}
	fd, err = s.Accept(l)
	if err != 0 || s.Events(fd)&Readable == 0 {
		t.Fatal("missing data")
	}
}

func TestTCPAccept(t *testing.T) {
	p := listen(t)
	s, l := p.s, p.fd
	p.knock()
	if _, err := s.Accept(l); err != Again || s.Events(l) != 0 {
		t.Fatal("accepted incomplete handshake")
	}
	// A lost SYN/ACK can trigger a retransmission on either side.
	p.seq--
	p.send(syn, nil)
	p.seq++
	if got := p.take(syn | ack); u32(got[4:])+1 != p.ack {
		t.Fatal("duplicate SYN changed our sequence")
	}
	s.Poll(500)
	p.take(syn | ack)
	p.ack++
	p.send(ack, []byte("bad ack"))
	p.ack--
	p.seq++
	p.send(ack, []byte("gap"))
	p.seq--
	if s.Events(l) != 0 || len(p.w.frames) != 0 {
		t.Fatal("bad ACK completed handshake")
	}
	p.send(ack|psh, []byte("hello"))
	p.seq += 5
	if u32(p.take(ack)[8:]) != p.seq || s.Events(l) != Readable {
		t.Fatal("lost data in handshake")
	}
	fd, err := s.Accept(l)
	if err != 0 || fd == l || s.Events(l) != 0 || s.Events(fd) != Readable|Writable {
		t.Fatal("accept")
	}
	if ep, err := s.Peer(fd); ep != p.remote || err != 0 || s.Local(fd) != s.Local(l) {
		t.Fatal("endpoints")
	}
	var buf [16]byte
	if n, _, err := s.Read(fd, buf[:]); err != 0 || string(buf[:n]) != "hello" {
		t.Fatal("lost first bytes")
	}
	if n, err := s.Write(fd, []byte("ok"), Endpoint{}); n != 2 || err != 0 || string(p.take(ack | psh)[20:]) != "ok" {
		t.Fatal("server reply")
	}
	// A closing socket keeps its own tuple while the listener is reused.
	s.Close(fd)
	p.take(fin | ack)
	s.Close(l)
	l = open(t, s, TCP)
	if s.Bind(l, Endpoint{Port: 2323}) != 0 || s.Listen(l, 1) != 0 {
		t.Fatal("cannot restart listener")
	}
	old := *p
	old.ack += 3
	p.fd = l
	p.remote.Port++
	p.knock()
	old.send(fin|ack, nil)
	old.take(ack)
	s.Poll(501)
	p.send(ack|fin, nil)
	p.take(ack)
	if next, err := s.Accept(l); err != 0 || s.Events(next)&ReadClosed == 0 {
		t.Fatal("lost FIN with handshake")
	}
}

// A client that still has a connection from before a restart learns that it is
// gone, whether or not a program listens at the port.
func TestTCPUnknownConnection(t *testing.T) {
	p := listen(t)
	p.ack = 12345
	for range 2 {
		for _, flags := range []byte{ack, ack | psh, ack | fin} {
			p.send(flags, []byte("GET"))
			if b := p.take(rst); u32(b[4:]) != p.ack || u16(b) != 2323 {
				t.Fatalf("invalid reset: %x", b)
			}
		}
		// Two machines must not answer each other's resets.
		p.send(rst, nil)
		p.send(rst|ack, nil)
		if len(p.w.frames) != 0 {
			t.Fatal("answered a reset")
		}
		p.s.Close(p.fd)
		p.s.sockets[p.fd].port = 2323 // for the address in send
	}
	p.send(syn, nil)
	if len(p.w.frames) != 0 {
		t.Fatal("told that a port is closed")
	}
}

func TestTCPListenRecovery(t *testing.T) {
	p := listen(t)
	s := p.s
	p.send(ack, nil)
	p.take(rst)
	p.send(syn|fin, nil)
	if _, ready := s.pendingTCP(&s.sockets[p.fd]); len(p.w.frames) != 0 || ready {
		t.Fatal("accepted unexpected traffic")
	}
	p.knock()
	p.send(rst, nil)
	p.knock()
	for i := 1; i <= 3; i++ {
		s.Poll(uint64(i) * 5000)
		p.take(syn | ack)
	}
	s.Poll(20000)
	p.knock()
	p.send(ack, nil)
	s.Close(p.fd)
	for i := range s.sockets {
		if s.Valid(i) {
			t.Fatal("listener leaked a pending socket")
		}
	}
}

// Several clients at once, more than the backlog, and a restart with a
// connection that is still open.
func TestTCPListen(t *testing.T) {
	s, w := host(15)
	l := open(t, s, TCP)
	if s.Bind(l, Endpoint{Port: 80}) != 0 || s.Listen(l, 2) != 0 {
		t.Fatal("listen")
	}
	client := func(i int) *peer {
		p := &peer{t: t, s: s, w: w, fd: l, remote: Endpoint{0x08080808, uint16(1000 + i)}, mac: MAC{2, 0, 0, 0, 0, 2}, seq: 100, window: 65535}
		s.neighbors[0] = neighbor{s.Gateway, p.mac, 1 << 40} // not on the local network
		return p
	}
	connect := func(i int) *peer {
		p := client(i)
		p.send(syn, nil)
		p.ack = u32(p.take(syn | ack)[4:]) + 1
		p.seq++
		p.send(ack, nil)
		return p
	}
	a, b := connect(0), connect(1)
	c := client(2)
	c.send(syn, nil)
	if len(w.frames) != 0 {
		t.Fatal("exceeded the backlog")
	}
	if s.Events(l) != Readable {
		t.Fatal("listener is not readable")
	}
	fds := map[uint16]int{}
	for range 2 {
		i, err := s.Accept(l)
		if err != 0 {
			t.Fatal(err)
		}
		peer, _ := s.Peer(i)
		fds[peer.Port] = i
	}
	if _, err := s.Accept(l); err != Again || s.Events(l) != 0 {
		t.Fatal("accepted a third connection")
	}
	for i, p := range []*peer{a, b} {
		p.send(ack|psh, []byte{'a' + byte(i)})
		p.take(ack)
		var got [4]byte
		if n, _, err := s.Read(fds[p.remote.Port], got[:]); err != 0 || n != 1 || got[0] != 'a'+byte(i) {
			t.Fatal("connections are mixed up")
		}
	}
	s.Close(l)
	l = open(t, s, TCP)
	if s.Bind(l, Endpoint{Port: 80}) != 0 || s.Listen(l, 16) != 0 {
		t.Fatal("a connection blocks the port")
	}
	// One listener never gets all sockets.
	accepted := 2
	for i := 10; i < 10+MaxSockets; i++ {
		p := client(i)
		p.send(syn, nil)
		if len(w.frames) == 0 {
			break
		}
		p.ack = u32(p.take(syn | ack)[4:]) + 1
		p.seq++
		p.send(ack, nil)
		if _, err := s.Accept(l); err != 0 {
			t.Fatal(err)
		}
		accepted++
	}
	if accepted != MaxSockets/2 {
		t.Fatalf("%d connections of one listener", accepted)
	}
}

// A peer whose window update got lost asks with an empty segment of an old
// sequence number, as Linux does. Without an answer it would wait forever.
func TestTCPWindowProbe(t *testing.T) {
	p := dial(t)
	p.establish()
	chunk := make([]byte, 1024)
	for range 128 {
		p.send(ack, chunk)
		p.seq += uint32(len(chunk))
		p.take(ack)
	}
	probe := func() uint16 {
		t.Helper()
		p.seq--
		p.send(ack, nil)
		p.seq++
		got := p.take(ack)
		if u32(got[8:]) != p.seq {
			t.Fatal("wrong answer to a probe")
		}
		return u16(got[14:])
	}
	if window := probe(); window != 0 {
		t.Fatalf("window %d with a full buffer", window)
	}
	if n, _, err := p.s.Read(p.fd, make([]byte, 128<<10)); n != 128<<10 || err != 0 {
		t.Fatal("lost data")
	}
	p.take(ack) // the update, which does not arrive
	if window := probe(); window != 65535 {
		t.Fatalf("window %d with an empty buffer", window)
	}
	p.send(ack, nil)
	if len(p.w.frames) != 0 {
		t.Fatal("answered an ordinary ACK")
	}
}

// The other end may still have a connection of the same ports from before
// this machine started again. It gives that up when it gets a reset.
func TestTCPHalfOpen(t *testing.T) {
	p := dial(t)
	right := p.ack
	p.ack += 1000
	p.send(ack, nil)
	if got := p.take(rst); u32(got[4:]) != p.ack {
		t.Fatal("wrong sequence number of the reset")
	}
	p.ack = right
	p.establish()
}

// Both windows count larger units if, and only if, both ends offer that.
func TestTCPWindowScaling(t *testing.T) {
	offer := []byte{1, 3, 3, windowShift}
	for _, shift := range []byte{0, 7} {
		for _, passive := range []bool{false, true} {
			var p *peer
			var first []byte
			if passive {
				p = listen(t)
				p.shift = shift
				p.send(syn, nil)
				first = p.take(syn | ack)
				p.seq++
				p.ack = u32(first[4:]) + 1
				p.send(ack, nil)
				p.fd, _ = p.s.Accept(p.fd)
			} else {
				s, w := host(15)
				p = &peer{t: t, s: s, w: w, fd: open(t, s, TCP), remote: Endpoint{s.Gateway, 443}, mac: MAC{2, 0, 0, 0, 0, 2}, window: 65535, shift: shift}
				s.neighbors[0] = neighbor{p.remote.IP, p.mac, 60000}
				s.Connect(p.fd, p.remote)
				first = p.take(syn)
				p.ack = u32(first[4:]) + 1
				p.send(syn|ack, nil)
				p.seq++
				p.take(ack)
			}
			var options []byte
			if !passive || shift != 0 {
				options = append(options, offer...)
			}
			if !passive {
				options = append(options, 1, 1, 4, 2)
			}
			if !bytes.Equal(first[24:], options) || u16(first[14:]) != 65535 {
				t.Fatalf("shift %d, passive %v: SYN % x", shift, passive, first[14:])
			}
			want := 65535
			if shift != 0 {
				want = 128 << 10 >> windowShift
			}
			p.window = 2
			p.send(ack|psh, nil)
			p.seq--
			p.send(ack, nil)
			p.seq++
			if got := int(u16(p.take(ack)[14:])); got != want {
				t.Fatalf("shift %d, passive %v: window %d, not %d", shift, passive, got, want)
			}
			p.s.Write(p.fd, make([]byte, 1000), Endpoint{})
			if got := len(p.take(ack|psh)) - 20; got != 2<<shift || len(p.w.frames) != 0 {
				t.Fatalf("shift %d, passive %v: sent %d bytes to a window of 2", shift, passive, got)
			}
		}
	}
}

func TestTCPReassembly(t *testing.T) {
	p := dial(t)
	p.establish()
	c := &p.s.sockets[p.fd]
	c.head = len(c.rx) - 5
	first := p.seq
	send := func(offset uint32, data string, flags byte, want uint32) {
		t.Helper()
		p.seq = first + offset
		p.send(ack|flags, []byte(data))
		if got := u32(p.take(ack)[8:]); got != first+want {
			t.Fatalf("ACK %d, want %d", got-first, want)
		}
	}
	send(10, "klm", fin, 0)
	send(5, "fgh", 0, 0)
	send(7, "XijX", 0, 0)
	send(3, "de", 0, 0)
	send(128<<10, "outside", 0, 0)
	if p.s.Events(p.fd)&(ReadClosed|Readable) != 0 {
		t.Fatal("hole delivered early")
	}
	send(0, "ab", 0, 2)
	var b [20]byte
	n, _, _ := p.s.Read(p.fd, b[:])
	if n != 2 {
		t.Fatal(n)
	}
	send(1, "XcX", 0, 14)
	k, _, err := p.s.Read(p.fd, b[n:])
	if err != 0 || string(b[:n+k]) != "abcdefghijklm" || !c.eof {
		t.Fatalf("reassembled %q", b[:n+k])
	}
}

func TestTCPFastRetransmit(t *testing.T) {
	p := dial(t)
	p.establish()
	p.s.Write(p.fd, bytes.Repeat([]byte("ab"), 2000), Endpoint{})
	first := p.take(ack | psh)
	p.take(ack | psh)
	p.take(ack | psh)
	p.send(ack, nil)
	p.send(ack, nil)
	if len(p.w.frames) != 0 {
		t.Fatal("early retransmission")
	}
	p.send(ack, nil)
	if !bytes.Equal(first, p.take(ack|psh)) {
		t.Fatal("wrong retransmission")
	}
	for range 6 {
		p.send(ack, nil)
	}
	if len(p.w.frames) != 0 || p.s.Retransmits != 1 {
		t.Fatal("duplicate ACK storm")
	}
}

func TestKeepAlive(t *testing.T) {
	p := dial(t)
	p.establish()
	opt := KeepAlive{Idle: 2, Interval: 1, Count: 2, Enabled: true}
	if p.s.SetKeepAlive(p.fd, opt) != 0 || p.s.KeepAlive(p.fd) != opt {
		t.Fatal("set TCP keep-alive")
	}
	p.s.Poll(1999)
	if len(p.w.frames) != 0 {
		t.Fatal("early probe")
	}
	p.s.Poll(2000)
	if b := p.take(ack); len(b) != 20 || u32(b[4:]) != p.ack-1 {
		t.Fatal("expected an empty probe one byte behind SND.NXT")
	}
	p.send(ack, nil)
	p.s.Poll(3000)
	if len(p.w.frames) != 0 {
		t.Fatal("peer response did not restart the idle time")
	}
	p.s.Poll(4000)
	p.take(ack)
	p.s.Poll(5000)
	p.take(ack)
	p.s.Poll(6000)
	if p.s.Status(p.fd) != TimedOut || p.s.Events(p.fd)&Error == 0 {
		t.Fatal("failed to report idle peer")
	}
}

func TestCloseReadAndPeek(t *testing.T) {
	p := dial(t)
	p.establish()
	p.send(ack, []byte("hello"))
	p.seq += 5
	p.take(ack)
	buf := make([]byte, 10)
	if n, _, err := p.s.Receive(p.fd, buf[:2], true, false); n != 2 || err != 0 || string(buf[:2]) != "he" || p.s.Available(p.fd) != 5 {
		t.Fatal("peek consumed data", n, err)
	}
	if err := p.s.CloseRead(p.fd); err != 0 {
		t.Fatal(err)
	}
	p.take(ack)
	p.send(ack, []byte("world"))
	p.seq += 5
	if b := p.take(ack); u32(b[8:]) != p.seq {
		t.Fatal("discarded bytes did not advance ACK")
	}
	if n, _, err := p.s.Read(p.fd, buf); n != 0 || err != 0 || p.s.Events(p.fd)&ReadClosed == 0 {
		t.Fatal("read half still open")
	}
	if n, err := p.s.Write(p.fd, []byte("ok"), Endpoint{}); n != 2 || err != 0 {
		t.Fatal("write half lost")
	}
}

// Offsets in the receive ring need more than 16 bits.
func TestTCPReassemblyFarAhead(t *testing.T) {
	p := dial(t)
	p.shift = 7
	p.establish()
	want := make([]byte, 128<<10)
	for i := range want {
		want[i] = byte(i * 7 / 1024)
	}
	first := p.seq
	for at := 1024; at < len(want); at += 1024 {
		p.seq = first + uint32(at)
		p.send(ack, want[at:at+1024])
		if u32(p.take(ack)[8:]) != first {
			t.Fatal("acknowledged a hole")
		}
	}
	p.seq = first
	p.send(ack, want[:1024])
	if got := u32(p.take(ack)[8:]) - first; got != 128<<10 {
		t.Fatalf("got %d bytes after the hole", got)
	}
	got := make([]byte, 128<<10)
	if n, _, err := p.s.Read(p.fd, got); n != len(got) || err != 0 || !bytes.Equal(got, want) {
		t.Fatal("damaged data")
	}
}

// Data that crosses the FIN of a Mac gets a reset with the number of that FIN.
func TestTCPResetAfterFIN(t *testing.T) {
	p := dial(t)
	p.establish()
	p.seq--
	p.send(rst, nil)
	if p.s.Status(p.fd) != 0 {
		t.Fatal("took a reset of the past")
	}
	p.seq++
	p.s.Write(p.fd, []byte("bye"), Endpoint{})
	p.take(ack | psh)
	p.send(ack|fin, nil)
	p.take(ack)
	p.send(rst, nil)
	if p.s.Status(p.fd) != ResetByPeer {
		t.Fatal("ignored the reset")
	}
	p.s.Close(p.fd)
	p.s.Poll(1000)
	if p.s.Retransmits != 0 || len(p.w.frames) != 0 {
		t.Fatal("sent again")
	}
}
