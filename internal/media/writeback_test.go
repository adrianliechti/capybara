package media

import (
	"bytes"
	"slices"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

// Writes are visible to reads immediately. On power loss the drive loses
// everything after the last successful flush. Keep the old bytes so we can
// also reset the image for the next trial, even for overlapping writes.
type writebackDisk struct {
	*image
	undo   []savedWrite
	stable int
}

type savedWrite struct {
	at   uint64
	data []byte
}

func (d *writebackDisk) Write(at uint64, b []byte) bool {
	if d.failFlush != 0 && d.flushes >= d.failFlush {
		panic("write after failed flush")
	}
	if !block.Valid(d.Sectors(), at, len(b)) {
		panic("write outside image")
	}
	old := d.data[at*sector:][:len(b)]
	d.undo = append(d.undo, savedWrite{at, bytes.Clone(old)})
	return d.image.Write(at, b)
}

func (d *writebackDisk) Flush() bool {
	if !d.image.Flush() {
		return false
	}
	d.stable = len(d.undo)
	return true
}

func (d *writebackDisk) restore(n int) {
	for len(d.undo) > n {
		i := len(d.undo) - 1
		w := d.undo[i]
		copy(d.data[w.at*sector:], w.data)
		d.undo = d.undo[:i]
	}
}

// Fail each flush in turn. A successful edit must survive immediate power
// loss. After a failed flush, only a complete state may reopen for writes.
func TestWritebackLoss(t *testing.T) {
	for _, kind := range append([]string{"APFS"}, writable...) {
		t.Run(kind, func(t *testing.T) { testWritebackLoss(t, kind) })
	}
}

func testWritebackLoss(t *testing.T, kind string) {
	base := fixture(t, kind)
	v := mount(t, base, kind)
	part := v.Part()
	path, src, keep := []byte("target"), []byte("inbox/new"), []byte("keep")
	old := bytes.Repeat([]byte("before"), 1025)
	next := bytes.Repeat([]byte("after"), 1791)
	guard := bytes.Repeat([]byte("unrelated"), 911)
	if r := v.Create([]byte("inbox"), true, 0755, testTime); r != fs.OK {
		t.Fatal(r)
	}
	for _, f := range []struct{ name, data []byte }{{path, old}, {src, next}, {keep, guard}} {
		if n, r := v.HostIO(fs.HostCreate, f.name, 0, f.data, testTime); r != fs.OK || n != len(f.data) {
			t.Fatalf("initial %s: %d, %v", f.name, n, r)
		}
	}
	for _, edit := range []struct {
		name       string
		op, off    uint64
		data, want []byte
	}{
		{"append", fs.HostAppend, 0, next, slices.Concat(old, next)},
		{"truncate", fs.HostResize, 513, nil, old[:513]},
		{"replace", fs.HostReplace, 0, nil, next},
		{"unlink", fs.HostUnlink, 0, nil, nil},
	} {
		trial := func(t *testing.T, cut, last int) int {
			d := &writebackDisk{image: &image{data: base.data, failFlush: cut}}
			defer d.restore(0)
			*v = Volume{}
			if r := v.Mount(d, part, false); r != fs.OK || v.ReadOnly() || d.writes != 0 || d.flushes != 0 {
				t.Fatalf("before flush %d: unexpected mount state %v", cut, r)
			}
			var n int
			var r fs.Result
			if edit.op == fs.HostReplace {
				r = v.Rename(src, path, true, testTime+1)
			} else {
				n, r = v.HostIO(edit.op, path, edit.off, edit.data, testTime+1)
			}
			if cut == 0 {
				if r != fs.OK || n != len(edit.data) || d.flushes < 2 || d.stable != len(d.undo) {
					t.Fatalf("commit: %d, %v, %d flushes, %d pending writes", n, r, d.flushes, len(d.undo)-d.stable)
				}
			} else {
				if r != fs.IOError || n != 0 || !v.ReadOnly() || !v.Damaged() || d.flushes != cut {
					t.Fatalf("failed flush %d: %d, %v, read-only %t, damaged %t", cut, n, r, v.ReadOnly(), v.Damaged())
				}
				if _, r := v.HostIO(fs.HostUnlink, keep, 0, nil, 0); r != fs.ReadOnly || d.flushes != cut {
					t.Fatalf("edit after failed flush %d: %v", cut, r)
				}
			}

			// Losing the first flush leaves the old disk intact. After it
			// the dirty marker must survive until the clean marker is durable.
			// APFS publishes a new checkpoint only with the second flush.
			d.restore(d.stable)
			*v = Volume{}
			dirty := kind != "APFS" && cut > 1
			cold := &image{data: base.data}
			if r := v.Mount(cold, part, false); r != fs.OK || v.ReadOnly() != dirty {
				t.Fatalf("remount after flush %d: %v, read-only %t, want %t", cut, r, v.ReadOnly(), dirty)
			}
			check := func(name, want []byte) {
				t.Helper()
				b, r := v.Read(name)
				if want == nil && r != fs.NotFound || want != nil && (r != fs.OK || !bytes.Equal(b, want)) {
					t.Fatalf("flush %d: %s got %d bytes, %v, want %d bytes", cut, name, len(b), r, len(want))
				}
			}
			check(keep, guard)
			switch {
			case cut == 0 || dirty && cut == last:
				// Even if clearing the marker fails, the complete edit
				// must already be on disk before that last flush.
				check(path, edit.want)
				if edit.op == fs.HostReplace {
					check(src, nil)
				} else {
					check(src, next)
				}
			case cut <= 2:
				// No edit may precede the first completed dirty barrier.
				check(path, old)
				check(src, next)
			}
			if cold.writes != 0 || cold.flushes != 0 {
				t.Fatalf("recovery after flush %d modified the disk", cut)
			}
			return d.flushes
		}
		t.Run(edit.name, func(t *testing.T) {
			flushes := trial(t, 0, 0)
			for cut := 1; cut <= flushes; cut++ {
				trial(t, cut, flushes)
			}
			t.Logf("checked %d failed flushes", flushes)
		})
	}
}
