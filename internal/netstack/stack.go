// Package netstack implements a single-interface IPv4 host. All storage is
// bounded and owned by Stack. The kernel serializes Input, Poll and socket
// calls on one CPU. A Link must finish consuming a frame before returning.
package netstack

type Link interface {
	Send(frame []byte) bool
}

type MAC [6]byte
type IP uint32 // e.g. 0x0a00020f is 10.0.2.15

type Config struct {
	MAC                         MAC
	Address, Mask, Gateway, DNS IP
	Time                        IP // of a time server, if DHCP names one
}

type Stats struct {
	Received, Sent, Dropped, Retransmits uint64
}

type Stack struct {
	Config
	Stats
	link         Link
	now          uint64 // monotonic milliseconds
	nextID, port uint16
	sequence     uint32
	frame        [14 + MTU]byte
	neighbors    [8]neighbor
	pending      [8]pending
	sockets      []Socket
	top          int // no socket from here on is in use
	dhcp         lease
}

const (
	MTU      = 1500
	ICMP     = 1
	TCP      = 6
	UDP      = 17
	etherIP  = 0x0800
	etherARP = 0x0806
)

// Attach supplies the memory for sockets, once and before Init.
func (s *Stack) Attach(sockets []Socket) { s.sockets = sockets }

func (s *Stack) Init(link Link, cfg Config, seed uint32) {
	s.dropAddress()
	s.link, s.Config = link, cfg
	s.dhcp = lease{}
	s.port = 49152 + uint16(seed&16383)
	s.sequence = seed
}

// A new network or expired lease invalidates queued datagrams, neighbors
// and all sockets bound to the old address. Never transmit a TCP FIN after
// losing the address. The next Open resets its socket buffers.
func (s *Stack) dropAddress() {
	s.Config = Config{MAC: s.MAC}
	for i := range s.sockets {
		s.sockets[i].proto = 0
	}
	for i := range s.pending {
		s.pending[i].hop = 0
	}
	clear(s.neighbors[:])
}

func (s *Stack) Up() bool { return s.link != nil && s.Address != 0 }

func u16(b []byte) uint16      { return uint16(b[0])<<8 | uint16(b[1]) }
func u32(b []byte) uint32      { return uint32(u16(b))<<16 | uint32(u16(b[2:])) }
func put16(b []byte, v uint16) { b[0], b[1] = byte(v>>8), byte(v) }
func put32(b []byte, v uint32) { put16(b, uint16(v>>16)); put16(b[2:], uint16(v)) }

// Checksum over the IP or transport header and payload, optionally
// seeded with the IPv4 pseudo-header. A valid incoming packet sums to 0.
func checksum(b []byte, sum uint32) uint16 {
	for len(b) >= 2 {
		sum += uint32(u16(b))
		b = b[2:]
	}
	if len(b) != 0 {
		sum += uint32(b[0]) << 8
	}
	for sum > 0xffff {
		sum = sum>>16 + sum&0xffff
	}
	return ^uint16(sum)
}

func pseudo(src, dst IP, proto byte, size int) uint32 {
	return uint32(src>>16) + uint32(src&65535) + uint32(dst>>16) + uint32(dst&65535) + uint32(proto) + uint32(size)
}

func (s *Stack) send(frame []byte) bool {
	if s.link.Send(frame) {
		s.Sent++
		return true
	}
	s.Dropped++
	return false
}

func (s *Stack) ethernet(dst MAC, typ uint16) {
	copy(s.frame[:6], dst[:])
	copy(s.frame[6:12], s.MAC[:])
	put16(s.frame[12:], typ)
}

// Input consumes one Ethernet frame without its FCS. Ignore unrelated
// traffic, malformed IP lengths, bad checksums and all fragments.
func (s *Stack) Input(b []byte) {
	s.Received++
	if len(b) >= 14 && (MAC(b[:6]) == s.MAC || MAC(b[:6]) == broadcast()) {
		switch u16(b[12:]) {
		case etherARP:
			if s.Up() && s.inputARP(b) {
				return
			}
		case etherIP:
			if s.inputIP(b[14:]) {
				return
			}
		}
	}
	s.Dropped++
}

func (s *Stack) inputIP(b []byte) bool {
	if len(b) < 20 || b[0]>>4 != 4 || b[8] == 0 || u16(b[6:])&0xbfff != 0 {
		return false
	}
	n := int(b[0]&15) * 4
	total := int(u16(b[2:]))
	if n < 20 || total < n || total > MTU || total > len(b) || checksum(b[:n], 0) != 0 {
		return false
	}
	src, dst := IP(u32(b[12:])), IP(u32(b[16:]))
	if !unicast(src) || src == dst {
		return false
	}
	data := b[n:total]
	if s.dhcp.state != 0 && b[9] == UDP && len(data) >= 8 && u16(data[2:]) == 68 {
		return s.inputDHCP(src, dst, data)
	}
	if !s.Up() || dst != s.Address {
		return false
	}
	switch b[9] {
	case ICMP:
		return s.inputICMP(src, data)
	case UDP:
		return s.inputUDP(src, data)
	case TCP:
		return s.inputTCP(src, data)
	}
	return false
}

func unicast(ip IP) bool {
	return ip>>24 != 0 && ip>>24 != 127 && ip>>24 < 224
}

// The caller builds its segment directly after the IPv4 header.
func (s *Stack) payload(n int) []byte { return s.frame[34 : 34+n] }

func (s *Stack) output(dst IP, proto byte, n int) bool {
	h := s.frame[14:34]
	s.nextID++
	h[0], h[1] = 0x45, 0
	put16(h[2:], uint16(20+n))
	put16(h[4:], s.nextID)
	put16(h[6:], 0x4000) // don't fragment
	h[8], h[9] = 64, proto
	put16(h[10:], 0)
	put32(h[12:], uint32(s.Address))
	put32(h[16:], uint32(dst))
	put16(h[10:], checksum(h, 0))
	if dst == 0xffffffff {
		s.ethernet(broadcast(), etherIP)
		return s.send(s.frame[:34+n])
	}
	hop := dst
	if dst&s.Mask != s.Address&s.Mask {
		hop = s.Gateway
		if hop == 0 {
			s.Dropped++
			return false
		}
	}
	for i := range s.neighbors {
		e := &s.neighbors[i]
		if e.ip == hop && e.expires > s.now {
			s.ethernet(e.mac, etherIP)
			return s.send(s.frame[:34+n])
		}
	}
	// Preserve a datagram (especially the first DNS request) while ARP
	// is in progress. The ARP request reuses the TX scratch frame.
	for i := range s.pending {
		p := &s.pending[i]
		if p.hop == 0 {
			p.hop, p.sent, p.attempts = hop, s.now, 1
			p.length = 34 + n
			copy(p.frame[14:p.length], s.frame[14:p.length])
			s.arp(hop, broadcast(), 1)
			return true
		}
	}
	s.Dropped++
	return false
}

type neighbor struct {
	ip      IP
	mac     MAC
	expires uint64
}

type pending struct {
	hop              IP
	sent             uint64
	attempts, length int
	frame            [14 + MTU]byte
}

func broadcast() MAC { return MAC{255, 255, 255, 255, 255, 255} }

func (s *Stack) arp(ip IP, mac MAC, op uint16) {
	s.ethernet(mac, etherARP)
	b := s.frame[14:42]
	put16(b, 1)
	put16(b[2:], etherIP)
	b[4], b[5] = 6, 4
	put16(b[6:], op)
	copy(b[8:], s.MAC[:])
	put32(b[14:], uint32(s.Address))
	clear(b[18:24])
	if op == 2 {
		copy(b[18:24], mac[:])
	}
	put32(b[24:], uint32(ip))
	s.send(s.frame[:42])
}

func (s *Stack) inputARP(frame []byte) bool {
	b := frame[14:]
	if len(b) < 28 || u16(b) != 1 || u16(b[2:]) != etherIP || b[4] != 6 || b[5] != 4 || IP(u32(b[24:])) != s.Address {
		return false
	}
	op := u16(b[6:])
	src, mac := IP(u32(b[14:])), MAC(b[8:14])
	if (op != 1 && op != 2) || mac != MAC(frame[6:12]) || mac[0]&1 != 0 || mac == (MAC{}) ||
		src == s.Address || src&s.Mask != s.Address&s.Mask || (op == 2 && MAC(b[18:24]) != s.MAC) {
		return false
	}
	entry := &s.neighbors[0]
	for i := range s.neighbors {
		e := &s.neighbors[i]
		if e.ip == src {
			entry = e
			break
		}
		if e.expires < entry.expires {
			entry = e
		}
	}
	*entry = neighbor{src, mac, s.now + 60000}
	if op == 1 {
		s.arp(src, mac, 2)
	}
	for i := range s.pending {
		p := &s.pending[i]
		if p.hop == src {
			copy(p.frame[:6], mac[:])
			copy(p.frame[6:12], s.MAC[:])
			put16(p.frame[12:], etherIP)
			s.send(p.frame[:p.length])
			p.hop = 0
		}
	}
	return true
}

// Poll advances DHCP, ARP and TCP timers. now is in milliseconds.
func (s *Stack) Poll(now uint64) {
	s.now = now
	if s.dhcp.state != 0 {
		s.pollDHCP()
	}
	for i := range s.pending {
		p := &s.pending[i]
		if p.hop != 0 && now-p.sent >= 500 {
			if p.attempts == 3 {
				p.hop = 0
				s.Dropped++
			} else {
				p.sent = now
				p.attempts++
				s.arp(p.hop, broadcast(), 1)
			}
		}
	}
	for s.top > 0 && s.sockets[s.top-1].proto == 0 {
		s.top--
	}
	for i := range s.sockets[:s.top] {
		c := &s.sockets[i]
		if c.proto == TCP {
			s.tickTCP(c)
		}
	}
}
