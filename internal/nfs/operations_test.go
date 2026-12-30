package nfs

import (
	"bytes"
	"syscall"
	"testing"
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
)

const (
	testRoot = 1<<fs.ShareShift | fs.ShareRoot
	testFile = testRoot + 1
)

// Simulate a kernel grant with one file. Count every write independently
// of the contents to detect requests executed twice after a lost reply.
type testDisk struct {
	data   []byte
	writes int
	ro     bool
}

func (v *testDisk) call(op uintptr, name string, off uint64, data []byte) (int, error) {
	id := uint32(op >> fs.HostInstanceShift)
	switch uint32(op) {
	case fs.HostStat, fs.HostReadDir:
		out := (*fs.HostEntry)(unsafe.Pointer(&data[0]))
		switch {
		case uint32(op) == fs.HostReadDir && off != 0:
			return 0, nil
		case id == fs.ShareRoot || id == testRoot && name == "" && uint32(op) == fs.HostStat:
			*out = fs.HostEntry{Instance: testRoot, Mode: fs.HostDir | 0755, Change: uint32(v.writes)}
		case id == testFile || id == testRoot && (name == "note" || uint32(op) == fs.HostReadDir):
			*out = fs.HostEntry{Instance: testFile, Mode: 0644, Size: uint64(len(v.data)), Change: uint32(v.writes)}
			copy(out.Name[:], "note")
		case id == testRoot:
			return 0, syscall.ENOENT
		default:
			return 0, syscall.ESTALE
		}
		if v.ro {
			out.Mode |= fs.HostReadOnly
		}
		return 1, nil
	case fs.HostWrite:
		if id != testFile || name != "" || off > maxIO || v.ro {
			panic("invalid write")
		}
		v.writes++
		if n := int(off) + len(data) - len(v.data); n > 0 {
			v.data = append(v.data, make([]byte, n)...)
		}
		return copy(v.data[off:], data), nil
	case fs.HostRead:
		if id != testFile || name != "" {
			panic("invalid read")
		}
		return copy(data, v.data[off:]), nil
	}
	panic("unexpected file operation")
}

func lookupOp(name string) []byte {
	op := encoder(words(opLookup))
	op.opaque([]byte(name))
	return op
}

func putOp(h []byte) []byte {
	op := encoder(words(opPutFH))
	op.opaque(h)
	return op
}

func ioOp(op uint32, off uint64, tail ...uint32) encoder {
	b := encoder(words(op, 0, 0, 0, 0))
	b.hyper(off)
	return append(b, words(tail...)...)
}

func TestWriteReplay(t *testing.T) {
	s := New()
	id := startSession(t, s, testPeer, 5)
	v := new(testDisk)
	write := ioOp(opWrite, 0, 2)
	write.opaque([]byte("hello"))
	request := func(seq uint32, op []byte) []byte {
		return compoundCall(sequenceOp(id, seq, 0), words(opPutRootFH), lookupOp("note"), op)
	}
	body := request(1, write)
	first := s.rpc(rpcCall(1, body), testPeer, v.call)
	reply(t, first, 1, ok)
	again := s.rpc(rpcCall(2, body), testPeer, v.call)
	reply(t, again, 2, ok)
	if !bytes.Equal(first[8:], again[8:]) || !bytes.HasSuffix(first, words(opWrite, 0, 5, 2, uint32(s.epoch>>32), uint32(s.epoch))) {
		t.Fatalf("first %x vs retry %x", first, again)
	}
	changed := ioOp(opWrite, 0, 2)
	changed.opaque([]byte("retry"))
	reply(t, s.rpc(rpcCall(3, request(1, changed)), testPeer, v.call), 3, falseRetry)
	// Every incomplete WRITE, including its alignment bytes, must fail
	// without reaching disk. Each call uses its own sequence number.
	for n := 4; n < len(changed); n++ {
		body := request(uint32(n-2), changed[:n])
		reply(t, s.rpc(rpcCall(4, body), testPeer, v.call), 4, badXDR)
	}
	v.ro = true
	reply(t, s.rpc(rpcCall(5, request(uint32(len(changed)-2), changed)), testPeer, v.call), 5, readOnly)
	if v.writes != 1 || string(v.data) != "hello" {
		t.Fatalf("%d writes, %q", v.writes, v.data)
	}
}

func TestReadAndSeek(t *testing.T) {
	s := New()
	id := startSession(t, s, testPeer, 5)
	v := &testDisk{data: []byte("hello")}
	var seq uint32
	call := func(st uint32, ops ...[]byte) decoder {
		t.Helper()
		seq++
		body := compoundCall(append([][]byte{sequenceOp(id, seq, 0)}, ops...)...)
		d := reply(t, s.rpc(rpcCall(seq, body), testPeer, v.call), seq, st)
		d.uint()
		if d.uint() != opSequence || d.uint() != ok || d.sessionID() != id || d.uint() != seq {
			t.Fatal("SEQUENCE")
		}
		d.take(16)
		return d
	}
	root := words(opPutRootFH)
	put := putOp(s.handle(testFile))
	d := call(ok, root, words(opGetFH), lookupOp("note"), words(opGetFH))
	for _, tc := range []struct{ op, file uint32 }{{opPutRootFH, testRoot}, {opLookup, testFile}} {
		if d.uint() != tc.op || d.uint() != ok || d.uint() != opGetFH || d.uint() != ok || !bytes.Equal(d.opaque(128), s.handle(tc.file)) {
			t.Fatal("wrong handle returned")
		}
	}
	if !d.done() {
		t.Fatal("trailing data")
	}
	h := s.handle(testFile)
	h[0] ^= 1
	call(stale, putOp(h))
	call(stale, putOp(s.handle(testFile+5)))
	call(badHandle, putOp(nil))
	call(noEnt, root, lookupOp("absent"))
	call(badName, root, lookupOp("../secret"))
	call(notSupported, put, words(opClone))
	d = call(ok, put, ioOp(opReadPlus, 1, 6))
	d.take(8)
	if d.uint() != opReadPlus || d.uint() != ok || !d.boolean() || d.uint() != 1 || d.uint() != 0 || d.hyper() != 1 || string(d.opaque(6)) != "ello" || !d.done() {
		t.Fatal("READ_PLUS data segment")
	}
	d = call(ok, put, ioOp(opReadPlus, 5, 6))
	d.take(16)
	if !d.boolean() || d.uint() != 0 || !d.done() {
		t.Fatal("READ_PLUS at end")
	}
	d = call(ok, put, ioOp(opRead, 1, 2))
	d.take(16)
	if d.boolean() || string(d.opaque(2)) != "el" || !d.done() {
		t.Fatal("short READ")
	}
	for what := range uint32(2) {
		d = call(ok, put, ioOp(opSeek, 2, what))
		d.take(16)
		if d.boolean() != (what == 1) || d.hyper() != uint64(2+3*what) || !d.done() {
			t.Fatal("SEEK", what)
		}
	}
	call(nxio, put, ioOp(opSeek, 6, 0))
	call(invalid, put, ioOp(opSeek, 1, 3))
	call(ok, put, ioOp(opIOAdvise, 0, 0, 3, 0))
	call(ok, put, words(opCommit, 0, 0, 5))
	call(isDir, root, ioOp(opRead, 0, 8))
}

func TestDirectoryCookies(t *testing.T) {
	s := New()
	id := startSession(t, s, testPeer, 1)
	v := new(testDisk)
	list := func(seq uint32, cookie, token uint64, want uint32) decoder {
		t.Helper()
		op := encoder(words(opReadDir))
		op.hyper(cookie)
		op.hyper(token)
		op = append(op, words(2048, 4096, 1, 1<<1|1<<4)...)
		body := compoundCall(sequenceOp(id, seq, 0), words(opPutRootFH), op)
		d := reply(t, s.rpc(rpcCall(seq, body), testPeer, v.call), seq, want)
		d.take(4 + 44 + 8)
		if d.uint() != opReadDir || d.uint() != want {
			t.Fatal("READDIR status")
		}
		return d
	}
	d := list(1, 0, 0, ok)
	verifier := d.hyper()
	if !d.boolean() || d.hyper() != 3 || string(d.opaque(255)) != "note" {
		t.Fatal("READDIR name")
	}
	mask, extra := d.bitmap()
	if mask != bits(1, 4) || extra || !bytes.Equal(d.opaque(128), words(1, 0, 0)) || d.boolean() || !d.boolean() || !d.done() {
		t.Fatal("READDIR attributes or EOF")
	}
	d = list(2, 3, verifier, ok)
	if d.hyper() != verifier || d.boolean() || !d.boolean() || !d.done() {
		t.Fatal("READDIR continuation")
	}
	list(3, 2, verifier, badCookie)
	list(4, 3, verifier+1, badCookie)
}
