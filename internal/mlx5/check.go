package mlx5

// CheckFrames crosses both the descriptor owner bit and the 16-bit
// producer index. The extra two rings end on a full burst.
const CheckFrames = 65536 + 2*slots

// Test frames use the local experimental EtherType and the station
// address for both ends. The four-byte sequence number detects stale,
// reordered or repeated frames even across a wrap.
func (d *Device) testFrame(frame []byte, n int) []byte {
	size := 60
	switch n & 7 {
	case 0:
		size = 1514
	case 1:
		size = 128
	case 2:
		size = 65
	case 3:
		size = 60
	default:
		size = 60 + n%1455
	}
	frame = frame[:size]
	copy(frame[:], d.MAC[:])
	copy(frame[6:], d.MAC[:])
	put16(frame[12:], 0x88b5)
	put32(frame[14:], uint32(n))
	for i := 18; i < len(frame); i++ {
		frame[i] = byte(i ^ n)
	}
	return frame
}

// Check is for a dedicated offline port, before attaching to any stack.
func (d *Device) Check(burst int) string {
	if !d.active || !d.loopback || burst <= 0 || burst > slots || CheckFrames%burst != 0 {
		return "invalid loopback test"
	}
	if up, msg := d.Link(); msg != "" || up {
		return "loopback needs an isolated port"
	}
	scratch := d.mem[packets+packetBytes:][:1514]
	for base := 0; base < CheckFrames; base += burst {
		for i := range burst {
			if !d.Send(d.testFrame(scratch, base+i)) {
				return "loopback send failed"
			}
		}
		d.Flush()
		start := d.bus.Millis()
		for got := 0; got < burst || d.retired != d.sent; {
			d.Poll()
			if d.Error != "" {
				return d.Error
			}
			if d.bus.Millis()-start >= 1000 {
				return "loopback timeout"
			}
			if got == burst {
				continue
			}
			frame := d.Receive()
			if frame == nil {
				continue
			}
			ref := d.testFrame(scratch, base+got)
			if len(frame) != len(ref) {
				return "loopback size mismatch"
			}
			for i, b := range ref {
				if frame[i] != b {
					return "loopback content mismatch"
				}
			}
			d.Return()
			got++
		}
	}
	if d.Dropped != 0 || d.Receive() != nil || d.Error != "" {
		return "loopback completion mismatch"
	}
	return ""
}

// Equal checks every byte, including a partial word at the end. The
// boot runtime compares unaligned slices byte by byte.
func Equal(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for len(a) >= 32 {
		if *(*[8]byte)(a) != *(*[8]byte)(b) || *(*[8]byte)(a[8:]) != *(*[8]byte)(b[8:]) ||
			*(*[8]byte)(a[16:]) != *(*[8]byte)(b[16:]) || *(*[8]byte)(a[24:]) != *(*[8]byte)(b[24:]) {
			return false
		}
		a, b = a[32:], b[32:]
	}
	for i, v := range a {
		if v != b[i] {
			return false
		}
	}
	return true
}

// Stream keeps multiple batches in flight. The sequence numbers on
// both sides of the DMA segment distinguish stale data from a new
// inline header. Measure the normal Send and Receive paths, not the
// variable-length payload generator used to test the ring boundaries.
const StreamFrames = 256 << 10
const StreamSize = 1514

func (d *Device) Stream() string {
	if !d.active || !d.loopback || d.sent != d.retired || d.held {
		return "invalid stream state"
	}
	if up, msg := d.Link(); msg != "" || up {
		return "stream needs an isolated port"
	}
	template := d.testFrame(d.mem[packets+packetBytes:], 0)
	start, last := d.retired, d.bus.Millis()
	sent, got := 0, 0
	for got < StreamFrames || d.retired-start != StreamFrames {
		d.Poll()
		if !d.active {
			return d.Error
		}
		for range 64 {
			if got == sent {
				break
			}
			b := d.Receive()
			if b == nil {
				break
			}
			put32(template[14:], uint32(got))
			put32(template[StreamSize-4:], uint32(got))
			if !Equal(b, template) {
				return "DMA stream content mismatch"
			}
			d.Return()
			got++
		}
		if d.bus.Millis()-last >= 3000 {
			return "DMA stream timeout"
		}
		for range 64 {
			if sent == StreamFrames || sent-got >= slots-64 {
				break
			}
			put32(template[14:], uint32(sent))
			put32(template[StreamSize-4:], uint32(sent))
			if !d.Send(template) {
				break
			}
			sent++
		}
		d.Flush()
	}
	if d.Dropped != 0 || d.Error != "" {
		return "DMA stream failure"
	}
	return ""
}

// Drained reports whether each looped frame has completed on both queues.
func (d *Queue) Drained() bool {
	return d.active && d.loopback && d.sent == d.retired && d.sent == d.received && d.Dropped == 0
}

// CheckChecksum first asks the device to insert both checksums. It then
// loops the received bytes back without offloading, with one payload
// bit flipped. A valid receive indication on the second pass is a fault.
func (d *Device) CheckChecksum() string {
	if !d.Checksums || !d.Drained() {
		return "checksum test unavailable"
	}
	if up, msg := d.Link(); msg != "" || up {
		return "checksum test needs an isolated port"
	}
	f := d.mem[packets+packetBytes:][:119]
	clear(f)
	copy(f, d.MAC[:])
	copy(f[6:], d.MAC[:])
	put16(f[12:], 0x0800)
	f[14], f[22], f[23] = 0x45, 64, 6
	put16(f[16:], uint16(len(f)-14))
	put32(f[26:], 0xc0000201)
	put32(f[30:], 0xc0000202)
	put16(f[34:], 5201)
	put16(f[36:], 51001)
	f[46], f[47] = 0x50, 0x18
	for i := 54; i < len(f); i++ {
		f[i] = byte(i)
	}
	for pass := range 2 {
		if pass == 0 {
			if !d.SendTCP(f[:54], f[54:75], f[75:]) {
				return "checksum send failed"
			}
		} else {
			f[118] ^= 1
			if !d.Send(f) {
				return "negative checksum send failed"
			}
		}
		d.Flush()
		start := d.bus.Millis()
		for !d.Drained() {
			d.Poll()
			if !d.active || d.bus.Millis()-start > 1000 {
				return "checksum test timeout"
			}
			b := d.Receive()
			if b == nil {
				continue
			}
			if len(b) != len(f) || d.CheckedTCP() != (pass == 0) {
				return "bad receive checksum indication"
			}
			if pass == 0 {
				if sum(b[14:34], 0) != 65535 || sum(b[34:], sum(b[26:34], 6+uint32(len(b)-34))) != 65535 {
					return "bad transmit checksum"
				}
				copy(f[24:26], b[24:26])
				copy(f[50:52], b[50:52])
			}
			if !Equal(b, f) {
				return "bad checksum test contents"
			}
			d.Return()
		}
	}
	return ""
}

func sum(b []byte, total uint32) uint32 {
	for len(b) >= 2 {
		total += uint32(get16(b))
		b = b[2:]
	}
	if len(b) != 0 {
		total += uint32(b[0]) << 8
	}
	for total > 65535 {
		total = (total & 65535) + (total >> 16)
	}
	return total
}

// Transmitted reports completion of every submitted packet.
func (q *Queue) Transmitted() bool {
	return q.active && q.sent == q.retired && q.Dropped == 0
}
