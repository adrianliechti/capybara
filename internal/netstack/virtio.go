package netstack

// TCPSegments transmits several MSS-sized segments and any shorter
// tail with one header. The IP checksum is complete, the TCP checksum
// contains the pseudo-header sum. A refusal leaves all bytes unsent.
type TCPSegments interface {
	SendSegments(header, first, second []byte, mss int) bool
}

// Every local destination must go through the switch. Also verify
// that the sender is still attached.
func (w *Switch) external(s *Stack, mac MAC) bool {
	active := false
	for _, h := range w.hosts {
		if h == nil {
			continue
		}
		if h.MAC == mac {
			return false
		}
		if h == s {
			active = true
		}
	}
	return active
}

// VirtIO 1.2, section 5.1.6. The modern header includes num_buffers
// even on a queue without merged receive buffers.
const (
	VirtIOHeader  = 12
	needsChecksum = 1
	dataValid     = 2
	tcpv4         = 1
)

// VirtIOTCP writes the segmentation request for IPv4 with no options.
// The receiver of a partial checksum must start at the TCP header.
func VirtIOTCP(h []byte, mss int) {
	clear(h[:VirtIOHeader])
	h[0], h[1] = needsChecksum, tcpv4
	h[2] = 14 + 20 + 20
	h[4], h[5] = byte(mss), byte(mss>>8)
	h[6], h[8] = 14+20, 16
}

func little16(b []byte) int { return int(b[0]) | int(b[1])<<8 }

// InputVirtIO takes one completed receive buffer from a device with
// GUEST_CSUM and GUEST_TSO4. Only a controller can vouch for a partial
// checksum. Local frames never pass here. No tunnels or merged buffers.
func (w *Switch) InputVirtIO(b []byte) {
	if len(b) < VirtIOHeader+14 {
		return
	}
	h, f := b[:VirtIOHeader], b[VirtIOHeader:]
	flags, gso := h[0], h[1]
	// Some devices leave num_buffers zero without MRG_RXBUF.
	partial := flags == needsChecksum
	if flags > dataValid || gso > tcpv4 || little16(h[10:]) > 1 ||
		gso == tcpv4 && !partial || gso == 0 && len(f) > MTU+14 {
		return
	}
	if gso == 0 && !partial {
		w.Input(f)
		return
	}
	if len(f) < 34 || u16(f[12:]) != etherIP || f[14]>>4 != 4 || u16(f[20:])&0xbfff != 0 {
		return
	}
	start := 14 + int(f[14]&15)*4
	end := 14 + int(u16(f[16:]))
	if start < 34 || end > len(f) || partial && little16(h[6:]) != start {
		return
	}
	offset := little16(h[8:])
	if f[23] == UDP && gso == 0 && offset == 6 && end >= start+8 {
		// Complete the checksum before normal UDP validation and
		// broadcast delivery. A transmitted zero means no checksum.
		sum := checksum(f[start:end], 0)
		if sum == 0 {
			sum = 0xffff
		}
		put16(f[start+6:], sum)
		w.Input(f)
		return
	}
	if f[23] != TCP || partial && offset != 16 || end < start+20 {
		return
	}
	hdr := int(f[start+12]>>4) * 4
	if hdr < 20 || end < start+hdr {
		return
	}
	if gso == tcpv4 {
		mss := little16(h[4:])
		control := f[start+13]
		if mss == 0 || start+hdr+mss > 14+MTU || control&ack == 0 ||
			control&^(ack|psh|fin) != 0 || end == start+hdr || end != len(f) {
			return
		}
	}
	if partial && u16(f[start+16:]) != ^checksum(nil, pseudo(IP(u32(f[26:])), IP(u32(f[30:])), TCP, end-start)) {
		return
	}
	if partial && start != 34 {
		// The stack always verifies TCP over IP options itself.
		put16(f[start+16:], checksum(f[start:end], 0))
		partial = false
	}
	for _, s := range w.hosts {
		if s != nil && s.MAC == MAC(f[:6]) {
			s.input(f, partial, gso == tcpv4)
			return
		}
	}
}
