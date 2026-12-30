// Package mlx5 drives the Ethernet function of a ConnectX-6 Lx.
// All offsets and lengths in a firmware message are big endian. The
// caller serializes the device. No command needs another CPU to run.
package mlx5

// Bus provides the PCI and DMA operations the driver needs. Register
// values are in host byte order. Observe (acquire) and Publish (release)
// each access one aligned, coherent DMA word exactly once.
// Block returns a cleared, aligned, contiguous 2 MiB DMA area. Keep
// these areas mapped until the function has been stopped or reset.
type Bus interface {
	Read(offset uint32) uint32
	Write(offset, value uint32)
	Ring(offset uint32, value uint64)
	Observe(*byte) uint32
	Publish(*byte, uint32)
	Barrier()
	Millis() uint64
	Block() (uint64, []byte)
}

const (
	DeviceID = 0x101f
	VendorID = 0x15b3

	// One page for command descriptors. The first 16 bytes of a
	// request and reply are in the descriptor. Each further 512
	// bytes has a separate aligned mailbox with a 64-byte trailer.
	page       = 4096
	blockSize  = 2 << 20
	inline     = 16
	payload    = 512
	mailStride = 1024
	mailCount  = 16
	maxMessage = mailCount * payload
	inBuf      = page
	outBuf     = inBuf + maxMessage
	inMail     = outBuf + maxMessage
	outMail    = inMail + mailCount*mailStride
	queues     = outMail + mailCount*mailStride

	cmdHigh      = 0x10
	cmdLow       = 0x14
	cmdKick      = 0x18
	initializing = 0x1fc
)

// Failure identifies the failed command. Firmware status is separate
// from the transport's delivery status.
type Failure struct {
	Op       uint16
	Delivery byte
	Status   byte
	Syndrome uint32
}

type commandPort struct {
	bus     Bus
	base    uint64
	mem     []byte
	token   byte
	stalled bool // an outstanding DMA may still own the descriptor
	Last    Failure
}

func get16(b []byte) uint16    { return uint16(b[0])<<8 | uint16(b[1]) }
func get32(b []byte) uint32    { return uint32(get16(b))<<16 | uint32(get16(b[2:])) }
func put16(b []byte, n uint16) { b[0], b[1] = byte(n>>8), byte(n) }
func put32(b []byte, n uint32) { put16(b, uint16(n>>16)); put16(b[2:], uint16(n)) }
func put64(b []byte, n uint64) { put32(b, uint32(n>>32)); put32(b[4:], uint32(n)) }
func checkByte(b []byte) byte {
	x := byte(0xff)
	for _, v := range b {
		x ^= v
	}
	return x
}

// Command interface revision 5. Reject a queue layout that would
// overlap a message or put the owner bit outside its descriptor.
func (c *commandPort) open(bus Bus) string {
	if c.bus != nil {
		return "command queue already in use"
	}
	if bus.Read(4)>>16 != 5 {
		return "unsupported command interface"
	}
	start := bus.Millis()
	for bus.Read(initializing)&(1<<31) != 0 {
		if bus.Millis()-start >= 5000 {
			return "firmware is still initializing"
		}
	}
	reg := bus.Read(cmdLow)
	count, stride := (reg>>4)&15, reg&15
	if (reg>>8)&7 != 1 {
		return "command queue not disabled"
	}
	if count > 5 || stride < 6 || stride+count > 12 {
		return "unsupported command queue"
	}
	base, mem := bus.Block()
	if base == 0 || base&(blockSize-1) != 0 || len(mem) != blockSize {
		return "no command memory"
	}
	c.bus, c.base, c.mem = bus, base, mem
	bus.Barrier()
	bus.Write(cmdHigh, uint32(base>>32))
	bus.Write(cmdLow, uint32(base))
	bus.Barrier()
	return ""
}

// Start with a zeroed buffer so no field from an unrelated operation
// can survive. All callers choose lengths from the hardware format.
func (c *commandPort) request(op, mode uint16, size int) []byte {
	b := c.mem[inBuf : inBuf+size : outBuf]
	clear(b)
	put16(b, op)
	put16(b[6:], mode)
	return b
}

func (c *commandPort) chain(at int, b []byte, send bool) uint64 {
	if len(b) <= inline {
		return 0
	}
	first := c.base + uint64(at)
	b = b[inline:]
	for i := 0; len(b) > 0; i++ {
		m := c.mem[at : at+576]
		clear(m)
		n := min(len(b), payload)
		if send {
			copy(m, b[:n])
		}
		b = b[n:]
		at += mailStride
		if len(b) > 0 {
			put64(m[560:], c.base+uint64(at))
		}
		put32(m[568:], uint32(i))
		m[573] = c.token
		m[574] = checkByte(m[512:574])
		m[575] = checkByte(m[:575])
	}
	return first
}

// The command and page manager share one synchronous slot. Never
// reuse a timed-out slot or consume data from an old completion.
func (c *commandPort) execute(in []byte, reply int) ([]byte, string) {
	if c.stalled {
		return nil, "command queue stopped"
	}
	if len(in) < inline || len(in) > maxMessage || reply < inline || reply > maxMessage {
		return nil, "invalid command length"
	}
	c.Last = Failure{Op: get16(in)}
	c.token++
	if c.token == 0 {
		c.token++
	}
	out := c.mem[outBuf : outBuf+reply : inMail]
	entry := c.mem[:64]
	clear(entry)
	entry[0] = 7
	put32(entry[4:], uint32(len(in)))
	put64(entry[8:], c.chain(inMail, in, true))
	copy(entry[16:32], in[:inline])
	put64(entry[48:], c.chain(outMail, out, false))
	put32(entry[56:], uint32(reply))
	entry[60], entry[63] = c.token, 1
	entry[61] = checkByte(entry)
	c.bus.Barrier()
	c.bus.Write(cmdKick, 1)
	start := c.bus.Millis()
	for c.bus.Observe(&entry[60])&1 != 0 {
		if c.bus.Millis()-start >= 5000 {
			c.stalled = true
			return nil, "command timeout"
		}
	}
	c.bus.Barrier()
	c.Last.Delivery = entry[63] >> 1
	if entry[60] != c.token || c.Last.Delivery != 0 {
		c.stalled = true
		return nil, "command delivery failed"
	}
	c.Last.Status = entry[32]
	c.Last.Syndrome = get32(entry[36:])
	if c.Last.Status != 0 {
		return nil, "command rejected"
	}
	copy(out[:inline], entry[32:48])
	for i, pos := inline, outMail; i < len(out); i, pos = i+payload, pos+mailStride {
		n := min(payload, len(out)-i)
		copy(out[i:i+n], c.mem[pos:pos+n])
	}
	return out, ""
}

func (c *commandPort) simple(op uint16) string {
	_, msg := c.execute(c.request(op, 0, 16), 16)
	return msg
}
