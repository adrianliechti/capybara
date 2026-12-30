package mlx5

import (
	"bytes"
	"testing"
)

// Consume the WQEs advertised in the doorbell record, assemble their
// inline and mapped parts, and scatter to posted buffers in ring order.
func (a *adapter) Ring(off uint32, val uint64) {
	if off != 0x3800+a.uarBank {
		a.t.Fatalf("doorbell %#x", off)
	}
	a.uarBank ^= 256
	end := be.Uint32(a.block[txDB+4:])
	avail := uint16(end - a.posted)
	if avail == 0 || avail > 256 {
		a.t.Fatalf("unexpected burst %d", avail)
	}
	for range avail {
		i := a.posted
		slot := int(i % 256)
		w := a.block[txWQ+slot*64:]
		if be.Uint32(w) != (i&65535)<<8|10 || be.Uint32(w[4:]) != 19<<8|4 || (w[11] == 8) != (uint16(i+1) == uint16(end)) ||
			be.Uint16(w[28:]) != 18 || be.Uint32(w[52:]) != 0x531 {
			a.t.Fatalf("WQE %d", i)
		}
		tail := int(be.Uint32(w[48:]))
		addr := int(be.Uint64(w[56:]))
		if addr != (slot+256)*2048 || tail < 42 || tail > 1500 {
			a.t.Fatal("invalid packet range")
		}
		if uint16(i+1) == uint16(end) && val != be.Uint64(w) {
			a.t.Fatal("notification is not for the last entry")
		}
		if uint16(be.Uint32(a.block[rxDB:])-uint32(a.rx)) == 0 {
			a.t.Fatal("ran out of buffers")
		}
		r := a.block[rxWQ+slot*16:]
		dst := int(be.Uint64(r[8:]))
		if be.Uint32(r) != 2048 || be.Uint32(r[4:]) != 0x531 || dst != slot*2048 {
			a.t.Fatal("receive descriptor")
		}
		data := a.block[a.pas-dma:]
		copy(data[dst:], w[30:48])
		copy(data[dst+18:], data[addr:addr+tail])
		if a.corrupt {
			data[dst+18] ^= 1
		}
		c := a.block[rxCQ+slot*64:]
		if a.capable {
			a.checksums(w[20], data[dst:dst+18+tail], c)
		}
		be.PutUint32(c[44:], uint32(18+tail))
		be.PutUint16(c[60:], uint16(i))
		c[63] = 0x20 | byte(i/256&1)
		if w[11] == 8 {
			c = a.block[txCQ+int(a.completions%256)*64:]
			be.PutUint16(c[60:], uint16(i))
			c[63] = byte(a.completions / 256 & 1)
			a.completions++
		}
		a.posted++
		a.rx++
	}
}

func queuesTest(t *testing.T) (*Device, *adapter) {
	d, a := startTest(t)
	if why := d.OpenQueues(true); why != "" {
		t.Fatal(why)
	}
	return d, a
}

func TestRingWrap(t *testing.T) {
	d, a := queuesTest(t)
	if err := d.Check(256); err != "" {
		t.Fatal(err)
	}
	if a.posted != 66048 || d.retired != a.posted || d.received != a.posted || be.Uint32(a.block[rxDone:]) != d.received {
		t.Fatal("consumer position")
	}
	a.corrupt = true
	if d.Check(1) == "" {
		t.Fatal("ignored loopback corruption")
	}
	if d.Stop() != "" {
		t.Fatal("failed shutdown")
	}
}

func TestPacketOwnership(t *testing.T) {
	d, a := queuesTest(t)
	if d.Send(make([]byte, 13)) || d.Send(make([]byte, 1519)) || d.Receive() != nil {
		t.Fatal("invalid frame")
	}
	frame := bytes.Repeat([]byte{0xa9}, 1518)
	if !d.Send(frame) || a.posted != 0 {
		t.Fatal("batch")
	}
	d.Flush()
	d.Poll()
	b := d.Receive()
	if !bytes.Equal(b, frame) || cap(b) != len(b) || d.Receive() != nil {
		t.Fatal("receive ownership")
	}
	d.Return()
	d.Return()
	if d.received != 1 {
		t.Fatal("returned twice")
	}
	// A minimum-length header must not leak the previous payload.
	for range 255 {
		d.Send(frame)
	}
	if !d.Send(frame[:14]) {
		t.Fatal("full ring")
	}
	d.Flush()
	d.Poll()
	for range 255 {
		if !bytes.Equal(d.Receive(), frame) {
			t.Fatal("content")
		}
		d.Return()
	}
	if b := d.Receive(); len(b) != 60 || !bytes.Equal(b[:14], frame[:14]) || !bytes.Equal(b[14:], make([]byte, 46)) {
		t.Fatal("padding")
	}
	d.Return()
	if d.Stop() != "" || d.Send(frame) || d.Receive() != nil {
		t.Fatal("DMA after stop")
	}
}

func TestInvalidCompletions(t *testing.T) {
	d, a := queuesTest(t)
	frame := make([]byte, 128)
	d.Send(frame)
	d.Flush()
	be.PutUint32(a.block[rxCQ+44:], 0xffffffff)
	if d.Receive() != nil || d.Dropped != 1 || d.received != 1 {
		t.Fatal("untrusted byte length")
	}
	a.block[txCQ+63] = 0xd0
	d.Poll()
	if d.Error == "" || d.Send(frame) || d.retired != 0 {
		t.Fatal("transmit failure")
	}
	d, a = queuesTest(t)
	d.Send(frame)
	d.Flush()
	a.block[rxCQ+61]++
	if d.Receive() != nil || d.Error == "" || d.received != 0 {
		t.Fatal("stale receive index")
	}
}

func TestPageRequests(t *testing.T) {
	d, a := queuesTest(t)
	request := func(fn uint32, count int32) {
		i := d.lastEvent
		e := a.block[eqBase+int(i%128)*64:]
		e[1], e[63] = 11, byte(i/128&1)
		be.PutUint32(e[32:], fn)
		be.PutUint32(e[36:], uint32(count))
		d.Poll()
	}
	for range 70 {
		request(7, -23)
		if d.Pages != 493 || len(a.pages) != 493 {
			t.Fatal("firmware page release")
		}
		request(7, 23)
		if d.Pages != 516 || len(a.pages) != 516 || a.allocated != 3 {
			t.Fatal("firmware page reuse")
		}
	}
	if a.reg[0x3048] != 4<<24|140 {
		t.Fatal("event consumer")
	}
	request(8, 1)
	if d.Error == "" || d.Pages != 516 || d.Stop() != "" {
		t.Fatal("foreign page requester")
	}
	d, a = queuesTest(t)
	request(7, 32769)
	if d.Error == "" || a.allocated != 3 || d.Stop() != "" {
		t.Fatal("firmware loan limit")
	}
	d, a = queuesTest(t)
	a.badPage = true
	if d.Stop() == "" || d.Pages != 516 {
		t.Fatal("accepted unowned DMA address")
	}
}
