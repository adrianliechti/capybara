package netstack

import "testing"

func batchPeer(t *testing.T) (*peer, *Switch) {
	t.Helper()
	p := dial(t)
	p.establish()
	w := new(Switch)
	if !w.Join(p.s) {
		t.Fatal("join")
	}
	return p, w
}

func (p *peer) fullSegment() {
	p.send(ack|psh, make([]byte, MTU-40))
	p.seq += MTU - 40
}

func (p *peer) expectACK() []byte {
	p.t.Helper()
	b := p.take(ack)
	if got := u32(b[8:]); got != p.seq {
		p.t.Fatalf("ACK %d, want %d", got, p.seq)
	}
	return b
}

func (p *peer) quiet() {
	p.t.Helper()
	if len(p.w.frames) != 0 {
		p.t.Fatalf("unexpected frames: %d", len(p.w.frames))
	}
}

func TestTCPBatch(t *testing.T) {
	p, w := batchPeer(t)
	p.fullSegment()
	p.expectACK() // outside a batch
	for _, n := range []int{1, 2, 3, 8, 15} {
		w.BeginInput()
		for i := range n {
			p.fullSegment()
			if i%2 != 0 {
				p.expectACK()
			}
			p.quiet()
		}
		w.EndInput()
		if n%2 != 0 {
			p.expectACK()
		}
		p.quiet()
	}
}

func TestTCPBatchGap(t *testing.T) {
	p, w := batchPeer(t)
	p.s.sockets[p.fd].sack = true
	w.BeginInput()
	p.fullSegment() // first ACK crosses the sequence number wrap
	p.quiet()
	p.seq += 8
	p.send(ack, []byte("ij"))
	p.seq -= 8
	if len(p.expectACK()) != 20 || len(p.expectACK()) != 32 {
		t.Fatal("expected cumulative ACK followed by SACK for the gap")
	}
	p.send(ack, []byte("abcdefgh"))
	p.seq += 10
	p.expectACK()
	p.fullSegment()
	p.seq -= MTU - 40
	p.fullSegment() // duplicate
	p.expectACK()
	p.expectACK()
	w.EndInput()
	p.quiet()
}

func TestTCPBatchImmediate(t *testing.T) {
	p, w := batchPeer(t)
	c := &p.s.sockets[p.fd]
	w.BeginInput()
	c.delay = minDelay
	p.fullSegment()
	p.expectACK() // pacing
	c.delay = 0
	p.send(ack, []byte{1})
	p.seq++
	p.expectACK()
	p.fullSegment()
	p.quiet()
	if n, err := p.s.Write(p.fd, []byte{2}, Endpoint{}); n != 1 || err != 0 {
		t.Fatal(n, err)
	}
	if u32(p.take(ack | psh)[8:]) != p.seq {
		t.Fatal("missing piggybacked ACK")
	}
	p.ack++
	w.EndInput()
	p.quiet()

	w.BeginInput()
	c.used = len(c.rx) - 2*(MTU-40)
	p.fullSegment()
	p.expectACK() // little receive space
	c.used = 0
	p.send(ack|fin, make([]byte, MTU-40))
	p.seq += MTU - 40 + 1
	p.expectACK()
	w.EndInput()
	p.quiet()
}

func TestTCPBatchReset(t *testing.T) {
	for _, closeFD := range []bool{true, false} {
		p, w := batchPeer(t)
		w.BeginInput()
		p.fullSegment()
		p.quiet()
		p.send(rst, nil)
		if closeFD {
			p.s.Close(p.fd)
			if open(t, p.s, TCP) != p.fd {
				t.Fatal("expected to reuse the socket")
			}
		}
		w.EndInput()
		p.quiet()
	}
}
