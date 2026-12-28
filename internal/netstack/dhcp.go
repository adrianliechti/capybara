package netstack

// DHCP for a single Ethernet interface (RFC 2131). The shell and link keep
// running while the router or the cable is absent. All times are monotonic ms.
const (
	selecting = iota + 1
	requesting
	bound
	renewing
	rebinding
	probing // for a host that has the fixed address

	probes    = 3
	probeWait = 500   // for each of them
	pause     = 10000 // after an address turned out to be in use

	discover = 1
	request  = 3
	decline  = 4
	release  = 7
)

type lease struct {
	state, tries                 byte
	xid                          uint32
	server, offered              IP
	router                       MAC // that the server's messages come from
	next, renew, rebind, expires uint64
	fixed                        Config // while probing
}

func (s *Stack) StartDHCP(link Link, mac MAC, seed uint32, now uint64) {
	s.Init(link, Config{MAC: mac}, seed)
	if link == nil {
		return
	}
	s.now = now
	s.dhcp.xid = seed
	s.discover()
}

// StartFixed takes an address without a server, unless some host of the
// network answers for it (RFC 5227).
func (s *Stack) StartFixed(link Link, cfg Config, seed uint32, now uint64) {
	s.Init(link, Config{MAC: cfg.MAC}, seed)
	s.now = now
	s.dhcp = lease{state: probing, offered: cfg.Address, fixed: cfg}
	s.probe()
}

// Fixed says whether StartFixed still looks for another host.
func (s *Stack) Fixed() bool { return s.dhcp.state == probing }

func (s *Stack) probe() {
	d := &s.dhcp
	switch {
	case s.Conflict != MAC{}:
		// Ask again, as the other one may leave. Conflict stays until then.
		if d.tries != 0 {
			d.tries, d.next = 0, s.now+pause
			return
		}
		s.Conflict = MAC{}
	case d.tries == probes:
		s.Config, s.dhcp = d.fixed, lease{}
		s.arp(s.Address, broadcast(), 1) // tell those who knew another host there
		return
	}
	d.next = s.now + probeWait
	if s.arp(d.offered, broadcast(), 1) { // which fails without a cable
		d.tries++
	}
}

// Release gives the address back to the server.
func (s *Stack) Release() {
	d := &s.dhcp
	if d.state < bound || d.state > rebinding {
		return
	}
	// The way to the server is known, and there is no time to look for it.
	hop := d.server
	if hop&s.Mask != s.Address&s.Mask {
		hop = s.Gateway
	}
	s.learn(hop, d.router)
	d.xid++
	s.sendDHCP(release)
	s.dropAddress()
	s.dhcp = lease{}
}

func (s *Stack) discover() {
	if s.Address != 0 {
		s.dropAddress()
	}
	s.dhcp = lease{state: selecting, xid: s.dhcp.xid + 1}
	s.askDHCP()
}

func (s *Stack) pollDHCP() {
	d := &s.dhcp
	if d.state == probing {
		if s.now >= d.next {
			s.probe()
		}
		return
	}
	if d.state >= bound {
		if s.now >= d.expires {
			s.discover()
			return
		}
		if d.state == bound && s.now >= d.renew {
			d.state, d.tries, d.next = renewing, 0, 0
			d.xid++
		}
		if d.state == renewing && s.now >= d.rebind {
			d.state, d.tries, d.next = rebinding, 0, 0
		}
	}
	if d.state == bound || s.now < d.next {
		return
	}
	if d.state == requesting && d.tries >= 4 {
		s.discover()
		return
	}
	s.askDHCP()
}

func (s *Stack) sendDHCP(kind byte) {
	d := &s.dhcp
	p := s.payload(8 + 348) // the options take up to 82 of 108 bytes
	clear(p)
	put16(p, 68)
	put16(p[2:], 67)
	put16(p[4:], uint16(len(p)))
	b := p[8:]
	b[0], b[1], b[2] = 1, 1, 6 // BOOTREQUEST, Ethernet
	put32(b[4:], d.xid)
	if s.Address == 0 {
		b[10] = 0x80
	} else {
		put32(b[12:], uint32(s.Address))
	}
	copy(b[28:], s.MAC[:])
	put32(b[236:], 0x63825363)
	b[240], b[241], b[242] = 53, 1, kind
	b[243], b[244], b[245] = 61, 7, 1
	copy(b[246:], s.MAC[:])
	o := b[252:]
	if d.state == requesting { // or declining
		o[0], o[1] = 50, 4
		put32(o[2:], uint32(d.offered))
		o = o[6:]
	}
	if d.state == requesting || kind == release {
		o[0], o[1] = 54, 4
		put32(o[2:], uint32(d.server))
		o = o[6:]
	}
	if kind == discover || kind == request {
		if n := s.hostName(o[2:]); n != 0 {
			o[0], o[1] = 12, byte(n)
			o = o[2+n:]
		}
		// Ask for subnet mask, router, DNS, time server and lease duration.
		o = o[copy(o, []byte{55, 5, 1, 3, 6, 42, 51}):]
	}
	o[0] = 255
	dst := IP(0xffffffff)
	if d.state == renewing || kind == release {
		dst = d.server
	}
	sum := checksum(p, pseudo(s.Address, dst, UDP, len(p)))
	if sum == 0 {
		sum = 0xffff
	}
	put16(p[6:], sum)
	s.output(dst, UDP, len(p))
}

// hostName writes the name with the characters that DNS allows.
func (s *Stack) hostName(b []byte) int {
	n := copy(b, s.Name[:])
	for i, c := range b[:n] {
		switch {
		case c == 0:
			return i
		case !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'):
			b[i] = '-'
		}
	}
	return n
}

// askDHCP sends the request of the current state, and says when to do so again.
func (s *Stack) askDHCP() {
	d := &s.dhcp
	if d.state == selecting {
		s.sendDHCP(discover)
	} else {
		s.sendDHCP(request)
	}
	// RFC 2131 section 4.4.5. Poll still observes the transition to
	// rebinding or expiry even when the lease is shorter than 60 seconds.
	if d.state == renewing || d.state == rebinding {
		deadline := d.rebind
		if d.state == rebinding {
			deadline = d.expires
		}
		d.next = s.now + max((deadline-s.now)/2, 60000)
		return
	}
	d.next = s.now + 1000<<min(d.tries, 5)
	if d.tries < 6 {
		d.tries++
	}
}

type options struct {
	kind                            byte
	server, mask, router, dns, time IP
	seconds, t1, t2                 uint32
}

func (o *options) parse(data []byte) bool {
	for len(data) > 0 {
		k := data[0]
		data = data[1:]
		if k == 255 {
			return o.kind != 0 && unicast(o.server)
		}
		if k == 0 {
			continue
		}
		if len(data) == 0 || int(data[0]) >= len(data) {
			return false
		}
		n := int(data[0])
		v := data[1 : n+1]
		data = data[n+1:]
		if k == 53 && n == 1 {
			o.kind = v[0]
			continue
		}
		if n < 4 {
			continue
		}
		x := u32(v)
		switch k {
		case 1:
			o.mask = IP(x)
		case 3:
			o.router = IP(x)
		case 6:
			o.dns = IP(x)
		case 42:
			o.time = IP(x)
		case 51:
			o.seconds = x
		case 54:
			o.server = IP(x)
		case 58:
			o.t1 = x
		case 59:
			o.t2 = x
		}
	}
	return false
}

func (s *Stack) inputDHCP(src, dst IP, udp []byte) bool {
	d := &s.dhcp
	if d.state == bound || d.state == probing || len(udp) < 8+240 || u16(udp) != 67 || int(u16(udp[4:])) != len(udp) ||
		u16(udp[6:]) != 0 && checksum(udp, pseudo(src, dst, UDP, len(udp))) != 0 {
		return false
	}
	b := udp[8:]
	ip := IP(u32(b[16:]))
	if b[0] != 2 || b[1] != 1 || b[2] != 6 || u32(b[4:]) != d.xid || MAC(b[28:34]) != s.MAC ||
		u32(b[236:]) != 0x63825363 || dst != 0xffffffff && dst != ip && dst != s.Address {
		return false
	}
	var o options
	if !o.parse(b[240:]) {
		return false
	}
	if d.state == selecting {
		if o.kind != 2 || !unicast(ip) {
			return false
		}
		d.state, d.tries, d.offered, d.server = requesting, 0, ip, o.server
		s.askDHCP()
		return true
	}
	if d.state != rebinding && o.server != d.server {
		return false
	}
	if o.kind == 6 { // DHCPNAK
		s.discover()
		return true
	}
	if o.kind != 5 || ip != d.offered || o.seconds == 0 {
		return false
	}
	if d.state == requesting && s.lan.Has(ip, s) {
		// The server does not know of a fixed address.
		s.sendDHCP(decline)
		*d = lease{state: selecting, xid: d.xid + 1, next: s.now + pause}
		return true
	}
	if o.mask == 0 {
		o.mask = s.Mask
	}
	if o.mask == 0 || ^o.mask&(^o.mask+1) != 0 {
		return false
	}
	// A cloud often gives its hosts a /32. The router is outside of it then, but
	// on the link nevertheless.
	if !unicast(o.router) || o.router&o.mask != ip&o.mask && ^o.mask != 0 {
		o.router = 0
	}
	if !unicast(o.dns) {
		o.dns = 0
	}
	if !unicast(o.time) {
		o.time = 0
	}
	s.Config = Config{MAC: s.MAC, Address: ip, Mask: o.mask, Gateway: o.router, DNS: o.dns, Time: o.time}
	d.state, d.server, d.router = bound, o.server, s.from
	duration := uint64(o.seconds) * 1000
	d.renew, d.rebind, d.expires = s.now+duration/2, s.now+duration*7/8, s.now+duration
	if o.t1 != 0 && o.t1 < o.t2 && o.t2 < o.seconds {
		d.renew = s.now + uint64(o.t1)*1000
		d.rebind = s.now + uint64(o.t2)*1000
	}
	return true
}
