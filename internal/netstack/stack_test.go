package netstack

import (
	"bytes"
	"testing"
)

type wire struct{ frames [][]byte }

func (w *wire) Send(b []byte) bool {
	w.frames = append(w.frames, bytes.Clone(b))
	return true
}

func (w *wire) take(t *testing.T, typ uint16) []byte {
	t.Helper()
	if len(w.frames) == 0 {
		t.Fatal("no outgoing frame")
	}
	f := w.frames[0]
	w.frames = w.frames[1:]
	if u16(f[12:]) != typ || len(f) > MTU+14 {
		t.Fatalf("bad frame: %x", f[:14])
	}
	return f
}

func host(last byte) (*Stack, *wire) {
	s, w := new(Stack), new(wire)
	s.Attach(make([]Socket, MaxSockets))
	s.Init(w, Config{
		MAC:     MAC{2, 0, 0, 0, 0, last},
		Address: 0x0a000200 | IP(last), Mask: 0xffffff00, Gateway: 0x0a000202, DNS: 0x0a000203,
	}, 0x12345678)
	return s, w
}

func open(t *testing.T, s *Stack, proto byte) int {
	t.Helper()
	i, err := s.Open(proto)
	if err != 0 {
		t.Fatalf("open: %d", err)
	}
	return i
}

func TestARPAndUDP(t *testing.T) {
	a, wa := host(15)
	b, wb := host(2)
	client, server := open(t, a, UDP), open(t, b, UDP)
	to := Endpoint{b.Address, 53}
	if b.Bind(server, to) != 0 || a.Connect(client, to) != 0 {
		t.Fatal("setup")
	}
	// The first datagram survives address resolution.
	data := []byte("first")
	if n, err := a.Write(client, data, Endpoint{}); n != len(data) || err != 0 {
		t.Fatalf("send %d, %d", n, err)
	}
	request := wa.take(t, etherARP)
	if MAC(request[:6]) != broadcast() || IP(u32(request[38:])) != b.Address {
		t.Fatal("incorrect ARP destination")
	}
	b.Input(request)
	reply := wb.take(t, etherARP)
	bad := bytes.Clone(reply)
	bad[6] ^= 2
	a.Input(bad)
	if len(wa.frames) != 0 {
		t.Fatal("learned a mismatched ARP reply")
	}
	a.Input(reply)
	first := wa.take(t, etherIP)
	bad = bytes.Clone(first)
	bad[len(bad)-1] ^= 1
	b.Input(bad)
	if b.Events(server)&Readable != 0 {
		t.Fatal("accepted invalid UDP checksum")
	}
	b.Input(first)
	// Multiple records, truncation, zero-length payloads and wraparound.
	var out [MTU]byte
	n, from, err := b.Read(server, out[:2])
	if err != 0 || from != a.Local(client) || n != 2 || string(out[:n]) != "fi" {
		t.Fatalf("read %d %+v %d %q", n, from, err, out[:n])
	}
	for j := 0; j < 100; j++ {
		data = bytes.Repeat([]byte{byte(j)}, (j*257)%(MTU-27))
		if n, err := b.Write(server, data, from); n != len(data) || err != 0 {
			t.Fatalf("reply %d, %d", n, err)
		}
		a.Input(wb.take(t, etherIP))
		if a.Events(client)&Readable == 0 {
			t.Fatal("missing datagram readiness")
		}
		n, peer, err := a.Read(client, out[:])
		if err != 0 || peer != to || !bytes.Equal(data, out[:n]) {
			t.Fatalf("datagram %d", j)
		}
	}
	if _, _, err := a.Read(client, out[:]); err != Again {
		t.Fatal("empty datagram queue")
	}
	if _, err := a.Write(client, out[:], Endpoint{}); err != TooLarge {
		t.Fatal("oversized datagram")
	}
	// A connected socket must ignore replies from a different port.
	other := open(t, b, UDP)
	b.Write(other, []byte("other"), from)
	a.Input(wb.take(t, etherIP))
	if a.Events(client)&Readable != 0 {
		t.Fatal("accepted wrong UDP peer")
	}
}

func TestRouteAndRetry(t *testing.T) {
	a, wa := host(15)
	i := open(t, a, UDP)
	a.Write(i, []byte("ok"), Endpoint{0xcb007108, 443})
	for j := 0; j < 3; j++ {
		request := wa.take(t, etherARP)
		if IP(u32(request[38:])) != a.Gateway {
			t.Fatal("ARP not sent for the gateway")
		}
		a.Poll(uint64(j+1) * 500)
	}
	if len(wa.frames) != 0 || a.Dropped != 1 {
		t.Fatalf("unresolved neighbor: %+v", a.Stats)
	}
}

func TestICMP(t *testing.T) {
	a, wa := host(15)
	b, wb := host(2)
	i := open(t, a, ICMP)
	query := []byte{8, 0, 0, 0, 0, 0, 0, 9, 1, 2, 3}
	if _, err := a.Write(i, query, Endpoint{IP: b.Address}); err != 0 {
		t.Fatal(err)
	}
	b.Input(wa.take(t, etherARP))
	a.Input(wb.take(t, etherARP))
	b.Input(wa.take(t, etherIP))
	reply := wb.take(t, etherIP)
	for _, offset := range []int{0, 16, 20, 24, 34, 42} {
		bad := bytes.Clone(reply)
		bad[offset] ^= 1
		a.Input(bad)
	}
	for n := 0; n < len(reply); n++ {
		a.Input(reply[:n])
	}
	if a.Events(i)&Readable != 0 {
		t.Fatal("accepted invalid echo reply")
	}
	a.Input(reply)
	var dst [32]byte
	n, peer, err := a.Read(i, dst[:])
	if n != len(query) || err != 0 || peer.IP != b.Address || dst[0] != 0 || u16(dst[4:]) != a.Local(i).Port || !bytes.Equal(dst[6:n], query[6:]) {
		t.Fatal("bad ICMP echo")
	}
}

func TestSocketLimits(t *testing.T) {
	var down Stack
	if _, err := down.Open(UDP); err != NetDown {
		t.Fatal("offline")
	}
	s, _ := host(15)
	for i := 0; i < MaxSockets; i++ {
		id := open(t, s, UDP)
		if err := s.Bind(id, Endpoint{}); err != 0 || s.Local(id).Port < 49152 {
			t.Fatal("bad ephemeral port")
		}
	}
	if _, err := s.Open(UDP); err == 0 {
		t.Fatal("exceeded socket capacity")
	}
	s.Close(1)
	if s.Valid(1) || open(t, s, UDP) != 1 || s.Bind(1, s.Local(0)) != AddrInUse {
		t.Fatal("bad socket reuse")
	}
	s.Reset()
	for i := 0; i < MaxSockets; i++ {
		if s.Valid(i) {
			t.Fatal("socket survived process exit")
		}
	}
}
