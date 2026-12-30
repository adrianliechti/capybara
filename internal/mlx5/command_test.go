package mlx5

import (
	"bytes"
	"encoding/binary"
	"slices"
	"testing"
	"unsafe"
)

// An independent reader of the device-visible command stream. Keep the
// DMA base above 4 GiB so a truncated pointer fails even in small tests.
const dma = uint64(0x180000000)

var be = binary.BigEndian
var station = [6]byte{2, 0, 0, 0, 0, 9}

type adapter struct {
	uplink                                       bool
	invalidState                                 bool
	rate                                         uint16
	t                                            *testing.T
	reg                                          map[uint32]uint32
	block                                        []byte
	allocated                                    int
	tick                                         uint64
	calls                                        []uint16
	pages                                        map[uint64]bool
	fail                                         uint16
	timeout, wrongToken, delivery, badPage, link bool
	lastToken                                    byte
	capable, noCS, lie                           bool
	doorbells                                    byte
	rx                                           int
	posted, completions                          uint32
	uarBank                                      uint32
	corrupt                                      bool
	pas                                          uint64
	guests                                       []byte
}

func card(t *testing.T) *adapter {
	return &adapter{t: t, reg: map[uint32]uint32{4: 0x503e8, 0x14: 0x156}, pages: make(map[uint64]bool)}
}
func (a *adapter) Read(at uint32) uint32 { return a.reg[at] }
func (a *adapter) Write(at, val uint32) {
	a.reg[at] = val
	if at == 0x18 {
		if val != 1 || uint64(a.reg[0x10])<<32|uint64(a.reg[0x14]) != dma {
			a.t.Fatal("command doorbell")
		}
		a.execute()
	}
}
func (a *adapter) Millis() uint64          { a.tick++; return a.tick / 4 }
func (*adapter) Barrier()                  {}
func (*adapter) Publish(p *byte, v uint32) { be.PutUint32(unsafe.Slice(p, 4), v) }
func (*adapter) Observe(b *byte) uint32    { return be.Uint32(unsafe.Slice(b, 4)) }
func (a *adapter) Block() (uint64, []byte) {
	if a.allocated == 0 {
		a.block = make([]byte, 2<<20)
	}
	phys := dma + uint64(a.allocated)*(2<<20)
	a.allocated++
	if phys == dma {
		return phys, a.block
	}
	return phys, make([]byte, 2<<20)
}

func checksum(b []byte) byte {
	var v byte
	for _, x := range b {
		v ^= x
	}
	return v
}

func (a *adapter) message(inline, ptr []byte, body []byte, send bool) {
	if send {
		copy(body, inline)
	} else {
		copy(inline, body)
	}
	body = body[16:]
	addr := be.Uint64(ptr)
	for i := 0; len(body) > 0; i++ {
		if addr < dma || addr > dma+uint64(len(a.block))-1024 || addr&1023 != 0 {
			a.t.Fatalf("mailbox address %#x", addr)
		}
		m := a.block[addr-dma:][:576]
		if m[573] != a.lastToken || be.Uint32(m[568:]) != uint32(i) || checksum(m[512:575]) != 255 || checksum(m) != 255 {
			a.t.Fatalf("bad mailbox %d", i)
		}
		if send {
			copy(body, m[:512])
		} else {
			copy(m[:512], body)
		}
		addr = be.Uint64(m[560:])
		body = body[min(len(body), 512):]
	}
	if addr != 0 {
		a.t.Fatal("extra mailbox")
	}
}

func (a *adapter) execute() {
	d := a.block[:64]
	if d[0] != 7 || d[60] == 0 || d[60] == a.lastToken || d[63] != 1 || checksum(d) != 255 {
		a.t.Fatalf("invalid command descriptor %x", d)
	}
	a.lastToken = d[60]
	in := make([]byte, be.Uint32(d[4:]))
	out := make([]byte, be.Uint32(d[56:]))
	a.message(d[16:32], d[8:16], in, true)
	op := be.Uint16(in)
	a.calls = append(a.calls, op)
	if a.timeout {
		return
	}
	if a.fail == op {
		out[0] = 3
		be.PutUint32(out[4:], 0x312345)
	} else {
		a.reply(op, in, out)
	}
	a.message(d[32:48], d[48:56], out, false)
	d[63] = 0
	if a.delivery {
		d[63] = 4
	}
	if a.wrongToken {
		d[60]++
	}
}

func (a *adapter) reply(op uint16, in, out []byte) {
	switch op {
	case 0x10a:
		out[111] = 2
	case 0x10b:
		if be.Uint16(in[10:]) != 1 {
			a.t.Fatal("protocol version")
		}
	case 0x100:
		c := out[16:]
		if in[7] == 3 {
			if !a.capable {
				a.t.Fatal("unexpected Ethernet capabilities request")
			}
			if !a.noCS {
				c[0] = 0x80
			}
			return
		}
		if a.capable {
			c[0x43] = 8
		}
		c[0x34], c[0x36], c[0x70] = 2, 1, 128
		c[0x19], c[0x1c], c[0x7b] = 15, 12, 16
		c[0x4d], c[0x7f] = 9, 4
	case 0x107:
		out[11] = 7
		n := uint32(3)
		if in[7] == 2 {
			n = 513
		}
		be.PutUint32(out[12:], n)
	case 0x108:
		if be.Uint16(in[10:]) != 7 {
			a.t.Fatal("function ID")
		}
		n := int(be.Uint32(in[12:]))
		switch in[7] {
		case 0:
			if n != 0 {
				a.t.Fatal("loan refusal")
			}
		case 1:
			for i := range n {
				p := be.Uint64(in[16+8*i:])
				if p < dma+(2<<20) || p >= dma+uint64(a.allocated)*(2<<20) || p&4095 != 0 || a.pages[p] {
					a.t.Fatalf("bad loan %#x", p)
				}
				a.pages[p] = true
			}
		case 2:
			n = min(n, len(a.pages), 147) // a partial, unordered return
			be.PutUint32(out[8:], uint32(n))
			for p := range a.pages {
				if n == 0 {
					break
				}
				n--
				delete(a.pages, p)
				if a.badPage {
					p = dma
				}
				be.PutUint64(out[16+8*n:], p)
			}
		}
	case 0x754:
		copy(out[0x106:], station[:])
	case 0x750:
		switch be.Uint16(in[6:]) {
		case 0:
			out[15] = 0x10
			if a.link {
				out[15]++
			}
		case 2:
			out[15] = 0x20
			if a.uplink {
				out[15]++
			}
			if a.invalidState {
				out[15] |= 7
			}
		default:
			a.t.Fatal("unexpected port state selector")
		}
	case 0x805:
		var want [80]byte
		want[0], want[1], want[7] = 8, 5, 1
		want[10], want[11] = 0x50, 4
		want[17], want[19] = 1, 4
		if len(out) != 80 || !bytes.Equal(in, want[:]) {
			a.t.Fatal("expected a read-only Ethernet PTYS request")
		}
		be.PutUint16(out[22:], a.rate)
		be.PutUint32(out[24:], 1<<6) // advertised capability alone is insufficient
	case 0x755:
		if be.Uint32(in[12:]) != 4 || 512+8*int(be.Uint16(in[0x1f2:])) != len(in) {
			a.t.Fatal("vport list")
		}
		if in[0x1f0] == 0 {
			a.guests = bytes.Clone(in[512:])
		}
	case 0x802:
		out[11] = 3 + a.doorbells
		a.doorbells++
	case 0x200:
		if in[18] != 13 || be.Uint64(in[40:]) != 1<<20 || be.Uint32(in[96:]) != 128 {
			a.t.Fatal("packet memory key")
		}
		a.pas = be.Uint64(in[272:])
		for i := range 256 {
			if be.Uint64(in[272+i*8:]) != a.pas+uint64(i*4096) {
				a.t.Fatal("non-contiguous packet memory")
			}
		}
		out[11] = 5
	case 0x301:
		out[11] = 4
	case 0x904, 0x908:
		uar := be.Uint32(in[92:])
		if op == 0x904 {
			if uar != uint32(2+a.doorbells) || in[113] != 6 {
				a.t.Fatal("send queue")
			}
			out[11] = 19
		} else {
			if uar != 0 || in[113] != 4 {
				a.t.Fatal("receive UAR is reserved")
			}
			out[11] = 20
		}
	case 0x900:
		if be.Uint32(in[60:]) != 20 {
			a.t.Fatal("receive route")
		}
		out[11] = 9
	case 0x936:
		if be.Uint32(in[0x340:]) != 2<<24|9 || be.Uint16(in[78:]) != 4 {
			a.t.Fatal("flow rule")
		}
	}
}

func startTest(t *testing.T) (*Device, *adapter) {
	a := card(t)
	d := new(Device)
	if msg := d.Start(a); msg != "" {
		t.Fatal(msg)
	}
	if d.MAC != station || d.Pages != 516 || len(a.pages) != 516 {
		t.Fatal("boot")
	}
	return d, a
}

func TestBootAndRelease(t *testing.T) {
	d, a := startTest(t)
	if msg := d.OpenQueues(false); msg != "" {
		t.Fatal(msg)
	}
	if d.Check(1) == "" || len(a.guests) != 8 || !bytes.Equal(a.guests[2:], station[:]) {
		t.Fatal("ordinary port")
	}
	m := [6]byte{2, 3, 4, 5, 6, 7}
	if d.SetGuests([][6]byte{m}) != "" || !bytes.Equal(a.guests[10:], m[:]) || d.SetGuests(make([][6]byte, 16)) == "" {
		t.Fatal("guest addresses")
	}
	if msg := d.Stop(); msg != "" {
		t.Fatal(msg)
	}
	want := []uint16{0x92f, 0x938, 0x934, 0x931, 0x902, 0x906, 0x401, 0x90a, 0x401, 0x914, 0x302, 0x202, 0x817, 0x801, 0x803, 0x103}
	if !slices.Equal(a.calls[len(a.calls)-len(want)-5:len(a.calls)-5], want) || len(a.pages) != 0 || a.reg[20]&256 == 0 {
		t.Fatalf("shutdown %x", a.calls)
	}
}

func TestGuardedStartup(t *testing.T) {
	for _, v := range []uint32{0x56, 0x158, 0x155, 0x356, 0x196} {
		a := card(t)
		a.reg[0x14] = v
		if new(Device).Start(a) == "" || a.allocated != 0 {
			t.Fatalf("unsafe command queue %#x", v)
		}
	}
	d, a := startTest(t)
	a.link = true
	if d.OpenQueues(true) == "" || d.used != 0 {
		t.Fatal("online loopback")
	}
	if d.Stop() != "" {
		t.Fatal("stop")
	}
}

func TestRejectedCommands(t *testing.T) {
	for _, op := range []uint16{makeKey, makeEQ, makeCQ, makeRQ, changeRQ, makeSQ, changeSQ, makeTIR, makeGroup, setRule, modifyVPort} {
		d, a := startTest(t)
		a.fail = op
		if d.OpenQueues(true) == "" || d.Last.Op != op || d.Last.Status != 3 || d.Last.Syndrome != 0x312345 || d.active {
			t.Fatalf("failed command %x", op)
		}
		a.fail = 0
		if d.Stop() != "" || len(a.pages) != 0 || d.used != 0 {
			t.Fatalf("unwind %x", op)
		}
	}
	for i := range 3 {
		d, a := startTest(t)
		a.timeout, a.delivery, a.wrongToken = i == 0, i == 1, i == 2
		if d.OpenQueues(true) == "" || !d.stalled {
			t.Fatal("bad completion")
		}
		calls := len(a.calls)
		if d.Stop() == "" || calls != len(a.calls) || d.simple(enable) == "" || calls != len(a.calls) {
			t.Fatal("overwrote DMA after timeout")
		}
	}
}
