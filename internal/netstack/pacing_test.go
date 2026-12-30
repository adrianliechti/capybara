package netstack

import (
	"bytes"
	"testing"
)

// Serialize Ethernet frames before adding propagation delay. Propagating
// frames no longer occupy the queue. All times here are in nanoseconds.
type pacedLink struct {
	nsPerByte, delay uint64
	batch            bool
	now, free        uint64
	drops            int
	wait             []pacedFrame
}

type pacedFrame struct {
	due  uint64
	data []byte
}

func (l *pacedLink) Send(data []byte) bool {
	nsPerByte := l.nsPerByte
	wire := max(60, len(data)) + 24 // minimum length, CRC, preamble and gap
	end := max(l.now, l.free) + uint64(wire)*nsPerByte
	if end-l.now > 64*(MTU+14+24)*nsPerByte {
		l.drops++
		return true // discarded after the NIC accepted it
	}
	l.free = end
	l.wait = append(l.wait, pacedFrame{end + l.delay, bytes.Clone(data)})
	return true
}

func (l *pacedLink) deliver(s *Stack) {
	if l.batch {
		s.lan.BeginInput()
		defer s.lan.EndInput()
	}
	for len(l.wait) > 0 && l.wait[0].due <= l.now {
		s.Input(l.wait[0].data)
		l.wait = l.wait[1:]
	}
}

// Data in both directions delays ACKs behind other traffic. A cluster
// of ACKs can look like the link suddenly has spare capacity. It must
// not cause another burst large enough to overflow a 64-frame queue.
func TestTCPWindowPacing(t *testing.T) {
	t.Run("100Mbit/duplex", func(t *testing.T) {
		checkPacing(t, pacedLink{nsPerByte: 80, delay: 20_000_000}, 8, true)
	})
	// Drivers group ACKs for all available frames. Cover both an
	// individual ring wrap and several concurrent windows.
	gigabit := pacedLink{nsPerByte: 8, delay: 5_000_000, batch: true}
	t.Run("1Gbit/four", func(t *testing.T) { checkPacing(t, gigabit, 4, false) })
	t.Run("1Gbit/sixteen", func(t *testing.T) { checkPacing(t, gigabit, 16, false) })
	t.Run("1Gbit/duplex", func(t *testing.T) { checkPacing(t, gigabit, 4, true) })
}

func checkPacing(t *testing.T, forward pacedLink, streams int, duplex bool) {
	a, _ := host(10)
	b, _ := host(11)
	if 2*streams > MaxSockets {
		b.Attach(make([]Socket, 2*streams))
	}
	reverse := forward
	var bulk BulkBuffer
	a.AttachBulk(&bulk)
	a.link, b.link = &forward, &reverse
	a.neighbors[0] = neighbor{b.Address, b.MAC, 60000}
	b.neighbors[0] = neighbor{a.Address, a.MAC, 60000}
	store := &testWindows{live: make(map[*byte]int)}
	for _, s := range []*Stack{a, b} {
		sw := &Switch{LocalTCPBudget: 128 << 10, Buffers: store}
		if !sw.Join(s) {
			t.Fatal("join")
		}
	}
	listener := open(t, b, TCP)
	if b.Listen(listener, streams) != 0 {
		t.Fatal("listen")
	}
	pairs := make([]streamPair, streams)
	for i := range pairs {
		fd := open(t, a, TCP)
		if a.Connect(fd, b.Local(listener)) != InProgress {
			t.Fatal("connect")
		}
		pairs[i].send = fd
	}
	written, read := make([]int, streams), make([]int, streams)
	data := make([]byte, 512<<10)
	for i := range data {
		data[i] = byte(i*7 + i/253)
	}
	dst := make([]byte, 64<<10)
	active, total := 0, 0
	for us := uint64(0); us < 5_000_000 && total < streams*len(data); us += 50 {
		forward.now, reverse.now = us*1000, us*1000
		a.lan.PollMicros(us)
		b.lan.PollMicros(us)
		forward.deliver(b)
		reverse.deliver(a)
		for active < streams {
			fd, err := b.Accept(listener)
			if err == Again {
				break
			}
			if err != 0 {
				t.Fatal("accept", err)
			}
			pairs[active].recv = fd
			active++
		}
		if active < streams {
			continue
		}
		for i, p := range pairs {
			src, sink, writeFD, readFD := a, b, p.send, p.recv
			if duplex && i%2 != 0 {
				src, sink, writeFD, readFD = b, a, p.recv, p.send
			}
			data[0] = byte(i)
			if at := written[i]; at < len(data) {
				n, e := src.Write(writeFD, data[at:min(len(data), at+len(dst))], Endpoint{})
				if e != 0 && e != Again {
					t.Fatal("write", i, e)
				}
				written[i] += n
			}
			n, _, e := sink.Read(readFD, dst)
			if e != 0 && e != Again || n > len(data)-read[i] || !bytes.Equal(dst[:n], data[read[i]:read[i]+n]) {
				t.Fatal("read", i, e)
			}
			read[i] += n
			total += n
		}
	}
	if total != streams*len(data) || forward.drops+reverse.drops != 0 || a.Retransmits+b.Retransmits != 0 {
		t.Fatalf("received %d bytes, dropped %d + %d frames, retransmitted %d + %d", total, forward.drops, reverse.drops, a.Retransmits, b.Retransmits)
	}
	a.Reset()
	b.Reset()
	if len(store.live) != 0 {
		t.Fatal("outstanding buffers", len(store.live))
	}
}

// A small request in the other direction must not permanently slow a
// bulk reply. Use growth below the per-sample cap in both cases.
func TestTCPWindowReturnPath(t *testing.T) {
	for _, tc := range []struct {
		age  uint64
		want int
	}{
		{sampleTime - 1, 11000},
		{sampleTime, 12000},
	} {
		w := Switch{sampleAt: 10000, micros: 10000 + sampleTime, bandwidth: 10000}
		w.inboundAt = w.micros - tc.age
		w.measureDelivery(14 * sampleTime)
		if w.bandwidth != tc.want {
			t.Errorf("last data %d us ago, estimated %d bytes/ms, want %d", tc.age, w.bandwidth, tc.want)
		}
	}
}
