package netstack

import (
	"bytes"
	"strings"
	"testing"
)

var (
	machine = MAC{0xd8, 0x3a, 0xdd, 1, 2, 3}
	foreign = MAC{0x50, 1, 2, 3, 4, 5} // of the router
)

const router = IP(0xc0a81401)

// lan returns hosts at one controller. The first is the machine itself.
func lan(t testing.TB, names ...string) (*Switch, *wire, []*Stack) {
	t.Helper()
	w, sw := new(wire), new(Switch)
	sw.Connect(w)
	sw.Attach(make([]Frame, 64))
	var hosts []*Stack
	for _, name := range names {
		s := new(Stack)
		s.Attach(make([]Socket, MaxSockets))
		copy(s.Name[:], name)
		if s.MAC = machine; len(hosts) != 0 {
			s.MAC = DeriveMAC(machine, []byte(name))
		}
		if !sw.Join(s) {
			t.Fatal("no place for ", name)
		}
		hosts = append(hosts, s)
	}
	return sw, w, hosts
}

func address(s *Stack, sw *Switch, last byte) {
	s.Init(sw, Config{MAC: s.MAC, Address: router&^255 | IP(last), Mask: 0xffffff00, Gateway: router}, uint32(last)<<20)
}

// serve answers as a router with DHCP does. A host gets the address in the
// table that has its name.
func (w *wire) serve(t *testing.T, sw *Switch, table map[string]IP) (kinds []byte) {
	t.Helper()
	for len(w.frames) != 0 {
		d := w.frames[0]
		w.frames = w.frames[1:]
		if u16(d[12:]) != etherIP || u16(d[36:]) != 67 {
			continue
		}
		if checksum(d[14:34], 0) != 0 || checksum(d[34:], pseudo(IP(u32(d[26:])), IP(u32(d[30:])), UDP, len(d)-34)) != 0 || MAC(d[6:12]) != MAC(d[42+28:]) {
			t.Fatalf("bad request: %x", d)
		}
		options := map[byte][]byte{}
		for o := d[42+240:]; o[0] != 255; o = o[2+int(o[1]):] {
			options[o[0]] = o[2 : 2+int(o[1])]
		}
		kind := options[53][0]
		kinds = append(kinds, kind)
		if ip := table[string(options[12])]; kind == discover && ip != 0 {
			sw.Input(dhcpReply(d, 2, router, ip))
		} else if kind == request && ip != 0 {
			sw.Input(dhcpReply(d, 5, router, ip))
		}
	}
	return kinds
}

func TestDeriveMAC(t *testing.T) {
	seen := map[MAC]string{}
	for i := range 2000 {
		name := strings.Repeat("w", i%7) + string(rune('a'+i%26)) + string(rune('0'+i/26%10)) + string(rune('A'+i/260))
		for _, m := range []MAC{machine, foreign} {
			mac := DeriveMAC(m, []byte(name))
			if mac[0]&3 != 2 || mac != DeriveMAC(m, []byte(name)) {
				t.Fatalf("%s has %x", name, mac)
			}
			if key := string(m[:]) + name; seen[mac] != "" && seen[mac] != key {
				t.Fatalf("%x is of %q and %q", mac, seen[mac], key)
			} else {
				seen[mac] = key
			}
		}
	}
}

func TestSwitchJoin(t *testing.T) {
	sw, _, hosts := lan(t, "machine", "web")
	twin := &Stack{Config: Config{MAC: hosts[1].MAC}}
	if sw.Join(twin) {
		t.Fatal("two hosts have one MAC")
	}
	sw.Leave(hosts[1])
	if !sw.Join(twin) || sw.Hosts() != 2 {
		t.Fatal("the MAC is not free again")
	}
	for i := 2; i < MaxHosts; i++ {
		if !sw.Join(&Stack{Config: Config{MAC: MAC{2, byte(i)}}}) {
			t.Fatal("too few hosts")
		}
	}
	if sw.Join(&Stack{Config: Config{MAC: MAC{2, 0xff}}}) {
		t.Fatal("too many hosts")
	}
}

// Each host has its own address from the same server, and gives it back.
func TestSwitchDHCP(t *testing.T) {
	sw, w, hosts := lan(t, "capybara", "web", "my_db.1")
	table := map[string]IP{"capybara": router + 9, "web": router + 10, "my-db-1": router + 11}
	for i, s := range hosts {
		s.StartDHCP(sw, s.MAC, uint32(i)*1000, 0)
	}
	if kinds := w.serve(t, sw, table); string(kinds) != string([]byte{discover, discover, discover, request, request, request}) {
		t.Fatal(kinds)
	}
	for i, s := range hosts {
		if s.Address != router+9+IP(i) || s.Gateway != router {
			t.Fatalf("host %d has %x", i, s.Address)
		}
	}
	// Each of them renews its lease of 40 s with the server alone.
	sw.Poll(19999)
	for _, s := range hosts {
		s.learn(router, foreign)
	}
	if len(w.frames) != 0 {
		t.Fatal("too early for a renewal")
	}
	sw.Poll(20000)
	for _, f := range w.frames {
		if MAC(f[:6]) != foreign {
			t.Fatal("a renewal is for the server")
		}
	}
	if kinds := w.serve(t, sw, table); string(kinds) != string([]byte{request, request, request}) {
		t.Fatal(kinds)
	}
	sw.Poll(39999)
	for _, s := range hosts {
		if s.dhcp.state != bound || !s.Up() {
			t.Fatalf("not renewed: %+v", s.dhcp)
		}
	}

	web := hosts[1]
	clear(web.neighbors[:]) // a release does not wait for ARP
	i := open(t, web, UDP)
	web.Connect(i, Endpoint{router, 53})
	web.Release()
	d := w.take(t, etherIP)
	if MAC(d[:6]) != (MAC{2, 3, 4, 5, 6, 7}) || IP(u32(d[26:])) != router+10 || IP(u32(d[30:])) != router || d[42+242] != release ||
		IP(u32(d[42+12:])) != router+10 || !bytes.Equal(d[42+252:42+259], []byte{54, 4, 192, 168, 20, 1, 255}) {
		t.Fatalf("bad release: %x", d)
	}
	if web.Up() || web.Status(i) != NetDown || !hosts[2].Up() || !hosts[0].Up() {
		t.Fatal("wrong host released")
	}
	web.Release()
	sw.Poll(100000)
	for _, f := range w.frames {
		if MAC(f[6:12]) == web.MAC {
			t.Fatal("a released host still sends")
		}
	}
}

// The server cannot know that a guest has a fixed address.
func TestSwitchCollision(t *testing.T) {
	sw, w, hosts := lan(t, "capybara", "web", "db")
	address(hosts[0], sw, 10)
	web, db := hosts[1], hosts[2]
	web.StartFixed(sw, Config{MAC: web.MAC, Address: router + 10, Mask: 0xffffff00, Gateway: router}, 1, 0)
	if !sw.Has(router+9, web) || !sw.Has(router+10, db) || sw.Has(router+10, web) || sw.Has(router+77, nil) {
		t.Fatal("who has which address")
	}
	w.frames = nil
	db.StartDHCP(sw, db.MAC, 5, 0)
	if kinds := w.serve(t, sw, map[string]IP{"db": router + 10}); string(kinds) != string([]byte{discover, request, decline}) || db.Up() {
		t.Fatal(kinds)
	}
	db.Poll(9999)
	if len(w.frames) != 0 {
		t.Fatal("asked again at once")
	}
	db.Poll(10000)
	if w.serve(t, sw, map[string]IP{"db": router + 12}); db.Address != router+12 {
		t.Fatalf("address %x", db.Address)
	}
}

func arpReply(to MAC, from MAC, ip IP) []byte {
	b := make([]byte, 60)
	copy(b, to[:])
	copy(b[6:], from[:])
	put16(b[12:], etherARP)
	copy(b[14:], []byte{0, 1, 8, 0, 6, 4, 0, 2})
	copy(b[22:], from[:])
	put32(b[28:], uint32(ip))
	copy(b[32:], to[:])
	return b
}

func TestFixedAddress(t *testing.T) {
	sw, w, hosts := lan(t, "capybara", "web")
	s, cfg := hosts[1], Config{MAC: hosts[1].MAC, Address: router + 50, Mask: 0xffffff00, Gateway: router}
	s.StartFixed(sw, cfg, 1, 0)
	probe := w.take(t, etherARP)
	if u16(probe[20:]) != 1 || IP(u32(probe[28:])) != 0 || IP(u32(probe[38:])) != cfg.Address {
		t.Fatalf("bad probe: %x", probe)
	}
	sw.Input(arpReply(s.MAC, foreign, cfg.Address))
	for now := uint64(500); now < 10500; now += 500 {
		s.Poll(now)
	}
	if s.Up() || s.Conflict != foreign || len(w.frames) != 0 {
		t.Fatalf("took an address in use: %x", s.Conflict)
	}
	// The other one leaves.
	s.Poll(10500)
	s.Poll(11000)
	s.Poll(11500)
	if s.Up() || len(w.frames) != 3 {
		t.Fatal("did not look long enough")
	}
	s.Poll(12000)
	if s.Config != cfg || s.Conflict != (MAC{}) || len(w.frames) != 4 {
		t.Fatalf("%+v, %d frames", s.Config, len(w.frames))
	}
	// Another host that looks for a free address gets an answer.
	w.frames = nil
	copy(probe[:6], []byte{255, 255, 255, 255, 255, 255})
	copy(probe[6:12], foreign[:])
	copy(probe[22:28], foreign[:])
	sw.Input(probe)
	if reply := w.take(t, etherARP); MAC(reply[:6]) != foreign || u16(reply[20:]) != 2 || IP(u32(reply[28:])) != cfg.Address {
		t.Fatalf("%x", reply)
	}
	// Without a cable nobody can answer, so nothing is known.
	s.StartFixed(deaf{}, cfg, 1, 20000)
	for now := uint64(20000); now < 40000; now += 500 {
		s.Poll(now)
	}
	if s.Up() {
		t.Fatal("took the address without a cable")
	}
}

type deaf struct{}

func (deaf) Send([]byte) bool { return false }

// Two hosts of one machine use the same ports, and talk to each other
// without the wire.
func TestSwitchBetweenHosts(t *testing.T) {
	sw, w, hosts := lan(t, "capybara", "web", "db")
	for i, s := range hosts {
		address(s, sw, byte(10+i))
	}
	capybara, web, db := hosts[0], hosts[1], hosts[2]
	var listeners [3]int
	for i, s := range hosts {
		listeners[i] = open(t, s, TCP)
		if s.Bind(listeners[i], Endpoint{Port: 80}) != 0 || s.Listen(listeners[i], 4) != 0 {
			t.Fatal("port 80 is taken")
		}
	}
	client := open(t, web, TCP)
	if web.Bind(client, Endpoint{IP: db.Address}) != AddrNotAvailable {
		t.Fatal("bound the address of another host")
	}
	web.Connect(client, Endpoint{db.Address, 80})
	sw.Exchange()
	conn, err := db.Accept(listeners[2])
	if err != 0 || web.Events(client) != Writable {
		t.Fatal("no connection", err)
	}
	if peer, _ := db.Peer(conn); peer != web.Local(client) || peer.IP != web.Address {
		t.Fatalf("it comes from %x", peer.IP)
	}
	if capybara.Events(listeners[0]) != 0 || web.Events(listeners[1]) != 0 {
		t.Fatal("another host got the connection")
	}
	sent, got := bytes.Repeat([]byte("between hosts "), 20000), []byte{}
	for left := sent; len(got) < len(sent); sw.Exchange() {
		n, err := web.Write(client, left, Endpoint{})
		if left = left[n:]; err != 0 && err != Again {
			t.Fatal(err)
		}
		var b [40000]byte
		sw.Exchange()
		n, _, _ = db.Read(conn, b[:])
		got = append(got, b[:n]...)
	}
	if !bytes.Equal(sent, got) {
		t.Fatal("the data changed on the way")
	}
	for _, f := range w.frames {
		if u16(f[12:]) != etherARP {
			t.Fatalf("on the wire: %x", f[:34])
		}
	}

	// A reset tells the other host, whose connection ends.
	web.Reset()
	sw.Exchange()
	if db.Status(conn) != ResetByPeer {
		t.Fatal("the end of a host went unnoticed")
	}
	// Nothing gets out that is for a host that has left.
	sw.Leave(web)
	w.frames = nil
	i := open(t, db, UDP)
	db.Write(i, []byte("hello"), Endpoint{web.Address, 9})
	sw.Exchange()
	if len(w.frames) != 1 || MAC(w.frames[0][:6]) != web.MAC {
		t.Fatal("a frame to a stranger goes to the wire")
	}
}

func TestSwitchIsolation(t *testing.T) {
	sw, w, hosts := lan(t, "capybara", "web", "db")
	var ports [3]int
	for i, s := range hosts {
		address(s, sw, byte(10+i))
		ports[i] = open(t, s, UDP)
		s.Bind(ports[i], Endpoint{Port: 53})
		s.learn(router, foreign)
	}
	i := open(t, hosts[1], UDP)
	hosts[1].Write(i, []byte("x"), Endpoint{router, 7})
	request := w.take(t, etherIP)
	if MAC(request[6:12]) != hosts[1].MAC || IP(u32(request[26:])) != hosts[1].Address {
		t.Fatal("wrong source")
	}
	send := func(mac MAC, ip IP) {
		b := bytes.Clone(request)
		copy(b, mac[:])
		copy(b[6:], foreign[:])
		put32(b[26:], uint32(router))
		put32(b[30:], uint32(ip))
		put16(b[24:], 0)
		put16(b[24:], checksum(b[14:34], 0))
		put16(b[36:], 53)
		put16(b[40:], 0)
		sw.Input(b)
	}
	got := func() (n int) {
		for i, s := range hosts {
			var b [9]byte
			for {
				if _, _, err := s.Read(ports[i], b[:]); err != 0 {
					break
				}
				n |= 1 << i
			}
		}
		return n
	}
	for _, tc := range []struct {
		mac  MAC
		ip   IP
		want int
	}{
		{hosts[0].MAC, hosts[0].Address, 1},
		{hosts[1].MAC, hosts[1].Address, 2},
		{hosts[2].MAC, hosts[2].Address, 4},
		{hosts[1].MAC, hosts[2].Address, 0},
		{foreign, hosts[1].Address, 0},
		{broadcast(), hosts[1].Address, 2},
		{MAC{0x01, 0, 0x5e, 0, 0, 1}, hosts[1].Address, 0},
	} {
		if send(tc.mac, tc.ip); got() != tc.want {
			t.Errorf("a datagram to %x, %x went wrong", tc.mac, tc.ip)
		}
	}
	// ARP asks everybody, and only the owner answers.
	w.frames = nil
	question := arpReply(broadcast(), foreign, router)
	question[21] = 1
	clear(question[32:38])
	put32(question[38:], uint32(hosts[2].Address))
	sw.Input(question)
	if reply := w.take(t, etherARP); len(w.frames) != 0 || MAC(reply[6:12]) != hosts[2].MAC {
		t.Fatal("wrong answer to ARP")
	}
}

// The queue is bounded, and so is the work of one call.
func TestSwitchQueue(t *testing.T) {
	sw, _, hosts := lan(t, "capybara", "web")
	a, b := hosts[0], hosts[1]
	address(a, sw, 10)
	address(b, sw, 11)
	a.learn(b.Address, b.MAC)
	i, j := open(t, a, UDP), open(t, b, UDP)
	b.Bind(j, Endpoint{Port: 9})
	for k := range 100 {
		if _, err := a.Write(i, []byte{byte(k)}, Endpoint{b.Address, 9}); (err != 0) != (k >= 64) {
			t.Fatalf("frame %d: %d", k, err)
		}
	}
	sw.Exchange()
	for k := range 64 {
		var got [2]byte
		if n, _, err := b.Read(j, got[:]); n != 1 || err != 0 || got[0] != byte(k) {
			t.Fatalf("frame %d is lost", k)
		}
	}
	// Two ends that disagree answer each other forever.
	conn := func(s *Stack, peer *Stack, next uint32) {
		c := &s.sockets[open(t, s, TCP)]
		c.port, c.peer, c.state, c.mss, c.seq, c.next = 7, Endpoint{peer.Address, 7}, established, 1460, 1000, next
		s.learn(peer.Address, peer.MAC)
	}
	conn(a, b, 5000)
	conn(b, a, 5000)
	a.acknowledge(&a.sockets[i+1])
	sw.Exchange()
	if !sw.Waiting() {
		t.Fatal("the example does not show what it should")
	}
	// Traffic needs no memory.
	if n := testing.AllocsPerRun(100, func() {
		a.Write(i, []byte("data"), Endpoint{b.Address, 9})
		sw.Exchange()
		var got [2000]byte
		b.Read(j, got[:])
	}); n != 0 {
		t.Fatalf("%v allocations", n)
	}
}

// restListener has a socket at port 80, and one for all others.
func restListener(t *testing.T) (*peer, int) {
	p := listen(t)
	rest := open(t, p.s, TCP)
	if p.s.TakeRest(rest) != 0 || p.s.Bind(rest, Endpoint{}) != 0 || p.s.Listen(rest, 4) != 0 {
		t.Fatal("listen")
	}
	if again := open(t, p.s, TCP); p.s.TakeRest(again) != AddrInUse {
		t.Fatal("two sockets for the rest")
	} else {
		p.s.Close(again)
	}
	return p, rest
}

// at sends the same as peer does, to another port.
func (p *peer) at(port uint16, flags byte, data []byte) {
	b := make([]byte, 20+len(data))
	put16(b, p.remote.Port)
	put16(b[2:], port)
	put32(b[4:], p.seq)
	put32(b[8:], p.ack)
	b[12], b[13] = 5<<4, flags
	put16(b[14:], p.window)
	copy(b[20:], data)
	put16(b[16:], checksum(b, pseudo(p.remote.IP, p.s.Address, TCP, len(b))))
	p.s.inputTCP(p.remote.IP, b)
}

func TestTakeRestTCP(t *testing.T) {
	p, rest := restListener(t)
	s := p.s
	p.knock() // the port with its own listener
	if _, ready := s.pendingTCP(&s.sockets[rest]); ready || s.Events(rest) != 0 {
		t.Fatal("took a connection of another listener")
	}
	p.remote.Port++
	p.seq = 700
	knock := func(port uint16) int {
		t.Helper()
		p.at(port, syn, nil)
		p.at(port, syn, nil) // again, as there is no answer
		if len(p.w.frames) != 0 || s.Events(rest) != Readable || s.Events(p.fd) != 0 {
			t.Fatal("answered before anybody decided")
		}
		i, err := s.Accept(rest)
		if err != 0 || s.Local(i).Port != port || s.Events(i) != 0 || s.Events(rest) != 0 {
			t.Fatalf("accept: %d, port %d", err, s.Local(i).Port)
		}
		if peer, err := s.Peer(i); err != 0 || peer != p.remote {
			t.Fatal("peer")
		}
		return i
	}
	// Refused.
	i := knock(8080)
	s.Close(i)
	if b := p.take(rst | ack); u16(b) != 8080 || u32(b[8:]) != p.seq+1 || s.Valid(i) {
		t.Fatalf("bad refusal: %x", b)
	}
	// Opened by the first read, and closed again before the last step.
	i = knock(8080)
	var got [9]byte
	if _, _, err := s.Read(i, got[:]); err != Again {
		t.Fatal(err)
	}
	b := p.take(syn | ack)
	p.seq++
	p.ack = u32(b[4:]) + 1
	if u16(b) != 8080 || u32(b[8:]) != p.seq || s.Shutdown(i) != 0 || len(p.w.frames) != 0 {
		t.Fatal("bad answer")
	}
	p.at(8080, ack|psh, []byte("hello"))
	p.seq += 5
	p.take(ack)
	if n, _, err := s.Read(i, got[:]); err != 0 || string(got[:n]) != "hello" {
		t.Fatal("no data", err)
	}
	p.take(ack | fin)
	p.ack++
	p.at(8080, ack|fin, nil)
	p.take(ack)
	s.Close(i)
	// Opened by the first write. The other end never answers.
	p.remote.Port++
	i = knock(65535)
	if _, err := s.Write(i, []byte("x"), Endpoint{}); err != Again {
		t.Fatal(err)
	}
	for now := uint64(1000); now < 30000; now += 1000 {
		s.Poll(now)
	}
	if s.Status(i) != TimedOut {
		t.Fatal("waits forever")
	}
	p.w.frames = nil
	// Nobody accepts, or the other end gives up.
	p.remote.Port++
	p.at(9, syn, nil)
	p.seq++
	p.at(9, rst, nil)
	if s.Events(rest) != 0 {
		t.Fatal("still there after a reset")
	}
	for i := range 6 { // more than the backlog
		p.at(uint16(100+i), syn, nil)
	}
	n := 0
	for ; s.Events(rest) == Readable; n++ {
		s.Accept(rest)
	}
	if n != 4 {
		t.Fatalf("%d connections wait", n)
	}
	s.Poll(100000)
	s.Close(rest)
	s.Poll(100001)
	for i := range s.sockets {
		if s.sockets[i].pending || s.sockets[i].state == knocking && s.sockets[i].err == 0 {
			t.Fatal("a connection stays forever")
		}
	}
}

func TestTakeRestUDP(t *testing.T) {
	a, wa := host(15)
	b, _ := host(2)
	a.learn(b.Address, b.MAC)
	i, rest, dns := open(t, a, UDP), open(t, b, UDP), open(t, b, UDP)
	if b.TakeRest(rest) != 0 || b.Bind(rest, Endpoint{}) != 0 || b.Bind(dns, Endpoint{Port: 53}) != 0 {
		t.Fatal("setup")
	}
	for _, port := range []uint16{53, 0x1234} {
		a.Write(i, []byte("data"), Endpoint{b.Address, port})
		b.Input(wa.take(t, etherIP))
	}
	var got [20]byte
	if n, from, err := b.Read(rest, got[:]); err != 0 || string(got[:n]) != "\x12\x34data" || from != a.Local(i) {
		t.Fatalf("%q, %d", got[:n], err)
	}
	if _, _, err := b.Read(rest, got[:]); err != Again {
		t.Fatal("got a datagram of another socket")
	}
	if n, _, err := b.Read(dns, got[:]); err != 0 || string(got[:n]) != "data" {
		t.Fatal("the port's own socket got nothing")
	}
}

// What listens goes on with the next address. Connections do not.
func TestListenersKeepListening(t *testing.T) {
	p, rest := restListener(t)
	s := p.s
	p.knock()
	p.send(ack, nil)
	conn, err := s.Accept(p.fd)
	if err != 0 {
		t.Fatal(err)
	}
	s.StartDHCP(p.w, s.MAC, 77, 0)
	if s.Up() || s.Status(conn) != NetDown || s.Events(conn)&Error == 0 || s.Status(p.fd) != 0 || s.Status(rest) != 0 {
		t.Fatal("wrong sockets ended")
	}
	early := open(t, s, TCP)
	if s.Connect(early, p.remote) != NetDown {
		t.Fatal("connected without an address")
	}
	p.w.frames = nil
	s.Address, s.Mask, s.Gateway = 0x0a000263, 0xffffff00, p.remote.IP
	s.learn(p.remote.IP, p.mac)
	p.remote.Port++
	p.knock()
	s.Close(conn)
	if s.Valid(conn) {
		t.Fatal("the connection stays")
	}
}
