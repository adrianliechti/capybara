package netstack

import (
	"bytes"
	"testing"
)

func dhcpReply(client []byte, kind byte, server, address IP) []byte {
	b := bytes.Clone(client)
	copy(b[:6], client[6:12])
	copy(b[6:12], []byte{2, 3, 4, 5, 6, 7})
	ip, udp, boot := b[14:], b[34:], b[42:]
	put32(ip[12:], uint32(server))
	put32(ip[16:], 0xffffffff)
	put16(ip[10:], 0)
	put16(ip[10:], checksum(ip[:20], 0))
	put16(udp, 67)
	put16(udp[2:], 68)
	boot[0] = 2
	put32(boot[16:], uint32(address))
	clear(boot[240:])
	copy(boot[240:], []byte{53, 1, kind, 54, 4, 0, 0, 0, 0, 1, 4, 255, 255, 255, 0, 3, 4, 192, 168, 20, 1, 6, 4, 192, 168, 20, 53, 42, 8, 192, 168, 20, 2, 192, 168, 20, 3, 51, 4, 0, 0, 0, 40, 255})
	put32(boot[245:], uint32(server))
	put16(udp[6:], 0)
	put16(udp[6:], checksum(udp, pseudo(server, 0xffffffff, UDP, len(udp))))
	return b
}

func TestDHCP(t *testing.T) {
	const server, addr = IP(0xc0a81401), IP(0xc0a81423)
	s, w := new(Stack), new(wire)
	s.Attach(make([]Socket, MaxSockets))
	mac := MAC{2, 3, 4, 5, 6, 7}
	s.StartDHCP(w, mac, 123, 1000)
	d := w.take(t, etherIP)
	if s.Up() || IP(u32(d[26:])) != 0 || IP(u32(d[30:])) != 0xffffffff || d[42+242] != 1 || !bytes.Contains(d[42+252:], []byte{55, 5, 1, 3, 6, 42, 51, 255}) ||
		checksum(d[34:], pseudo(0, 0xffffffff, UDP, len(d)-34)) != 0 {
		t.Fatal("bad discover")
	}
	s.Poll(2000)
	retry := w.take(t, etherIP)
	if u32(d[46:]) != u32(retry[46:]) {
		t.Fatal("changed transaction on retry")
	}
	offer := dhcpReply(d, 2, server, addr)
	for _, at := range []int{0, 14, 26, 34, 39, 42 + 4, 42 + 28, 42 + 236, 42 + 241} {
		bad := bytes.Clone(offer)
		bad[at] ^= 1
		if at >= 42 {
			put16(bad[40:], 0)
		}
		s.Input(bad)
		if len(w.frames) != 0 || s.Up() {
			t.Fatalf("accepted modified offer at %d", at)
		}
	}
	s.Input(offer)
	request := w.take(t, etherIP)
	if request[42+242] != 3 || IP(u32(request[42+254:])) != addr || IP(u32(request[42+260:])) != server {
		t.Fatal("bad request")
	}
	s.Input(dhcpReply(request, 5, server+1, addr))
	s.Input(dhcpReply(request, 5, server, addr+1))
	if s.Up() {
		t.Fatal("accepted an unrelated acknowledgement")
	}
	s.Input(dhcpReply(request, 5, server, addr))
	if !s.Up() || s.Address != addr || s.Gateway != server || s.DNS != 0xc0a81435 || s.Time != 0xc0a81402 || s.Mask != 0xffffff00 {
		t.Fatalf("wrong config %+v", s.Config)
	}
	socket := open(t, s, UDP)
	if err := s.Connect(socket, Endpoint{server, 53}); err != 0 {
		t.Fatalf("could not connect: %d", err)
	}
	s.Poll(22000)
	arp := w.take(t, etherARP)
	if IP(u32(arp[38:])) != server {
		t.Fatal("renewal did not try the original server")
	}
	// The original server does not resolve. Complete the pending ARP
	// retries before advancing to the rebinding deadline.
	for _, now := range []uint64{22500, 23000} {
		s.Poll(now)
		w.take(t, etherARP)
	}
	s.Poll(23500)
	s.Poll(37000)
	renew := w.take(t, etherIP)
	if IP(u32(renew[42+12:])) != addr {
		t.Fatal("missing renewal address")
	}
	s.Poll(42000)
	next := w.take(t, etherIP)
	if s.Up() || next[42+242] != 1 || s.Address != 0 || s.Status(socket) != NetDown {
		t.Fatal("continued using expired address")
	}
}

// A server in a cloud has a network of its own, and the router is outside.
func TestDHCPRouterOutside(t *testing.T) {
	const server, addr, router, far = IP(0xac1f0101), IP(0xc6336407), IP(0xac1f0101), IP(0x01010101)
	for _, mask := range []uint32{0xffffffff, 0xffffff00} {
		s, w := new(Stack), new(wire)
		s.Attach(make([]Socket, MaxSockets))
		s.StartDHCP(w, MAC{2, 3, 4, 5, 6, 7}, 123, 1000)
		for _, kind := range []byte{2, 5} {
			b := dhcpReply(w.take(t, etherIP), kind, server, addr)
			put32(b[42+251:], mask)
			put32(b[42+257:], uint32(router))
			put16(b[40:], 0) // no checksum
			s.Input(b)
		}
		if !s.Up() || s.Address != addr || s.Mask != IP(mask) {
			t.Fatalf("wrong config %+v", s.Config)
		}
		if mask != 0xffffffff {
			if s.Gateway != 0 {
				t.Fatal("accepted a router outside of a subnet")
			}
			continue
		}
		if s.Gateway != router {
			t.Fatalf("wrong router %x", s.Gateway)
		}
		i := open(t, s, UDP)
		if err := s.Connect(i, Endpoint{far, 53}); err != 0 {
			t.Fatalf("could not connect: %d", err)
		}
		s.Write(i, []byte("query"), Endpoint{})
		ask := w.take(t, etherARP)
		if IP(u32(ask[38:])) != router {
			t.Fatalf("asked for %x", ask[38:42])
		}
		answer := func(from IP) {
			b, mac := bytes.Clone(ask), MAC{2, 9, 9, 9, 9, 9}
			copy(b, s.MAC[:])
			copy(b[6:], mac[:])
			put16(b[20:], 2)
			copy(b[22:], mac[:])
			put32(b[28:], uint32(from))
			copy(b[32:], s.MAC[:])
			put32(b[38:], uint32(addr))
			s.Input(b)
		}
		answer(router + 1)
		if len(w.frames) != 0 {
			t.Fatal("took the answer of another host")
		}
		answer(router)
		if query := w.take(t, etherIP); IP(u32(query[30:])) != far || MAC(query[:6]) != (MAC{2, 9, 9, 9, 9, 9}) {
			t.Fatal("the query did not go to the router")
		}
	}
}

func TestLostCarrier(t *testing.T) {
	s, w := new(Stack), new(wire)
	s.Attach(make([]Socket, MaxSockets))
	s.Init(w, Config{Address: 0xc0a80102, Mask: 0xffffff00}, 123)
	i := open(t, s, UDP)
	s.Connect(i, Endpoint{IP: 0xc0a80101, Port: 53})
	s.Write(i, []byte("query"), Endpoint{})
	w.take(t, etherARP)
	s.Init(nil, Config{}, 0)
	s.Poll(5000)
	if s.Up() || s.Status(i) != NetDown || len(w.frames) != 0 {
		t.Fatal("retained connection or sent pending ARP after cable removal")
	}
}

func TestDHCPMalformedOptions(t *testing.T) {
	for _, data := range [][]byte{nil, {53}, {53, 1}, {53, 1, 2, 54, 4, 1, 2, 3}, {53, 1, 2, 54, 4, 1, 2, 3, 4}, {53, 1, 2, 255}} {
		var opt options
		if opt.parse(data) {
			t.Errorf("accepted %x", data)
		}
	}
}

func TestNoDefaultRoute(t *testing.T) {
	s, w := new(Stack), new(wire)
	s.Attach(make([]Socket, MaxSockets))
	s.Init(w, Config{Address: 0xc0a80102, Mask: 0xffffff00}, 123)
	if s.output(0xc0a80201, UDP, 8) || len(w.frames) != 0 {
		t.Fatal("queued ARP for a missing gateway")
	}
	if !s.output(0xc0a80105, UDP, 8) {
		t.Fatal("could not reach a local address")
	}
	w.take(t, etherARP)
}
