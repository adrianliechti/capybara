package nfs

import (
	"testing"
	"time"
)

func openOp(owner string, access, deny uint32) []byte {
	b := encoder(words(opOpen, 0, access, deny, 0, 0))
	b.opaque([]byte(owner))
	return append(b, words(0, 4)...) // OPEN4_NOCREATE, CLAIM_FH
}

func stateWords(id stateID) []byte {
	return words(id.seq, id.boot, uint32(id.key>>32), uint32(id.key))
}

func lockOp(open stateID, owner string) []byte {
	b := encoder(words(opLock, 2, 0, 0, 100, 0, 100, 1, 0))
	b = append(b, stateWords(open)...)
	b = append(b, words(0, 0, 0)...)
	b.opaque([]byte(owner))
	return b
}

func TestOpenAndLockState(t *testing.T) {
	s := New()
	id := startSession(t, s, testPeer, 3)
	v := new(testDisk)
	var seq uint32
	invoke := func(want uint32, op []byte) stateID {
		t.Helper()
		seq++
		body := compoundCall(sequenceOp(id, seq, 0), putOp(s.handle(testFile)), op)
		d := reply(t, s.rpc(rpcCall(seq, body), testPeer, v.call), seq, want)
		d.take(4 + 44 + 8) // result count, SEQUENCE, PUTFH
		d.uint()
		if d.uint() != want || d.bad {
			t.Fatalf("operation %x", op)
		}
		if want != ok {
			return stateID{}
		}
		return d.stateID()
	}
	first := invoke(ok, openOp("first", 3, 2))
	invoke(shareDenied, openOp("second", 2, 0))
	invoke(locked, ioOp(opWrite, 0, 2, 0))
	second := invoke(ok, openOp("second", 1, 0))
	if first == second || len(s.opens) != 2 {
		t.Fatal("open owners")
	}
	invoke(openMode, lockOp(second, "writer"))
	lock := invoke(ok, lockOp(first, "writer"))
	conflict := encoder(words(opLockT, 1, 0, 150, 0, 16, 0, 0))
	conflict.opaque([]byte("reader"))
	invoke(denied, conflict)
	invoke(locksHeld, join(words(opClose, 0), stateWords(first)))
	invoke(locksHeld, join(words(opFreeStateID), stateWords(lock)))
	unlock := join(words(opLockU, 2, 0), stateWords(lock), words(0, 100, 0, 100))
	unlocked := invoke(ok, unlock)
	invoke(oldState, unlock)
	invoke(ok, join(words(opFreeStateID), stateWords(unlocked)))
	invoke(badState, join(words(opFreeStateID), stateWords(unlocked)))
	next := invoke(ok, join(words(opOpenDowngrade), stateWords(first), words(0, 1, 0)))
	invoke(oldState, join(words(opClose, 0), stateWords(first)))
	invoke(ok, join(words(opClose, 0), stateWords(next)))
	invoke(ok, join(words(opClose, 0), stateWords(second)))
	if len(s.opens) != 0 {
		t.Fatal("state survived close")
	}
	o := invoke(ok, openOp("again", 3, 0))
	invoke(ok, lockOp(o, "writer"))
	s.sessions[id].client.last = time.Now().Add(-2 * leaseSeconds * time.Second)
	s.compound(compoundCall(sequenceOp(id, seq+1, 0)), 0, testPeer, v.call)
	if len(s.sessions) != 0 || len(s.opens) != 0 {
		t.Fatal("state survived lease expiry")
	}
	id = startSession(t, s, testPeer, 4)
	seq = 0
	o = invoke(ok, openOp("after-expiry", 3, 0))
	invoke(ok, lockOp(o, "new-owner"))
}

func TestCompoundCurrentState(t *testing.T) {
	s := New()
	id := startSession(t, s, testPeer, 1)
	v := new(testDisk)
	send := func(seq, status uint32, ops ...[]byte) {
		t.Helper()
		body := compoundCall(append([][]byte{sequenceOp(id, seq, 0), putOp(s.handle(testFile))}, ops...)...)
		reply(t, s.rpc(rpcCall(seq, body), testPeer, v.call), seq, status)
	}
	write := encoder(words(opWrite, 1, 0, 0, 0, 0, 0, 2))
	write.opaque([]byte("note"))
	send(1, ok, openOp("current", 3, 0), words(opSaveFH), words(opPutRootFH), words(opRestoreFH), write)
	if string(v.data) != "note" || len(s.opens) != 1 {
		t.Fatal("current state lost across save and restore")
	}
	send(2, badState, write)
	send(3, badXDR, openOp("current", 3, 0), words(opClose, 0, 1))
	if len(s.opens) != 1 {
		t.Fatal("short CLOSE released the current state")
	}
	send(4, ok, openOp("current", 3, 0), words(opClose, 0, 1, 0, 0, 0))
	if len(s.opens) != 0 {
		t.Fatal("valid CLOSE retained state")
	}
}

func TestNegotiatedLimitsBeforeWrite(t *testing.T) {
	s := New()
	id := startSession(t, s, testPeer, 1)
	v := new(testDisk)
	sess := s.sessions[id]
	original := sess.fore
	write := ioOp(opWrite, 0, 2)
	write.opaque([]byte("data"))
	send := func(seq, want uint32) {
		t.Helper()
		body := compoundCall(sequenceOp(id, seq, 0), putOp(s.handle(testFile)), write)
		reply(t, s.rpc(rpcCall(seq, body), testPeer, v.call), seq, want)
	}
	sess.fore.operations = 2
	send(1, tooManyOps)
	sess.fore = original
	sess.fore.request = 96
	send(1, requestTooBig)
	sess.fore = original
	sess.fore.cached = 144
	send(1, cacheTooSmall)
	if v.writes != 0 {
		t.Fatal("modified disk without room for a cached result")
	}
	sess.fore = original
	send(2, ok)
	if v.writes != 1 {
		t.Fatal("valid retry on next slot sequence")
	}
}
