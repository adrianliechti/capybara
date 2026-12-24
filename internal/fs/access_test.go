package fs

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

func TestNumberedIO(t *testing.T) {
	v, d := large(t, 12)
	want(t, v.MakeDirectory([]byte("tmp")), OK)
	want(t, v.Write([]byte("tmp/doc"), []byte("before"), false), OK)
	e, err := v.Stat([]byte("/tmp/doc"))
	want(t, err, OK)
	id := e.Number
	want(t, v.SetAttributes(id, 0600, 10), OK)
	want(t, v.Rename([]byte("tmp"), []byte("work")), OK)
	var path [MaxPath]byte
	p, err := v.Path(id, path[:])
	if string(p) != "/work/doc" || err != OK {
		t.Fatal(string(p), err)
	}
	want(t, v.Rewrite(id, 2, []byte("AB"), 9, 20), OK)
	content(t, v, "/work/doc", []byte("beABre\x00\x00\x00"))
	want(t, v.Rewrite(id, 9, []byte("tail"), 13, 21), OK)
	want(t, v.Rewrite(id, 0, nil, 12, 22), OK)
	want(t, mount(v, d), OK)
	if mode, ns := v.Attributes(id); mode != 0600 || ns != 22 {
		t.Fatal(mode, ns)
	}
	content(t, v, "/work/doc", []byte("beABre\x00\x00\x00tai"))
	want(t, v.Rewrite(id, 1<<63, nil, 10, 22), TooLarge)
	want(t, v.Rewrite(id, 2, []byte("a"), 2, 22), TooLarge)
	want(t, v.Rewrite(0, 0, nil, 0, 0), NotFound)
}

func TestRandomByteRanges(t *testing.T) {
	v, d := large(t, 10)
	w := []byte("test")
	want(t, v.Touch(w), OK)
	e, err := v.Stat(w)
	want(t, err, OK)
	r := rand.New(rand.NewPCG(17, 41))
	var ref []byte
	for i := range 120 {
		at, n := r.IntN(4*MaxSize), r.IntN(MaxSize+809)
		size := max(len(ref), at+n)
		if i%4 == 0 {
			size, at, n = at, 0, 0
		}
		patch := make([]byte, n)
		for j := range patch {
			patch[j] = byte(i + j)
		}
		want(t, v.Rewrite(e.Number, uint64(at), patch, uint64(size), uint64(i)), OK)
		next := make([]byte, size)
		copy(next, ref)
		copy(next[at:], patch)
		ref = next
		if i%11 == 0 {
			want(t, mount(v, d), OK)
		}
		want(t, v.Verify(w), OK)
		start := r.IntN(len(ref) + 1)
		out := make([]byte, len(ref)-start+11)
		read, err := v.ReadBytes(e.Number, uint64(start), out)
		if err != OK || !bytes.Equal(out[:read], ref[start:]) {
			t.Fatalf("step %d, read %d from %d: %s", i, read, start, err)
		}
	}
}

func TestPrivateNamesAndLinks(t *testing.T) {
	v, d := large(t, 12)
	name := []byte("report 2026.ä")
	want(t, v.Touch(name), BadName)
	v.UnixNames = true
	want(t, v.Symlink(name, []byte("../link"), 124), OK)
	e, err := v.Stat(name)
	want(t, err, OK)
	want(t, mount(v, d), OK)
	if !v.SymlinkAt(e.Number) || v.Damaged() {
		t.Fatal("private symlink lost on mount")
	}
	content(t, v, string(name), []byte("../link"))
	want(t, v.Symlink(name, []byte("target"), 1), Exists)
	want(t, v.Write([]byte("open"), []byte("test"), false), OK)
	e, err = v.Stat([]byte("open"))
	want(t, err, OK)
	want(t, v.UnlinkOpen([]byte("open"), []byte(".old")), OK)
	want(t, v.Rewrite(e.Number, 0, []byte("RE"), 4, 456), OK)
	want(t, mount(v, d), OK)
	if !v.Unlinked(e.Number) || v.Damaged() {
		t.Fatal("unlinked state lost on write or remount")
	}
	content(t, v, ".old", []byte("REst"))
}
