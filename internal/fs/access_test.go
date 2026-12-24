package fs

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

func TestSnapshotRevision(t *testing.T) {
	v, d := small(t)
	name := []byte("library")
	want(t, v.Write(name, []byte("first"), false), OK)
	rev := v.Revision()
	e, r := v.Stat(name)
	want(t, r, OK)
	var b [5]byte
	if n, r := v.ReadBytes(e.Number, 0, b[:]); n != len(b) || r != OK || v.Revision() != rev {
		t.Fatal("a read invalidated an unchanged snapshot")
	}
	changed := func(op string) {
		t.Helper()
		if rev == v.Revision() {
			t.Fatalf("snapshot valid after %s", op)
		}
		rev = v.Revision()
	}
	want(t, v.Rewrite(e.Number, 0, []byte("other"), 5, 1), OK)
	changed("same-size rewrite")
	want(t, v.Remove(name), OK)
	changed("unlink")
	want(t, v.Write(name, b[:], false), OK)
	changed("recreate")
	want(t, mount(v, d), OK)
	changed("remount")
}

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

func TestUnlinkOpenDirectory(t *testing.T) {
	v, d := small(t)
	v.UnixNames = true
	dir, hidden, file := []byte("dir"), []byte(".old"), []byte("dir/file")
	want(t, v.MakeDirectory(dir), OK)
	e, err := v.Stat(dir)
	want(t, err, OK)
	want(t, v.Touch(file), OK)
	want(t, v.UnlinkOpen(dir, hidden), NotEmpty)
	want(t, v.Remove(file), OK)
	want(t, v.UnlinkOpen(dir, hidden), OK)
	want(t, v.MakeDirectory(dir), OK)
	want(t, mount(v, d), OK)
	if !v.Unlinked(e.Number) || v.Damaged() {
		t.Fatal("lost removed directory marker")
	}
	if fresh, err := v.Stat(dir); err != OK || !fresh.Directory || fresh.Number == e.Number || v.Unlinked(fresh.Number) {
		t.Fatal("replacement directory", fresh, err)
	}
	want(t, v.Remove(hidden), OK)
	if _, ok := v.Entry(e.Number); ok {
		t.Fatal("kept discarded directory")
	}
}

// A volume prepared with cmd/disk has the original WFS2 entries. The
// guest may later rename a file or set its times without changing its data.
func TestPrivateMetadata(t *testing.T) {
	v, d := small(t)
	file, name := []byte("input"), bytes.Repeat([]byte("n"), UnixMaxName)
	data := noise(BlockSize*4+17, 17)
	want(t, v.Write(file, data, false), OK)
	want(t, v.Touch(name), BadName)
	v.UnixNames = true
	want(t, v.Touch(append(bytes.Clone(name), 'x')), BadName)
	want(t, v.Rename(file, name), OK)
	e, err := v.Stat(name)
	want(t, err, OK)
	want(t, v.SetMetadata(e.Number, 0640, 10, 20, 30), OK)
	want(t, mount(v, d), OK)
	if a, m, c := v.Times(e.Number); a != 10 || m != 20 || c != 30 || v.Damaged() {
		t.Fatalf("times %d %d %d", a, m, c)
	}
	content(t, v, string(name), data)
	want(t, v.Rename(name, file), OK)
	want(t, v.Rewrite(e.Number, 0, []byte("new"), uint64(len(data)), 40), OK)
	copy(data, "new")
	want(t, mount(v, d), OK)
	if a, m, c := v.Times(e.Number); a != 10 || m != 40 || c != 40 {
		t.Fatalf("rewrite changed times %d %d %d", a, m, c)
	}
	content(t, v, string(file), data)
	if mode, _ := v.Attributes(e.Number); mode != 0640 {
		t.Fatalf("mode %o", mode)
	}
}

// Exercise the new boundary between inline and continuation extents.
// A failed append must not expose the tail or lose an existing extent.
func TestPrivateExtentRecovery(t *testing.T) {
	name := bytes.Repeat([]byte("u"), UnixMaxName)
	for _, count := range []int{unixInline, unixInline + chained} {
		for cut := 0; ; cut++ {
			d := newFlaky(1)
			d.sectors = Sectors
			want(t, Format(d), OK)
			v := &Volume{UnixNames: true}
			want(t, mount(v, d), OK)
			var original []byte
			for i := range count {
				part := noise(BlockSize, uint64(i))
				want(t, v.Write(name, part, true), OK)
				want(t, v.Write([]byte("other"), part, true), OK)
				original = append(original, part...)
			}
			e, err := v.Stat(name)
			want(t, err, OK)
			want(t, v.SetMetadata(e.Number, 0640, 10, 20, 30), OK)
			d.budget = cut
			done := v.Rewrite(e.Number, e.Size, []byte("more"), e.Size+4, 50) == OK
			d.powerCycle(rand.New(rand.NewPCG(123, uint64(cut))))
			want(t, mount(v, d), OK)
			next := append(bytes.Clone(original), "more"...)
			got, err := read(v, string(name))
			want(t, err, OK)
			if v.Damaged() || !bytes.Equal(got, next) && (done || !bytes.Equal(got, original)) {
				t.Fatal("inconsistent contents", count, cut, done, len(got))
			}
			a, m, c := v.Times(e.Number)
			if a != 10 || len(got) == len(next) && (m != 50 || c != 50) || len(got) == len(original) && (m != 20 || c != 30) {
				t.Fatal("inconsistent timestamps", a, m, c)
			}
			want(t, v.Verify(name), OK)
			if done {
				break
			}
		}
	}
}

func TestPrivateSocketNode(t *testing.T) {
	v, d := large(t, 12)
	v.UnixNames = true
	name := []byte("server.sock")
	id, err := v.Socket(name, 0755, 3)
	want(t, err, OK)
	_, err = v.Socket(name, 0600, 4)
	want(t, err, Exists)
	want(t, v.SetAttributes(id, 0620, 5), OK)
	want(t, v.Rename(name, []byte("renamed.sock")), OK)
	want(t, mount(v, d), OK)
	if mode, _ := v.Attributes(id); mode != 0620 || !v.SocketAt(id) || v.SymlinkAt(id) {
		t.Fatal("lost node type or mode on remount", mode)
	}
	want(t, v.Remove([]byte("renamed.sock")), OK)
	want(t, v.Touch(name), OK)
	if v.SocketAt(id) {
		t.Fatal("slot retained the previous type")
	}
}
