package netstack

import (
	"bytes"
	"testing"
)

func TestSocketPair(t *testing.T) {
	s, w := host(15)
	a, b, err := s.SocketPair(3, UnixStream)
	if err != 0 || s.localSocket(TCP, 3, 0) != nil || s.Events(a) != Writable || s.Events(b) != Writable {
		t.Fatal("pair creation", a, b, err)
	}
	if s.LoopbackPair(a) != -1 || s.LoopbackPair(b) != -1 {
		t.Fatal("Unix sockets entered TCP path")
	}
	if n, err := s.Write(a, []byte("ok"), Endpoint{}); n != 2 || err != 0 || s.Shutdown(a) != 0 {
		t.Fatal("short write or failed shutdown", n, err)
	}
	var buf [2]byte
	if n, _, err := s.Read(b, buf[:]); n != 2 || err != 0 || string(buf[:]) != "ok" {
		t.Fatal("failed to drain socket", n, err)
	}
	if n, _, err := s.Read(b, buf[:]); n != 0 || err != 0 || s.Events(b)&ReadClosed == 0 {
		t.Fatal("missing EOF", n, err)
	}
	if n, err := s.Write(b, buf[:], Endpoint{}); n != 2 || err != 0 {
		t.Fatal("peer closed both directions", n, err)
	}
	s.Close(b)
	if n, _, err := s.Read(a, buf[:]); n != 2 || err != 0 || len(w.frames) != 0 {
		t.Fatal("lost data on close or sent a frame", n, err)
	}
	s.Close(a)
	s.sockets = s.sockets[:1]
	s.top = 0
	if _, _, err := s.SocketPair(3, UnixStream); err == 0 || s.Valid(0) {
		t.Fatal("partial allocation leaked")
	}
}

func TestLoopbackTCP(t *testing.T) {
	s, w := host(15)
	openIn := func(scope uint32) int {
		i, err := s.OpenIn(TCP, scope)
		if err != 0 {
			t.Fatal(err)
		}
		return i
	}
	l, other, a := openIn(5), openIn(6), openIn(5)
	to := Endpoint{Loopback, 8000}
	if s.Bind(l, to) != 0 || s.Listen(l, 1) != 0 || s.Listens(to.Port) ||
		s.Connect(other, to) != Refused || s.Bind(a, to) != AddrInUse {
		t.Fatal("listener visible outside its scope or port reused")
	}
	s.Close(other)
	other = openIn(6)
	if s.Bind(other, to) != 0 || s.Listen(other, 2) != 0 || s.Connect(a, to) != 0 ||
		s.Events(l) != Readable || s.Events(other) != 0 || len(w.frames) != 0 {
		t.Fatal("crossed a loopback namespace")
	}
	if s.LoopbackPair(l) != -1 || s.LoopbackPair(a) != -1 {
		t.Fatal("pair ready before accept")
	}
	next := openIn(5)
	if s.Connect(next, to) != Refused {
		t.Fatal("exceeded backlog")
	}
	b, err := s.Accept(l)
	if err != 0 || s.Local(b) != to || s.Local(a).IP != Loopback {
		t.Fatal("bad local endpoints")
	}
	if s.LoopbackPair(a) != min(a, b) || s.LoopbackPair(b) != min(a, b) {
		t.Fatal("endpoints disagree on loopback pair")
	}
	if remote, err := s.Peer(b); err != 0 || remote != s.Local(a) {
		t.Fatal("bad peer")
	}
	buf := bytes.Repeat([]byte("abcd"), (len(s.sockets[b].rx)+7232)/4)
	n, err := s.Write(a, buf, Endpoint{})
	if err != 0 || n != len(s.sockets[b].rx) || s.Events(a)&Writable != 0 {
		t.Fatal("no backpressure")
	}
	if _, e := s.Write(a, buf, Endpoint{}); e != Again {
		t.Fatal("full buffer is writable")
	}
	got := make([]byte, len(buf))
	k, _, e := s.Read(b, got[:12000])
	if e != 0 || k != 12000 || s.Events(a)&Writable == 0 {
		t.Fatal("read did not wake writer")
	}
	if m, e := s.Write(a, buf[n:], Endpoint{}); m != len(buf)-n || e != 0 {
		t.Fatal("cannot write across wrap")
	}
	s.dropAddress()
	if s.Shutdown(a) != 0 || s.Events(b)&ReadClosed == 0 {
		t.Fatal("missing half close")
	}
	if s.LoopbackPair(a) != -1 || s.LoopbackPair(b) != -1 {
		t.Fatal("half-closed pair entered parallel transfer")
	}
	if m, _, e := s.Read(b, got[k:]); m != len(buf)-k || e != 0 || !bytes.Equal(got, buf) {
		t.Fatal("bad bytes")
	}
	if m, _, e := s.Read(b, got); m != 0 || e != 0 {
		t.Fatal("no EOF")
	}
	s.Write(b, []byte("ok"), Endpoint{})
	s.Close(b)
	if m, _, e := s.Read(a, got); string(got[:m]) != "ok" || e != 0 {
		t.Fatal("lost final reply")
	}
	s.Close(a)
	if s.Connect(next, to) != 0 {
		t.Fatal("listener lost with link")
	}
	s.Close(l)
	if s.Status(next) != ResetByPeer || len(w.frames) != 0 {
		t.Fatal("pending connection survived close or traffic hit wire")
	}
}

func TestLoopbackUDPWithoutLink(t *testing.T) {
	s := new(Stack)
	s.Attach(make([]Socket, MaxSockets))
	l, a, b := open(t, s, UDP), open(t, s, UDP), open(t, s, UDP)
	if s.Bind(l, Endpoint{IP: Loopback}) != 0 || s.Local(l).Port < 49152 || s.Connect(a, s.Local(l)) != 0 {
		t.Fatal("cannot bind or connect")
	}
	if s.Connect(l, s.Local(a)) != 0 {
		t.Fatal("reverse connect")
	}
	s.Write(b, []byte("ignore"), s.Local(l))
	for _, data := range [][]byte{nil, []byte("one"), bytes.Repeat([]byte("x"), 16384)} {
		if n, err := s.Write(a, data, Endpoint{}); n != len(data) || err != 0 {
			t.Fatal(n, err)
		}
		buf := make([]byte, len(data)+1)
		if n, from, err := s.Read(l, buf); err != 0 || from != s.Local(a) || !bytes.Equal(buf[:n], data) {
			t.Fatal("connected UDP received wrong datagram")
		}
	}
	if n, err := s.Write(b, []byte("x"), Endpoint{0x08080808, 53}); n != 0 || err != NetDown {
		t.Fatal("no interface", n, err)
	}
	if n, err := s.Write(l, []byte("x"), Endpoint{0x08080808, 53}); n != 0 || err != Unreachable {
		t.Fatal("loopback datagram escaped")
	}
}

func TestAbortiveClose(t *testing.T) {
	s, _ := host(15)
	l, _ := s.Open(TCP)
	c, _ := s.Open(TCP)
	if s.Bind(l, Endpoint{Loopback, 1234}) != 0 || s.Listen(l, 1) != 0 || s.Connect(c, s.Local(l)) != 0 {
		t.Fatal("connect")
	}
	d, err := s.Accept(l)
	if err != 0 {
		t.Fatal(err)
	}
	s.SetAbortive(d, true)
	s.Close(d)
	if _, _, err := s.Read(c, make([]byte, 1)); err != ResetByPeer || s.Events(c)&Error == 0 {
		t.Fatal("expected reset", err)
	}
}

func TestLocalUDPSize(t *testing.T) {
	s, _ := host(15)
	r, _ := s.Open(UDP)
	w, _ := s.Open(UDP)
	if err := s.Bind(r, Endpoint{Loopback, 1234}); err != 0 {
		t.Fatal(err)
	}
	data := make([]byte, 65536)
	if _, err := s.Write(w, data, s.Local(r)); err != TooLarge || s.Available(r) != 0 {
		t.Fatal("oversize datagram", err)
	}
	if n, err := s.Write(w, data[:65507], s.Local(r)); err != 0 || n != 65507 || s.Available(r) != n {
		t.Fatal("maximum UDP datagram", n, err)
	}
}

func TestForwardToLoopback(t *testing.T) {
	s, w := host(17)
	l, _ := s.OpenIn(TCP, 5)
	a, _ := s.OpenIn(TCP, 9)
	b, _ := s.OpenIn(TCP, 9)
	remote := Endpoint{Loopback, 5432}
	if s.Bind(l, remote) != 0 || s.Listen(l, 2) != 0 || s.Connect(a, remote) != Refused || s.ConnectLocalIn(b, 5432, 5) != 0 {
		t.Fatal("loopback scope")
	}
	if s.ConnectLocalIn(b, 5432, 6) != Invalid || s.ConnectLocalIn(l, 5432, 6) != Invalid || len(w.frames) != 0 {
		t.Fatal("moved an open socket")
	}
}
