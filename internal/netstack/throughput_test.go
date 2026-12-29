package netstack

import (
	"bytes"
	"strconv"
	"testing"
)

type streamPair struct{ send, recv int }

func tcpStreams(t testing.TB, streams int) (*Switch, *Stack, *Stack, []streamPair) {
	t.Helper()
	sw, _, hosts := lan(t, "client", "server")
	sw.Attach(make([]Frame, SwitchFrames))
	client, server := hosts[0], hosts[1]
	address(client, sw, 10)
	address(server, sw, 11)
	listener, err := server.Open(TCP)
	if err != 0 || server.Listen(listener, streams) != 0 {
		t.Fatal("listen")
	}

	pairs := make([]streamPair, streams)
	for i := range pairs {
		fd, err := client.Open(TCP)
		if err != 0 || client.Connect(fd, server.Local(listener)) != InProgress {
			t.Fatal("connect")
		}
		sw.Exchange()
		conn, err := server.Accept(listener)
		if err != 0 {
			t.Fatal("accept", err)
		}
		pairs[i] = streamPair{fd, conn}
	}
	return sw, client, server, pairs
}

// Both TCP endpoints, packet checksums and the virtual switch run here.
// The kernel, its network controller and QEMU are outside this measurement.
func BenchmarkTCPStream(b *testing.B) {
	for _, streams := range []int{1, 4} {
		b.Run(strconv.Itoa(streams), func(b *testing.B) {
			sw, client, server, pairs := tcpStreams(b, streams)
			data := make([]byte, 32<<10)
			for i := range data {
				data[i] = byte(i*17 + i/256)
			}
			got := make([]byte, len(data))
			b.SetBytes(int64(streams * len(data)))
			b.ReportAllocs()
			for b.Loop() {
				for _, p := range pairs {
					if n, err := client.Write(p.send, data, Endpoint{}); n != len(data) || err != 0 {
						b.Fatal("write", n, err)
					}
				}
				sw.Exchange()
				for _, p := range pairs {
					if n, _, err := server.Read(p.recv, got); n != len(data) || err != 0 || !bytes.Equal(got, data) {
						b.Fatal("read", n, err)
					}
				}
				sw.Exchange()
			}
		})
	}
}

// Lose a burst after the NIC has accepted the frames.
type burstLink struct {
	Link
	lose int
}

func (l *burstLink) Send(b []byte) bool {
	if l.lose != 0 {
		l.lose--
		return true
	}
	return l.Link.Send(b)
}

func TestTCPParallelLoss(t *testing.T) {
	const streams, holes = 4, 4
	sw, client, server, pairs := tcpStreams(t, streams)
	link := &burstLink{Link: sw}
	client.link = link
	data, got := make([]byte, 32<<10), make([]byte, 32<<10)
	for i := range data {
		data[i] = byte(i*7 + i/256)
	}
	// First open the congestion windows. Then drop the first four
	// segments of each stream. The receivers see the remaining data
	// out of order and send real duplicate and partial ACKs.
	for _, drop := range []int{0, holes} {
		for i, p := range pairs {
			data[0], link.lose = byte(i), drop
			if n, err := client.Write(p.send, data, Endpoint{}); n != len(data) || err != 0 || link.lose != 0 {
				t.Fatal("write", i, n, err, link.lose)
			}
		}
		sw.Exchange() // no timer ticks
		for i, p := range pairs {
			data[0] = byte(i)
			if n, _, err := server.Read(p.recv, got); n != len(data) || err != 0 || !bytes.Equal(data, got) {
				t.Fatalf("stream %d after %d losses: got %d bytes before timeout, error %d", i, drop, n, err)
			}
		}
		sw.Exchange()
	}
	if client.Retransmits != streams*holes || server.Retransmits != 0 {
		t.Fatal("unexpected retransmissions", client.Retransmits, server.Retransmits)
	}
}

// The larger ring can change hands only after the last byte is
// acknowledged, including when the sender closes with a hole in flight.
func TestTCPBulkBuffer(t *testing.T) {
	sw, client, server, pairs := tcpStreams(t, 2)
	var bulk BulkBuffer
	client.AttachBulk(&bulk)
	a, b := pairs[0], pairs[1]
	const small = 32 << 10
	data := make([]byte, len(bulk))
	other := make([]byte, len(data))
	for i := range data {
		data[i] = byte(i*5 + i/256)
		other[i] = ^data[i]
	}
	write := func(p streamPair, src []byte, want int) {
		t.Helper()
		if n, err := client.Write(p.send, src, Endpoint{}); n != want || err != 0 {
			t.Fatal("wrote", n, err, "want", want)
		}
	}
	read := func(p streamPair, want []byte) {
		t.Helper()
		got := make([]byte, len(want))
		if n, _, err := server.Read(p.recv, got); n != len(got) || err != 0 || !bytes.Equal(got, want) {
			t.Fatal("corrupt or incomplete read", n, err)
		}
	}
	// Open both congestion windows and leave the first ring near its end.
	for _, p := range pairs {
		write(p, data, small)
		sw.Exchange()
		read(p, data[:small])
		sw.Exchange()
	}
	write(a, data[:small-1024], small-1024)
	sw.Exchange()
	read(a, data[:small-1024])
	sw.Exchange()
	// Lose the first two segments. The bytes needed for retransmission
	// straddle the end of the small ring at the time of the move.
	client.link = &burstLink{Link: sw, lose: 2}
	write(a, data[:4096], 4096)
	write(a, data[4096:], len(data)-4096)
	client.Close(a.send)
	write(b, other, small)
	sw.Exchange()
	read(a, data)
	read(b, other[:small])
	sw.Exchange()
	if client.Retransmits != 2 {
		t.Fatal("retransmissions", client.Retransmits)
	}
	write(b, other, len(other))
	sw.Exchange()
	read(b, other)
	sw.Exchange()
	if len(client.sockets[b.send].tx) != small {
		t.Fatal("kept the large buffer after the last ACK")
	}
}
