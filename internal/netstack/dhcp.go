package netstack

// DHCP for a single Ethernet interface (RFC 2131). The shell and link keep
// running while the router or the cable is absent. All times are monotonic ms.
const (
	selecting = iota + 1
	requesting
	bound
	renewing
	rebinding
)

type lease struct {
	state, tries                 byte
	xid                          uint32
	server, offered              IP
	next, renew, rebind, expires uint64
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

func (s *Stack) discover() {
	if s.Address != 0 {
		s.dropAddress()
	}
	s.dhcp = lease{state: selecting, xid: s.dhcp.xid + 1}
	s.sendDHCP()
}

func (s *Stack) pollDHCP() {
	d := &s.dhcp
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
	s.sendDHCP()
}

func (s *Stack) sendDHCP() {
	d := &s.dhcp
	p := s.payload(8 + 300)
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
	b[240], b[241], b[242] = 53, 1, 3 // DHCPREQUEST
	if d.state == selecting {
		b[242] = 1
	}
	b[243], b[244], b[245] = 61, 7, 1
	copy(b[246:], s.MAC[:])
	o := b[252:]
	if d.state == requesting {
		o[0], o[1], o[6], o[7] = 50, 4, 54, 4
		put32(o[2:], uint32(d.offered))
		put32(o[8:], uint32(d.server))
		o = o[12:]
	}
	// Ask for subnet mask, router, DNS, time server and lease duration.
	copy(o, []byte{55, 5, 1, 3, 6, 42, 51, 255})
	dst := IP(0xffffffff)
	if d.state == renewing {
		dst = d.server
	}
	sum := checksum(p, pseudo(s.Address, dst, UDP, len(p)))
	if sum == 0 {
		sum = 0xffff
	}
	put16(p[6:], sum)
	s.output(dst, UDP, len(p))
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
	if d.state == bound || len(udp) < 8+240 || u16(udp) != 67 || int(u16(udp[4:])) != len(udp) ||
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
		s.sendDHCP()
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
	if o.mask == 0 {
		o.mask = s.Mask
	}
	if o.mask == 0 || ^o.mask&(^o.mask+1) != 0 {
		return false
	}
	if !unicast(o.router) || o.router&o.mask != ip&o.mask {
		o.router = 0
	}
	if !unicast(o.dns) {
		o.dns = 0
	}
	if !unicast(o.time) {
		o.time = 0
	}
	s.Config = Config{MAC: s.MAC, Address: ip, Mask: o.mask, Gateway: o.router, DNS: o.dns, Time: o.time}
	d.state, d.server = bound, o.server
	duration := uint64(o.seconds) * 1000
	d.renew, d.rebind, d.expires = s.now+duration/2, s.now+duration*7/8, s.now+duration
	if o.t1 != 0 && o.t1 < o.t2 && o.t2 < o.seconds {
		d.renew = s.now + uint64(o.t1)*1000
		d.rebind = s.now + uint64(o.t2)*1000
	}
	return true
}
