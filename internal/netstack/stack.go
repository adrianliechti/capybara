// Package netstack implements IPv4 hosts with one interface each, and the
// switch between them. All storage is bounded and owned by Stack. The kernel
// serializes Input, Poll and socket calls. A Link must finish consuming a
// frame before returning.
package netstack

import checksums "github.com/adrianliechti/capybara/internal/checksum"

type Link interface {
	Send(frame []byte) bool
}

// PollInterval returns the delay in counter ticks for a link without
// receive interrupts. Look for ACKs every 50 us during a burst. As the
// link goes quiet, wait a tenth of the time since the last frame, up to
// 1 ms. This avoids a sudden jump in latency between short exchanges.
func PollInterval(hz, elapsed uint64) uint64 {
	return max(1, min(hz/1000, max(hz/20000, elapsed/10)))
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
	Name         [48]byte // which the router learns, padded with zeros
	Conflict     MAC      // who has the fixed address already, or zero
	link         Link
	lan          *Switch // that the host is at, or nil
	from         MAC     // who sent the frame that Input looks at
	now          uint64  // monotonic milliseconds
	nextID, port uint16
	sequence     uint32
	frame        [14 + MTU]byte
	neighbors    [8]neighbor
	pending      [8]pending
	sockets      []Socket
	windowBytes  int
	bulk         *BulkBuffer
	pendingCount int     // full segments covered by pendingACK
	pendingACK   *Socket // at most one per host during a receive batch
	top          int     // no socket from here on is in use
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

// BulkBuffer is an optional larger send ring for one busy TCP stream.
type BulkBuffer [88 << 10]byte

// AttachBulk supplies its storage before the first connection opens.
func (s *Stack) AttachBulk(b *BulkBuffer) { s.bulk = b }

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
// and connections. Never transmit a TCP FIN after losing the address. Their
// owners learn it from an error. What waits for anybody goes on with the next
// address.
func (s *Stack) dropAddress() {
	s.Config = Config{MAC: s.MAC}
	for i := range s.sockets[:s.top] {
		c := &s.sockets[i]
		switch {
		case c.proto == 0 || c.bound == Loopback || c.proto == TCP && c.state == listening:
		case c.closed || c.pending:
			s.recycle(c)
		case c.peer.IP != 0:
			c.err = NetDown
		}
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
	if len(b) >= 128 {
		partial, n := checksums.NetworkSum(b)
		sum += partial
		b = b[n:]
	}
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
func (s *Stack) Input(b []byte) { s.input(b, false, false) }

func (s *Stack) input(b []byte, tcpChecked, combined bool) {
	s.Received++
	if len(b) >= 14 && (MAC(b[:6]) == s.MAC || MAC(b[:6]) == broadcast()) {
		s.from = MAC(b[6:12])
		switch u16(b[12:]) {
		case etherARP:
			if s.inputARP(b) {
				return
			}
		case etherIP:
			if s.inputIP(b[14:], tcpChecked, combined) {
				return
			}
		}
	}
	s.Dropped++
}

func (s *Stack) inputIP(b []byte, tcpChecked, combined bool) bool {
	if len(b) < 20 || b[0]>>4 != 4 || b[8] == 0 || u16(b[6:])&0xbfff != 0 {
		return false
	}
	n := int(b[0]&15) * 4
	total := int(u16(b[2:]))
	if n < 20 || total < n || total > MTU && !combined || total > len(b) || checksum(b[:n], 0) != 0 {
		return false
	}
	src, dst := IP(u32(b[12:])), IP(u32(b[16:]))
	if !unicast(src) || s.isBroadcast(src) || src == dst {
		return false
	}
	data := b[n:total]
	if s.dhcp.state != 0 && b[9] == UDP && len(data) >= 8 && u16(data[2:]) == 68 {
		return s.inputDHCP(src, dst, data)
	}
	if !s.Up() || dst != s.Address && !(b[9] == UDP && s.isBroadcast(dst)) {
		return false
	}
	switch b[9] {
	case ICMP:
		return s.inputICMP(src, data)
	case UDP:
		return s.inputUDP(src, dst, data)
	case TCP:
		return s.receiveTCP(src, data, tcpChecked && n == 20)
	}
	return false
}

func unicast(ip IP) bool {
	return ip>>24 != 0 && ip>>24 != 127 && ip>>24 < 224
}

// A /31 or /32 has no directed broadcast address.
func (s *Stack) isBroadcast(ip IP) bool {
	return ip == 0xffffffff || ^s.Mask > 1 && ip == s.Address|^s.Mask
}

// The caller builds its segment directly after the IPv4 header.
func (s *Stack) payload(n int) []byte { return s.frame[34 : 34+n] }

func (s *Stack) buildIP(dst IP, proto byte, n int) []byte {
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
	return h
}

func (s *Stack) output(dst IP, proto byte, n int) bool {
	h := s.buildIP(dst, proto, n)
	put16(h[10:], checksum(h, 0))
	if s.isBroadcast(dst) {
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

func (s *Stack) arp(ip IP, mac MAC, op uint16) bool {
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
	return s.send(s.frame[:42])
}

func (s *Stack) inputARP(frame []byte) bool {
	b := frame[14:]
	if len(b) < 28 || u16(b) != 1 || u16(b[2:]) != etherIP || b[4] != 6 || b[5] != 4 {
		return false
	}
	op := u16(b[6:])
	src, mac := IP(u32(b[14:])), MAC(b[8:14])
	if s.dhcp.state == probing && src == s.dhcp.offered && mac != s.MAC {
		s.Conflict = mac
		return true
	}
	if !s.Up() || IP(u32(b[24:])) != s.Address {
		return false
	}
	// Somebody who looks whether our address is free has none yet.
	if op == 1 && src == 0 && mac == MAC(frame[6:12]) && mac[0]&1 == 0 {
		return s.arp(0, mac, 2)
	}
	// A cloud gives a host a /32, and its metadata service on the same link asks
	// with an address of its own. Answer, but only the router is a neighbor.
	if op == 1 && ^s.Mask == 0 && unicast(src) && src != s.Address && src != s.Gateway &&
		mac == MAC(frame[6:12]) && mac[0]&1 == 0 && mac != (MAC{}) {
		return s.arp(src, mac, 2)
	}
	if (op != 1 && op != 2) || mac != MAC(frame[6:12]) || mac[0]&1 != 0 || mac == (MAC{}) ||
		src == s.Address || src&s.Mask != s.Address&s.Mask && (src != s.Gateway || src == 0) || (op == 2 && MAC(b[18:24]) != s.MAC) {
		return false
	}
	s.learn(src, mac)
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

// learn remembers a neighbor in place of the oldest one.
func (s *Stack) learn(ip IP, mac MAC) {
	entry := &s.neighbors[0]
	for i := range s.neighbors {
		e := &s.neighbors[i]
		if e.ip == ip {
			entry = e
			break
		}
		if e.expires < entry.expires {
			entry = e
		}
	}
	*entry = neighbor{ip, mac, s.now + 60000}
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
