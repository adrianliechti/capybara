package media

import (
	"bytes"
	"testing"

	"github.com/adrianliechti/capybara/internal/fs"
)

// Use distinct opaque values for each inode, independent of the host Mac.
// Repack the original single-leaf tree without invoking the writer.
func apProvenanceFixture(t testing.TB, change func(key, value []byte)) *image {
	t.Helper()
	d := fixture(t, "APFS")
	v := mount(t, d, "APFS")
	at, r := v.apResolve(v.ap.omap, v.ap.root)
	if r != fs.OK {
		t.Fatal(r)
	}
	page := d.data[at*pageSize:][:pageSize]
	header := [32]byte(page)
	c := &v.ap.edit.files
	if u16(page[34:]) != 0 || c.n == 0 {
		t.Fatal("expected a single root leaf")
	}
	p := apNewPack(page, apFiles, true, true, c.n+4)
	maxKey, maxVal := 0, 0
	add := func(k, b []byte) {
		if !p.add(k, b) {
			t.Fatal("cannot pack test catalog")
		}
		maxKey, maxVal = max(maxKey, len(k)), max(maxVal, len(b))
	}
	for i := range c.n {
		k, b := c.item(i)
		add(k, b)
		id := u64(k) & apMask
		if u64(k)>>60 == apInodeRecord && id != 3 {
			key, val := apTestProvenance(id)
			if change != nil && id == 2 {
				change(key, val)
			}
			add(key, val)
		}
	}
	p.close(uint64(p.n), 1, maxKey, maxVal)
	copy(page, header[:])
	put64(page, apCheck(page))
	return d
}

func apTestProvenance(id uint64) ([]byte, []byte) {
	key := append(make([]byte, 10), "com.apple.provenance\x00"...)
	put64(key, 4<<60|id)
	put16(key[8:], uint16(len(key)-10))
	val := []byte{2, 0, 11, 0, 1, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0xff}
	put64(val[6:], id)
	return key, val
}

func checkAPFSProvenance(t *testing.T, v *Volume, id uint64) {
	t.Helper()
	var cursor apCursor
	if r := v.apSeek(&cursor, v.ap.page[:pageSize], id, 4); r != fs.OK {
		t.Fatal(r)
	}
	k, b, r := v.apNext(&cursor, id, 4)
	wantKey, wantVal := apTestProvenance(id)
	if r != fs.OK || !bytes.Equal(k, wantKey) || !bytes.Equal(b, wantVal) {
		t.Fatalf("changed provenance on inode %d: %x %x %v", id, k, b, r)
	}
}

func TestAPFSProvenance(t *testing.T) {
	d := apProvenanceFixture(t, nil)
	v := mount(t, d, "APFS")
	if v.ReadOnly() || d.writes != 0 || d.flushes != 0 {
		t.Fatal("expected a writable mount with no disk changes")
	}
	file := []byte("docs/hello.txt")
	target := []byte("File With Spaces.txt")
	source, r := v.lookup(file)
	if r != fs.OK {
		t.Fatal(r)
	}
	check := func(path []byte) {
		t.Helper()
		v = mount(t, d, "APFS")
		if v.ReadOnly() || v.Damaged() {
			t.Fatal("lost write eligibility")
		}
		for _, name := range [][]byte{nil, []byte("docs"), path} {
			f, r := v.lookup(name)
			if r != fs.OK || bytes.Equal(name, path) && f.id != source.id {
				t.Fatalf("lookup %q: %v, inode %d", name, r, f.id)
			}
			checkAPFSProvenance(t, v, f.id)
		}
	}
	check(file)
	for _, op := range []struct {
		kind, off uint64
		data      []byte
	}{
		{fs.HostResize, 0, nil},
		{fs.HostAppend, 0, bytes.Repeat([]byte{0x52}, 4*pageSize)},
		{fs.HostWritePages, 0, pageWrites(0, 3)},
		{fs.HostWrite, pageSize - 1, []byte("changed")},
		{fs.HostResize, 7, nil},
	} {
		if n, r := v.HostIO(op.kind, file, op.off, op.data, testTime); r != fs.OK || n != len(op.data) {
			t.Fatal(op.kind, n, r)
		}
		check(file)
	}
	if r := v.Rename(file, target, true, testTime); r != fs.OK {
		t.Fatal(r)
	}
	check(target)
	if _, r := v.HostIO(fs.HostUnlink, target, 0, nil, testTime); r != fs.OK {
		t.Fatal(r)
	}
	v = mount(t, d, "APFS")
	if _, r := v.lookup(target); r != fs.NotFound || v.ReadOnly() {
		t.Fatal("dangling record after deletion", r)
	}
}

func TestAPFSRejectOtherAttributes(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(k, b []byte)
	}{
		{"unknown name", func(k, b []byte) { k[10] = 'X' }},
		{"missing terminator", func(k, b []byte) { k[len(k)-1] = 'X' }},
		{"wrong name length", func(k, b []byte) { k[8]-- }},
		{"external stream", func(k, b []byte) { b[0] = 1 }},
		{"mixed storage", func(k, b []byte) { b[0] = 3 }},
		{"filesystem owned", func(k, b []byte) { b[0] = 6 }},
		{"unknown flags", func(k, b []byte) { b[1] = 1 }},
		{"wrong data length", func(k, b []byte) { b[2]-- }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := apProvenanceFixture(t, tc.edit)
			v := mount(t, d, "APFS")
			if !v.ReadOnly() || v.Damaged() {
				t.Fatal("expected an unsupported read-only mount")
			}
			if b, r := v.Read([]byte("docs/hello.txt")); r != fs.OK || string(b) != "from the Mac" {
				t.Fatal("lost read access", r)
			}
			expectNoWrite(t, v, d, "new")
			if d.writes != 0 || d.flushes != 0 {
				t.Fatal("unsupported volume modified")
			}
		})
	}
}

// A device can persist an arbitrary subset of sectors before a failed
// flush. Sample the unpublished writes and try every subset of the eight
// sectors in the final descriptor, after the checkpoint ring has wrapped.
func TestAPFSReorderedWrites(t *testing.T) {
	img := apProvenanceFixture(t, nil)
	base := mount(t, img, "APFS")
	path := []byte("docs/hello.txt")
	old := bytes.Repeat([]byte("previous"), 1791)
	next := bytes.Repeat([]byte("replacement"), 2111)
	for i := range int(u32(base.ap.edit.nx[104:]))/2 + 1 {
		old[0] = byte(i)
		if n, r := base.HostIO(fs.HostPut, path, 0, old, testTime+uint64(i)); r != fs.OK || n != len(old) {
			t.Fatal("wrap descriptor ring", i, n, r)
		}
	}
	f, r := base.lookup(path)
	if r != fs.OK {
		t.Fatal(r)
	}
	v := new(Volume)
	for _, fail := range []int{1, 2} {
		d := &writebackDisk{image: &image{data: img.data, failFlush: fail}}
		*v = *base
		v.disk = d
		if n, r := v.HostIO(fs.HostPut, path, 0, next, testTime); n != 0 || r != fs.IOError || !v.ReadOnly() || !v.Damaged() {
			t.Fatal("lost flush", fail, n, r)
		}
		pending := d.undo[d.stable:]
		if fail == 1 && (d.stable != 0 || len(pending) < 2) ||
			fail == 2 && (d.stable == 0 || len(pending) != 1 || len(pending[0].data) != pageSize) {
			t.Fatal("incorrect publication boundary", fail, d.stable, len(pending))
		}
		// Keep the new bytes as well as the undo log for each trial.
		written := make([][]byte, len(pending))
		for i, w := range pending {
			written[i] = bytes.Clone(img.data[w.at*sector:][:len(w.data)])
		}
		for mask := range 1 << (pageSize / sector) {
			published := fail == 2
			for i, w := range pending {
				for off := 0; off < len(w.data); off += sector {
					before := w.data[off : off+sector]
					after := written[i][off : off+sector]
					at := w.at*sector + uint64(off)
					persist := mask&(1<<(off/sector)) != 0
					if fail == 1 {
						persist = mix(uint64(mask)^at)&1 != 0
					}
					if persist {
						copy(img.data[at:], after)
					} else {
						copy(img.data[at:], before)
						if !bytes.Equal(before, after) {
							published = false
						}
					}
				}
			}
			want, xid := old, base.ap.xid
			if published {
				want, xid = next, xid+1
			}
			*v = Volume{}
			if r := v.Mount(img, base.Part(), false); r != fs.OK || v.ReadOnly() || v.ap.xid != xid {
				t.Fatalf("flush %d mask %02x: %v, checkpoint %d, want %d", fail, mask, r, v.ap.xid, xid)
			}
			if b, r := v.Read(path); r != fs.OK || !bytes.Equal(b, want) {
				t.Fatalf("flush %d mask %02x: mixed file (%v)", fail, mask, r)
			}
			checkAPFSProvenance(t, v, f.id)
			if b, r := v.Read([]byte("File With Spaces.txt")); r != fs.OK || string(b) != "APFS file" {
				t.Fatal("unrelated file", fail, mask, r)
			}
		}
		d.restore(0)
	}
}
