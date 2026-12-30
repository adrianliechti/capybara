package media

import (
	"bytes"
	"os"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

// Cut power at a specific sector or cache flush. No request issued after
// the failure can succeed, even a read. Save just the touched sectors so
// each trial starts with exactly the same medium.
type powerCut struct {
	*image
	steps, cut, tear int
	before           map[uint64][sector]byte
}

func (d *powerCut) Read(at uint64, b []byte) bool {
	return d.steps < d.cut && d.image.Read(at, b)
}

func (d *powerCut) Write(at uint64, b []byte) bool {
	if !block.Valid(d.Sectors(), at, len(b)) || d.ro {
		panic("out of bounds or read-only write")
	}
	for len(b) > 0 {
		if d.steps >= d.cut {
			return false
		}
		dst := d.data[at*sector:][:sector]
		if _, saved := d.before[at]; !saved {
			d.before[at] = [sector]byte(dst)
		}
		d.steps++
		if d.steps == d.cut {
			copy(dst, b[:d.tear])
			return false
		}
		copy(dst, b[:sector])
		at++
		b = b[sector:]
	}
	return true
}

func (d *powerCut) Flush() bool {
	d.steps++
	return d.steps < d.cut
}

func (d *powerCut) restore() {
	for i, b := range d.before {
		copy(d.data[i*sector:], b[:])
	}
	clear(d.before)
	d.steps = 0
}

func TestEveryCommitBoundary(t *testing.T) {
	for _, kind := range append([]string{"APFS"}, writable...) {
		t.Run(kind, func(t *testing.T) {
			orig := fixture(t, kind)
			path := []byte("critical")
			old := bytes.Repeat([]byte("previous"), 143)
			next := bytes.Repeat([]byte("replacement"), 817)
			v := mount(t, orig, kind)
			if _, r := v.HostIO(fs.HostPut, path, 0, old, testTime); r != fs.OK {
				t.Fatal(r)
			}
			d := &powerCut{image: orig, before: map[uint64][sector]byte{}, cut: 1 << 30}
			part := block.Part{System: kind, Sectors: d.Sectors()}
			attempt := func() fs.Result {
				*v = Volume{}
				if r := v.Mount(d, part, false); r != fs.OK || v.ReadOnly() {
					t.Fatalf("precondition: %v", r)
				}
				_, r := v.HostIO(fs.HostPut, path, 0, next, testTime+1)
				return r
			}
			if r := attempt(); r != fs.OK {
				t.Fatal(r)
			}
			steps := d.steps
			if steps < 5 {
				t.Fatalf("only %d commit steps", steps)
			}
			d.restore()
			for _, tear := range []int{0, 137, sector - 2} {
				for cut := 1; cut <= steps; cut++ {
					d.cut, d.tear = cut, tear
					if r := attempt(); r != fs.IOError || !v.Damaged() || !v.ReadOnly() {
						t.Fatalf("cut %d/%d at byte %d returned %v, read-only %v", cut, steps, tear, r, v.ReadOnly())
					}
					if _, r := v.HostIO(fs.HostUnlink, path, 0, nil, 0); r != fs.ReadOnly {
						t.Fatal("second edit on failed device", r)
					}
					// A native journal would be needed to roll back an interrupted
					// edit. Only a fully old or fully new file may mount writable.
					*v = Volume{}
					r := v.Mount(orig, part, false)
					if kind == "APFS" && (r != fs.OK || v.ReadOnly()) {
						t.Fatalf("cut %d/%d at byte %d: lost checkpoint %v read-only %t", cut, steps, tear, r, v.ReadOnly())
					}
					if r == fs.OK && !v.ReadOnly() {
						b, r := v.Read(path)
						if r != fs.OK || !bytes.Equal(b, old) && !bytes.Equal(b, next) {
							t.Fatalf("cut %d/%d at byte %d: partial file on writable remount (%v)", cut, steps, tear, r)
						}
					}
					d.restore()
				}
			}
			t.Logf("checked %d power cuts", steps*3)
		})
	}
}

func TestFailedPlanDoesNotWrite(t *testing.T) {
	for _, kind := range append([]string{"APFS"}, writable...) {
		t.Run(kind, func(t *testing.T) {
			d := fixture(t, kind)
			v := mount(t, d, kind)
			p := []byte("important")
			if _, r := v.HostIO(fs.HostPut, p, 0, []byte("keep"), testTime); r != fs.OK {
				t.Fatal(r)
			}
			before := d.writes
			for _, name := range []string{"../file", "x/../file", "/abs", "a//b", "x/\x00", "a/", "bad\xff", string(bytes.Repeat([]byte{'n'}, fs.HostName+1))} {
				if _, r := v.HostIO(fs.HostCreate, []byte(name), 0, []byte("bad"), 0); r == fs.OK {
					t.Fatalf("accepted %q", name)
				}
			}
			if _, r := v.HostIO(fs.HostWrite, p, ^uint64(0)-2, []byte("wrapping"), 0); r != fs.TooLarge {
				t.Fatal("wrapped write", r)
			}
			if _, r := v.HostIO(fs.HostPut, p, 0, make([]byte, 2<<20), 0); r != fs.TooLarge {
				t.Fatal("cache exhaustion", r)
			}
			if d.writes != before {
				t.Fatal("failed operation reached the disk")
			}
			v = mount(t, d, kind)
			if b, r := v.Read(p); r != fs.OK || string(b) != "keep" || v.ReadOnly() {
				t.Fatal("lost original data", r)
			}
		})
	}
}

func TestMediaFullAndReuse(t *testing.T) {
	if testing.Short() {
		t.Skip("fills the test images")
	}
	for _, kind := range append([]string{"APFS"}, writable...) {
		t.Run(kind, func(t *testing.T) {
			d := fixture(t, kind)
			v := mount(t, d, kind)
			p := []byte("fill")
			chunk := bytes.Repeat([]byte{0xab}, 256<<10)
			if _, r := v.HostIO(fs.HostCreate, p, 0, nil, 0); r != fs.OK {
				t.Fatal(r)
			}
			size := uint64(0)
			for {
				before := d.writes
				n, r := v.HostIO(fs.HostAppend, p, 0, chunk, testTime)
				if r == fs.NoSpace {
					if n != 0 || d.writes != before {
						t.Fatal("partial append on full disk")
					}
					break
				}
				if r != fs.OK || n != len(chunk) || size > uint64(len(d.data)) {
					t.Fatalf("append at %d: %d, %v", size, n, r)
				}
				size += uint64(n)
			}
			v = mount(t, d, kind)
			_, free, r := v.Space()
			if r != fs.OK || free > uint64(len(chunk)) || size < uint64(len(d.data))/2 {
				t.Fatalf("full with %d written and %d free: %v", size, free, r)
			}
			var e fs.HostEntry
			if r := v.Stat(p, &e); r != fs.OK || e.Size != size {
				t.Fatalf("size %d want %d (%v)", e.Size, size, r)
			}
			if kind == "APFS" && os.Getenv("MEDIA_APFS_OUT") != "" {
				saveAPFSImage(t, "APFS-full", d, bytes.Repeat(chunk, int(size)/len(chunk)))
			}
			if _, r := v.HostIO(fs.HostUnlink, p, 0, nil, 0); r != fs.OK {
				t.Fatal("delete", r)
			}
			if _, r := v.HostIO(fs.HostCreate, p, 0, chunk, testTime); r != fs.OK {
				t.Fatal("reuse", r)
			}
			v = mount(t, d, kind)
			if _, free, r := v.Space(); r != fs.OK || free+uint64(len(chunk)) < size {
				t.Fatalf("leaked space: %d free after deleting %d (%v)", free, size, r)
			}
			if kind == "APFS" {
				saveAPFSImage(t, "APFS-reclaimed", d, chunk)
			}
		})
	}
}
