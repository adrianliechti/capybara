package netstack

import (
	"bytes"
	"testing"
)

func sackPeer(t *testing.T) *peer {
	p := dial(t)
	p.sendOptions(syn|ack, nil, []byte{1, 1, 4, 2})
	p.seq++
	p.take(ack)
	if p.s.TCPInfo(p.fd)[1]&(2<<8) == 0 {
		t.Fatal("SACK not negotiated")
	}
	return p
}

func sackBlocks(base uint32, parts ...span) []byte {
	if len(parts) == 0 {
		return nil
	}
	b := []byte{1, 1, 5, byte(2 + 8*len(parts))}
	for _, r := range parts {
		var a [8]byte
		put32(a[:], base+r.start)
		put32(a[4:], base+r.end)
		b = append(b, a[:]...)
	}
	return b
}

func TestTCPSACKOffer(t *testing.T) {
	for _, scaled := range []bool{false, true} {
		p := listen(t)
		want := []byte{1, 1, 4, 2}
		if scaled {
			want = append([]byte{1, 3, 3, windowShift}, want...)
		}
		// MSS, then SACK-permitted, NOP and window scale. A passive
		// opener must echo SACK even if the peer did not offer scaling.
		options := []byte{4, 2, 1, 1}
		if scaled {
			options = append(options, 1, 3, 3, 7)
		}
		p.sendOptions(syn, nil, options)
		if got := p.take(syn | ack)[24:]; !bytes.Equal(got, want) {
			t.Fatalf("passive options %x, want %x", got, want)
		}
	}
	p := dial(t)
	p.establish()
	p.seq += 9
	p.send(ack|psh, []byte("out of order"))
	if len(p.take(ack)) != 20 || p.s.TCPInfo(p.fd)[1]&(2<<8) != 0 {
		t.Fatal("SACK without negotiation")
	}
}

// Both sides of sequence zero. More than four ranges, a merge and
// finally a cumulative ACK. No data belongs to the options themselves.
func TestTCPSACKRanges(t *testing.T) {
	p := sackPeer(t)
	base := p.seq
	data := []byte("abcdefghijk0123456789")
	send := func(start, end int, want ...span) {
		t.Helper()
		p.seq = base + uint32(start)
		p.send(ack|psh, data[start:end])
		b := p.take(ack)
		next := base
		if start == 0 {
			next += uint32(end)
		}
		if u32(b[8:]) != next || int(b[12]>>4)*4 != len(b) || !bytes.Equal(b[20:], sackBlocks(base, want...)) {
			t.Fatalf("unexpected ACK at %d: %x", start, b)
		}
	}
	a, b, c, d, e := span{4, 5}, span{8, 9}, span{12, 13}, span{16, 17}, span{20, 21}
	send(4, 5, a)
	send(8, 9, b, a)
	send(12, 13, c, a, b)
	send(16, 17, d, a, b, c)
	send(20, 21, e, a, b, c)
	send(8, 9, b, a, c, d)
	send(5, 12, span{4, 13}, d, e)
	send(0, len(data))
	got := make([]byte, len(data))
	if n, _, e := p.s.Read(p.fd, got); e != 0 || n != len(got) || !bytes.Equal(got, data) {
		t.Fatal("reassembly", n, e)
	}
}

func TestTCPSACKRecovery(t *testing.T) {
	for _, mode := range []string{"ack", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			p := sackPeer(t)
			c := &p.s.sockets[p.fd]
			m := c.mss
			c.cwnd = 14 * m
			data := make([]byte, c.cwnd)
			for i := range data {
				data[i] = byte(i + i/m)
			}
			if n, err := p.s.Write(p.fd, data, Endpoint{}); err != 0 || n != len(data) {
				t.Fatal(n, err)
			}
			for range 14 {
				p.take(ack | psh)
			}
			first := p.ack
			expect := func(index int) {
				t.Helper()
				b := p.take(ack | psh)
				if u32(b[4:]) != first+uint32(index*m) || !bytes.Equal(b[20:], data[index*m:(index+1)*m]) {
					t.Fatal("wrong repair", index)
				}
			}
			// Four consecutive missing segments. Each receiver report
			// covers one more MSS. A repeated report gives no new credit.
			for i := 1; i <= 10; i++ {
				opt := sackBlocks(first, span{uint32(4 * m), uint32((4 + i) * m)})
				p.sendOptions(ack, nil, opt)
				switch i {
				case 3:
					expect(0)
				case 4, 6, 8:
					expect(i/2 - 1)
				}
				if i >= 3 {
					p.sendOptions(ack, nil, opt)
				}
				if len(p.w.frames) != 0 || c.txLen != len(data) {
					t.Fatal("duplicate repair or premature release", i)
				}
			}
			if c.retransmits != 4 || c.cwnd != 7*m {
				t.Fatal("recovery window", c.cwnd, c.retransmits)
			}
			if mode == "timeout" {
				p.s.Poll(initialRTO)
				expect(0)
				if c.reported != 0 || c.repaired != 0 || c.cwnd != m {
					t.Fatal("retained report after timeout")
				}
			} else {
				for range 3 {
					p.ack += uint32(m)
					p.send(ack, nil)
					if len(p.w.frames) != 0 {
						t.Fatal("repeated an outstanding repair")
					}
				}
			}
			p.ack = first + uint32(len(data))
			p.send(ack, nil)
			if len(p.w.frames) != 0 || c.txLen != 0 || c.recovering != 0 {
				t.Fatal("incomplete recovery")
			}
		})
	}
}

func TestTCPSACKOptions(t *testing.T) {
	p := sackPeer(t)
	c := &p.s.sockets[p.fd]
	c.recovering = 100
	for _, b := range [][]byte{
		{1, 0}, {5, 0}, {5, 9}, {5, 12, 0, 1}, {5, 3, 0},
		sackBlocks(c.seq, span{20, 20}, span{0, 44}, span{7, 101}),
		sackBlocks(c.seq, span{^uint32(3), 4}, span{25, 12}),
	} {
		if got := c.firstSACK(b); got != (span{}) {
			t.Fatal("unexpected range", got)
		}
	}
	if got := c.firstSACK(sackBlocks(c.seq, span{70, 100}, span{6, 13}, span{27, 31})); got != (span{6, 13}) {
		t.Fatal("missed leading gap", got)
	}
}
