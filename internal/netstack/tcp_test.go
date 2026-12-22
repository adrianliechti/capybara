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
	size := 20
	if flags&syn != 0 {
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
	}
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
	payload := bytes.Repeat([]byte("123456789"), 2000)
	n, err := p.s.Write(p.fd, payload, Endpoint{})
	if err != 0 || n != 16384 || p.s.Events(p.fd)&Writable != 0 {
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
	if n, err := p.s.Write(p.fd, payload[16384:16485], Endpoint{}); err != 0 || n != 101 {
		t.Fatal("cannot wrap transmit ring")
	}
	end := 16485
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
