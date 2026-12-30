package nfs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"syscall"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/files"
)

var testPeer = netip.MustParseAddr("192.0.2.7")

func join(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func rpcCall(xid uint32, body []byte) []byte {
	// AUTH_SYS with an empty machine name and no auxiliary groups.
	return join(words(xid, 0, 2, 100003, 4, 1, 1, 20, 23, 0, 1000, 1000, 0, 0, 0), body)
}

func compoundCall(ops ...[]byte) []byte {
	return join(words(0, 2, uint32(len(ops))), join(ops...))
}

func reply(t *testing.T, raw []byte, xid, want uint32) decoder {
	t.Helper()
	header := words(0x80000000|uint32(len(raw)-4), xid, 1, 0, 0, 0, 0, want, 0)
	if !bytes.HasPrefix(raw, header) {
		t.Fatalf("expected RPC and COMPOUND header %x, received %x", header, raw[:min(96, len(raw))])
	}
	return decoder{b: raw[len(header):]}
}

func TestRPCHeaders(t *testing.T) {
	s := New()
	for _, tc := range []struct {
		name              string
		request, response []byte
	}{
		{"null", words(5, 0, 2, 100003, 4, 0, 0, 0, 0, 0), words(5, 1, 0, 0, 0, 0)},
		{"rpc version", words(5, 0, 3), words(5, 1, 1, 0, 2, 2)},
		{"program", words(5, 0, 2, 1, 4, 0, 0, 0, 0, 0), words(5, 1, 0, 0, 0, 1)},
		{"nfs version", words(5, 0, 2, 100003, 3, 0, 0, 0, 0, 0), words(5, 1, 0, 0, 0, 2, 4, 4)},
		{"no credential", words(5, 0, 2, 100003, 4, 1, 0, 0, 0, 0), words(5, 1, 1, 1, 1)},
		{"short credential", words(5, 0, 2, 100003, 4, 1, 1, 4, 42, 0, 0), words(5, 1, 1, 1, 1)},
		{"wrong minor", rpcCall(5, words(0, 1, 0)), words(5, 1, 0, 0, 0, 0, minorMismatch, 0, 0)},
		{"no session", rpcCall(5, compoundCall(words(opPutRootFH))), words(5, 1, 0, 0, 0, 0, notInSession, 0, 1, opPutRootFH, notInSession)},
		{"unknown op", rpcCall(5, compoundCall(words(777))), words(5, 1, 0, 0, 0, 0, illegal, 0, 1, opIllegal, illegal)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := s.rpc(tc.request, testPeer, nil)
			want := join(words(0x80000000|uint32(len(tc.response))), tc.response)
			if !bytes.Equal(got, want) {
				t.Fatalf("got %x, want %x", got, want)
			}
		})
	}
	if s.rpc(words(5, 1, 2), testPeer, nil) != nil {
		t.Fatal("replied to a reply")
	}
}

func TestRPCStreamShutdown(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- New().Serve(ctx, l, func(syscall.RawConn) files.FS { return nil }) }()
	c, err := net.DialTimeout("tcp4", l.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	for xid := uint32(42); xid < 44; xid++ {
		if _, err := c.Write(words(8, xid, 0, 0x80000020, 2, 100003, 4, 0, 0, 0, 0, 0)); err != nil {
			t.Fatal(err)
		}
		got, err := readRecord(c, make([]byte, 128))
		if err != nil || !bytes.Equal(got, words(xid, 1, 0, 0, 0, 0)) {
			t.Fatalf("NULL: %x %v", got, err)
		}
	}
	// The server must interrupt an incomplete record as well as Accept.
	c.Write(words(100))
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("listener did not stop")
	}
}

func startSession(t *testing.T, s *Server, peer netip.Addr, verifier uint64) sessionID {
	t.Helper()
	ex := encoder(words(opExchangeID))
	ex.hyper(verifier)
	ex.opaque([]byte("client"))
	ex = append(ex, words(0, 0, 0)...)
	d := reply(t, s.rpc(rpcCall(1, compoundCall(ex)), peer, nil), 1, ok)
	if d.uint() != 1 || d.uint() != opExchangeID || d.uint() != ok {
		t.Fatal("EXCHANGE_ID")
	}
	id, seq := d.hyper(), d.uint()
	if id == 0 || seq == 0 {
		t.Fatal("client identifier")
	}
	offer := channel{maxRecord * 2, maxRecord * 2, 4096, 200, 128}
	create := encoder(words(opCreateSession))
	create.hyper(id)
	create.uint(seq)
	create.uint(0)
	create.channel(offer)
	create.channel(offer)
	create = append(create, words(0, 1, 0)...)
	body := compoundCall(create)
	got := s.rpc(rpcCall(2, body), peer, nil)
	d = reply(t, got, 2, ok)
	if d.uint() != 1 || d.uint() != opCreateSession || d.uint() != ok {
		t.Fatal("CREATE_SESSION")
	}
	sid := d.sessionID()
	if d.uint() != seq || d.uint() != 0 {
		t.Fatal("session sequence or flags")
	}
	fore, back := d.channel(), d.channel()
	if !d.done() || fore.slots != maxSlots || fore.operations != maxOperations || back.slots != offer.slots || back.operations != offer.operations {
		t.Fatalf("negotiated channels: %+v %+v", fore, back)
	}
	if again := s.rpc(rpcCall(3, body), peer, nil); !bytes.Equal(got[8:], again[8:]) || binary.BigEndian.Uint32(again[4:]) != 3 {
		t.Fatal("lost CREATE_SESSION reply")
	}
	return sid
}

func sequenceOp(id sessionID, seq, slot uint32) []byte {
	return join(words(opSequence), id[:], words(seq, slot, maxSlots-1, 1))
}

func TestSessionLifetime(t *testing.T) {
	s := New()
	id := startSession(t, s, testPeer, 8)
	peer2 := netip.MustParseAddr("192.0.2.8")
	other := startSession(t, s, peer2, 8)
	if id == other || len(s.clients) != 2 || len(s.sessions) != 2 {
		t.Fatal("shared client state across peers")
	}
	call := func(p netip.Addr, st uint32, ops ...[]byte) {
		t.Helper()
		reply(t, s.rpc(rpcCall(4, compoundCall(ops...)), p, nil), 4, st)
	}
	call(peer2, badSession, sequenceOp(id, 1, 0))
	call(testPeer, badSession, join(words(opDestroySession), other[:]))
	call(testPeer, badSlot, sequenceOp(id, 1, maxSlots))
	call(testPeer, sequenceMisordered, sequenceOp(id, 2, 0))
	call(testPeer, ok, sequenceOp(id, 1, 0), words(opReclaimComplete, 0))
	call(testPeer, ok, sequenceOp(id, 1, 0), words(opReclaimComplete, 0))
	call(testPeer, completeAlready, sequenceOp(id, 1, 1), words(opReclaimComplete, 0))
	call(testPeer, sequencePosition, sequenceOp(id, 2, 0), sequenceOp(id, 1, 2))
	call(testPeer, ok, join(words(opBindConn), id[:], words(1, 0)))
	rebooted := startSession(t, s, testPeer, 9)
	call(testPeer, badSession, sequenceOp(id, 3, 0))
	call(testPeer, ok, sequenceOp(rebooted, 1, 0))
	call(peer2, ok, sequenceOp(other, 1, 0))
	s.sessions[rebooted].client.last = time.Now().Add(-(leaseSeconds + 1) * time.Second)
	call(testPeer, badSession, sequenceOp(rebooted, 2, 0))
	call(peer2, ok, join(words(opDestroySession), other[:]))
	call(peer2, badSession, sequenceOp(other, 2, 0))
}
