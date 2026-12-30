package mlx5

import (
	"bytes"
	"testing"
)

// An independent checksum over an even or odd number of bytes.
func complement(b []byte, n uint32) uint16 {
	for i, v := range b {
		if i%2 == 0 {
			n += uint32(v) << 8
		} else {
			n += uint32(v)
		}
	}
	for n > 65535 {
		n = n>>16 + n&65535
	}
	return ^uint16(n)
}

func (a *adapter) checksums(flags byte, frame, cq []byte) {
	cq[28], cq[29] = 0, 0
	if len(frame) < 54 || frame[14] != 0x45 || frame[23] != 6 {
		return
	}
	ip := frame[14:]
	length := int(be.Uint16(ip[2:]))
	if length < 40 || length > len(ip) {
		return
	}
	tcp := ip[20:length]
	pseudo := uint32(^complement(ip[12:20], 6+uint32(len(tcp))))
	if flags != 0 {
		if flags != 0xc0 || be.Uint16(ip[10:]) != 0 || be.Uint16(tcp[16:]) != 0 {
			a.t.Fatal("offload flags or initial checksums")
		}
		be.PutUint16(ip[10:], complement(ip[:20], 0))
		be.PutUint16(tcp[16:], complement(tcp, pseudo))
	}
	cq[29] = 0x18
	if complement(ip[:20], 0) == 0 {
		cq[28] = 3
	}
	if complement(tcp, pseudo) == 0 || a.lie {
		cq[28] |= 4
	}
}

func capableTest(t *testing.T) (*Device, *adapter) {
	t.Helper()
	a := card(t)
	a.capable = true
	d := new(Device)
	if d.Start(a) != "" || !d.Checksums || d.OpenQueues(true) != "" {
		t.Fatal("checksum queues")
	}
	return d, a
}

func TestChecksumLoopback(t *testing.T) {
	d, a := capableTest(t)
	if why := d.CheckChecksum(); why != "" {
		t.Fatal(why)
	}
	if d.Verified != 1 || d.Offloaded != 1 || d.CheckedTCP() || !d.Drained() {
		t.Fatal("checksum counts or receive lifetime")
	}
	a.lie = true
	if d.CheckChecksum() == "" {
		t.Fatal("accepted incorrect receive status")
	}
	a = card(t)
	a.capable, a.noCS = true, true
	d = new(Device)
	if d.Start(a) != "" || d.Checksums || d.OpenQueues(true) != "" || d.CheckChecksum() == "" {
		t.Fatal("missing offload capabilities")
	}
}

func TestCompletionBatches(t *testing.T) {
	d, a := queuesTest(t)
	frame := make([]byte, 60)
	for _, burst := range []int{1, 32, 7, 216} {
		for range burst {
			if !d.Send(frame) {
				t.Fatal("queue filled too early")
			}
		}
		d.Flush()
	}
	if d.Pending() != 0 || d.retired != 0 || a.completions != 4 {
		t.Fatal("batch counters")
	}
	// The fourth indication must name the last frame in the burst.
	be.PutUint16(a.block[txCQ+3*64+60:], 254)
	d.Reap()
	if d.Error == "" || d.retired != 40 || be.Uint32(a.block[txDone:]) != 3 {
		t.Fatal("reclaimed the wrong batch")
	}
}

func TestStream(t *testing.T) {
	d, a := queuesTest(t)
	if why := d.Stream(); why != "" {
		t.Fatal(why)
	}
	if !d.Drained() || d.received != StreamFrames || a.completions != StreamFrames/64 {
		t.Fatal("stream counts")
	}
	a.corrupt = true
	if d.Stream() == "" {
		t.Fatal("accepted corrupted data")
	}
}

func TestComparisonTails(t *testing.T) {
	src := bytes.Repeat([]byte{4, 5, 6, 7}, 50)
	dst := bytes.Clone(src)
	for size := range 96 {
		for offset := range 8 {
			b := dst[offset : offset+size]
			copy(b, src)
			if !Equal(src[:size], b) || Equal(src[:size+1], b) {
				t.Fatal("length or alignment")
			}
			for i := range b {
				b[i] ^= 1
				if Equal(src[:size], b) {
					t.Fatalf("size %d: byte %d", size, i)
				}
				b[i] ^= 1
			}
		}
	}
}

func TestLoopbackQueueOwnership(t *testing.T) {
	d, a := capableTest(t)
	mac := func(i int) [6]byte { return [6]byte{2, 22, 33, 44, 55, byte(i)} }
	if d.AddLoopback(nil, mac(0), mac(1)) == "" || d.AddLoopback(new(Queue), mac(1), mac(1)) == "" {
		t.Fatal("invalid filter")
	}
	var extra [MaxQueues - 1]Queue
	for i := range extra {
		q := &extra[i]
		if why := d.AddLoopback(q, mac(2*i), mac(2*i+1)); why != "" {
			t.Fatal(why)
		}
		if q.uar != uint32(4+i) || q.phys == d.phys || !q.Checksums || !q.Drained() || be.Uint32(q.dma[rxDB:]) != slots {
			t.Fatal("shared or uninitialized queue")
		}
		if d.AddLoopback(q, mac(10), mac(11)) == "" {
			t.Fatal("double initialization")
		}
		for j := range i {
			if extra[j].phys == q.phys || extra[j].uar == q.uar {
				t.Fatal("shared queue memory")
			}
		}
	}
	if d.used != len(d.owned) || d.AddLoopback(new(Queue), mac(40), mac(41)) == "" {
		t.Fatal("object limit")
	}
	if d.Stop() != "" || len(a.pages) != 0 {
		t.Fatal("failed shutdown")
	}
	for i := range extra {
		if extra[i].Send(make([]byte, 80)) || extra[i].Receive() != nil || extra[i].Transmitted() {
			t.Fatal("access after shutdown")
		}
	}
}

func TestTCPDescriptorChecks(t *testing.T) {
	d, a := capableTest(t)
	header := make([]byte, 54)
	header[12], header[14], header[23], header[46] = 8, 0x45, 6, 0x50
	be.PutUint16(header[16:], 40)
	for _, i := range []int{12, 14, 16, 20, 23, 24, 46, 50} {
		header[i] ^= 0x10
		if d.SendTCP(header, nil, nil) || d.Pending() != 0 {
			t.Fatalf("accepted header change at %d", i)
		}
		header[i] ^= 0x10
	}
	for _, bad := range []int{0, 28, 29, 63, -1} {
		if !d.SendTCP(header, nil, nil) {
			t.Fatal("valid ACK")
		}
		d.Flush()
		d.Reap()
		c := a.block[rxCQ+int(d.received%slots)*64:]
		switch bad {
		case 0:
			c[0] |= 1 // tunnel
		case 28:
			c[28] &^= 4
		case 29:
			c[29] = 0x28 // non-TCP
		case 63:
			c[29] |= 0x80 // IP options
		}
		if len(d.Receive()) != 60 || d.CheckedTCP() != (bad < 0) {
			t.Fatalf("trusted completion %d", bad)
		}
		d.Return()
		if d.CheckedTCP() {
			t.Fatal("stale status")
		}
	}
}
