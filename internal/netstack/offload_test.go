package netstack

import (
	"bytes"
	"testing"
)

type gather struct {
	calls                 int
	accept                bool
	header, first, second []byte
}

func (g *gather) SendTCP(h, a, b []byte) bool {
	g.calls++
	g.header, g.first, g.second = bytes.Clone(h), bytes.Clone(a), bytes.Clone(b)
	return g.accept
}

func TestHardwareSend(t *testing.T) {
	for _, mode := range []string{"success", "busy", "multiple hosts", "expired"} {
		t.Run(mode, func(t *testing.T) {
			p, w := batchPeer(t)
			w.Connect(p.w)
			p.s.link = w
			g := &gather{accept: mode != "busy"}
			w.TCPOutput = g
			switch mode {
			case "multiple hosts":
				other, _ := host(21)
				if !w.Join(other) {
					t.Fatal("join")
				}
			case "expired":
				p.s.neighbors[0].expires = p.s.now
			}
			// The two pieces must refer to the live send ring across its wrap.
			c := &p.s.sockets[p.fd]
			c.txHead = len(c.tx) - 13
			data := bytes.Repeat([]byte{1, 2, 3, 4, 5}, 43)
			sent := p.s.Sent
			if n, err := p.s.Write(p.fd, data, Endpoint{}); n != len(data) || err != 0 {
				t.Fatalf("write %d %d", n, err)
			}
			if mode == "success" || mode == "busy" {
				h := g.header
				if g.calls != 1 || len(h) != 54 || MAC(h[:6]) != p.mac || u16(h[24:]) != 0 || u16(h[50:]) != 0 || int(u16(h[16:])) != len(data)+40 ||
					!bytes.Equal(g.first, data[:13]) || !bytes.Equal(g.second, data[13:]) {
					t.Fatal("bad gather")
				}
			} else if g.calls != 0 {
				t.Fatal("offload bypassed address resolution or switching")
			}
			switch mode {
			case "success":
				p.quiet()
			case "expired":
				p.w.take(t, etherARP)
				q := &p.s.pending[0]
				if q.hop != p.remote.IP || q.length != 54+len(data) || checksum(q.frame[34:q.length], pseudo(p.s.Address, p.remote.IP, TCP, q.length-34)) != 0 {
					t.Fatal("ARP pending segment needs software checksum")
				}
			default:
				if !bytes.Equal(p.take(ack | psh)[20:], data) {
					t.Fatal("fallback contents")
				}
			}
			if p.s.Sent != sent+1 {
				t.Fatal("counted more than one frame")
			}
			w.Connect(p.w)
			if w.TCPOutput != nil {
				t.Fatal("kept previous controller")
			}
		})
	}
}

func TestHardwareReceive(t *testing.T) {
	p, w := batchPeer(t)
	// A checksum indication can suppress only the TCP sum, only from
	// this physical controller. IP validation always remains in force.
	b := make([]byte, 55)
	copy(b, p.s.MAC[:])
	copy(b[6:], p.mac[:])
	put16(b[12:], etherIP)
	ip := b[14:]
	ip[0], ip[8], ip[9] = 0x45, 64, TCP
	put16(ip[2:], uint16(len(ip)))
	put32(ip[12:], uint32(p.remote.IP))
	put32(ip[16:], uint32(p.s.Address))
	put16(ip[10:], checksum(ip[:20], 0))
	tcp := ip[20:]
	put16(tcp, p.remote.Port)
	put16(tcp[2:], p.s.Local(p.fd).Port)
	put32(tcp[4:], p.seq)
	put32(tcp[8:], p.ack)
	tcp[12], tcp[13], tcp[20] = 0x50, ack|psh, 73
	put16(tcp[14:], p.window)
	put16(tcp[16:], checksum(tcp, pseudo(p.remote.IP, p.s.Address, TCP, len(tcp)))^1)
	w.Input(b)
	ip[10] ^= 1
	w.InputChecked(b, true)
	ip[10] ^= 1
	second, _ := host(21)
	if !w.Join(second) {
		t.Fatal("join")
	}
	w.InputChecked(b, true)
	w.Leave(second)
	if p.s.sockets[p.fd].used != 0 {
		t.Fatal("trusted a guest packet or invalid IPv4 header")
	}
	w.InputChecked(b, true)
	var data [1]byte
	if n, _, err := p.s.Read(p.fd, data[:]); n != 1 || err != 0 || data[0] != 73 {
		t.Fatal("did not accept the hardware checksum")
	}
}
