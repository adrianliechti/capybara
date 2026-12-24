package netstack

import (
	"bytes"
	"testing"
)

func TestUnixListeners(t *testing.T) {
	s, w := host(15)
	unix := func(scope uint32, kind byte) int {
		i, err := s.OpenUnix(scope, kind)
		if err != 0 {
			t.Fatal(err)
		}
		return i
	}
	a, b := unix(1, UnixStream), unix(1, UnixStream)
	if s.Listen(a, 1) != 0 || s.Listen(b, 1) != 0 || s.localSocket(TCP, 1, 0) != nil {
		t.Fatal("Unix listener exposed as an IP socket")
	}
	for _, i := range []int{unix(2, UnixStream), unix(1, UnixPacket), unix(1, UnixGram)} {
		if _, err := s.ConnectUnix(i, a); err != Refused {
			t.Fatal("crossed scope or socket type", err)
		}
		s.Close(i)
	}
	c := unix(1, UnixStream)
	d, err := s.ConnectUnix(c, a)
	if err != 0 || s.UnixPeer(c) != d || s.UnixPeer(d) != c || s.Events(a) != Readable || s.Events(b) != 0 {
		t.Fatal("listener readiness", err)
	}
	e := unix(1, UnixStream)
	if _, err := s.ConnectUnix(e, a); err != Again {
		t.Fatal("backlog", err)
	}
	if n, err := s.Write(c, []byte("queued"), Endpoint{}); n != 6 || err != 0 {
		t.Fatal(n, err)
	}
	if id, err := s.Accept(a); err != 0 || id != d || s.Available(id) != 6 {
		t.Fatal("accept", id, err)
	}
	pending, err := s.ConnectUnix(e, a)
	if err != 0 {
		t.Fatal(err)
	}
	s.Close(a)
	if s.Valid(pending) || s.UnixPeer(e) >= 0 || s.Status(e) != ResetByPeer || s.Status(c) != 0 || s.Available(d) != 6 {
		t.Fatal("close must reset only the pending connection")
	}
	if len(w.frames) != 0 {
		t.Fatal("traffic left the machine")
	}
}

func TestUnixMessages(t *testing.T) {
	s, _ := host(15)
	for _, kind := range []byte{UnixPacket, UnixGram} {
		a, b, err := s.SocketPair(1, kind)
		if err != 0 || s.Stream(a) || s.Stream(b) {
			t.Fatal(kind, err)
		}
		for _, data := range []string{"hello", "", "world"} {
			if n, err := s.Write(a, []byte(data), Endpoint{}); n != len(data) || err != 0 {
				t.Fatal(kind, n, err)
			}
		}
		var buf [3]byte
		if n, _, err := s.Receive(b, buf[:], true, true); err != 0 || n != 5 || string(buf[:]) != "hel" || s.Available(b) != 5 {
			t.Fatal("peek", kind, n, err)
		}
		if n, _, err := s.Read(b, buf[:]); err != 0 || n != 3 || string(buf[:]) != "hel" {
			t.Fatal("truncation", kind, n, err)
		}
		if n, _, err := s.Read(b, nil); err != 0 || n != 0 || s.Available(b) != 5 {
			t.Fatal("empty record", kind, n, err)
		}
		if n, _, err := s.Read(b, buf[:]); err != 0 || n != 3 || string(buf[:]) != "wor" {
			t.Fatal("last record", kind, n, err)
		}
		if _, err := s.Write(a, make([]byte, 65536), Endpoint{}); err != TooLarge {
			t.Fatal("length overflow", kind, err)
		}
		s.Close(b)
		s.Close(a)
	}
}

func TestUnixgramSender(t *testing.T) {
	s, _ := host(15)
	from, _ := s.OpenUnix(1, UnixGram)
	to, _ := s.OpenUnix(1, UnixGram)
	other, _ := s.OpenUnix(2, UnixGram)
	data, addr := []byte("data"), []byte{1, 0, 0, 'n', 0, 'm'}
	if _, err := s.SendUnixgram(from, other, addr, data); err != Refused {
		t.Fatal("crossed scopes", err)
	}
	if _, err := s.ConnectUnix(from, to); err != 0 {
		t.Fatal(err)
	}
	if n, err := s.SendUnixgram(from, -1, addr, data); err != 0 || n != len(data) || s.Available(to) != len(data) {
		t.Fatal("send", n, err)
	}
	s.Close(from)
	// Reuse the sender's slot before the message has been consumed.
	client, _ := s.OpenUnix(1, UnixGram)
	var name, buf [12]byte
	for _, peek := range []bool{true, false} {
		n, size, err := s.ReceiveUnixgram(to, buf[:], name[:], peek, false)
		if err != 0 || !bytes.Equal(buf[:n], data) || !bytes.Equal(name[:size], addr) {
			t.Fatal(peek, n, size, err)
		}
	}
	if _, err := s.ConnectUnix(client, to); err != 0 {
		t.Fatal(err)
	}
	s.Close(to)
	next, _ := s.OpenUnix(1, UnixGram)
	if _, err := s.SendUnixgram(client, -1, nil, data); err != Refused || s.Available(next) != 0 {
		t.Fatal("sent to a reused address", err)
	}
}
