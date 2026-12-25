package media

import (
	"bytes"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

// Corrupt one field at a time and recompute the Fletcher checksum. These
// cases must fail the structural checks, even with a valid object header.
func TestAPFSWriteEligibility(t *testing.T) {
	d := fixture(t, "APFS")
	x := &mount(t, d, "APFS").ap
	blockAt := func(at uint64) []byte { return d.data[at*pageSize:][:pageSize] }
	sm := blockAt(x.space)
	cib := u64(sm[2568:])
	ip := u64(sm[168:]) + uint64(u16(sm[2528:]))
	bitmap := u64(blockAt(cib)[64:])
	if bitmap == 0 || x.edit.nref == 0 {
		t.Fatal("missing fixture allocation")
	}
	check := func(name string, at uint64, checksum bool, change func([]byte)) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			b := blockAt(at)
			prior := bytes.Clone(b)
			defer copy(b, prior)
			change(b)
			if checksum {
				put64(b, apCheck(b))
			}
			if bytes.Equal(prior, b) {
				t.Fatalf("%s did not change the fixture", name)
			}
			v := new(Volume)
			r := v.Mount(d, block.Part{System: "APFS", Sectors: d.Sectors()}, false)
			if r == fs.OK {
				if !v.ReadOnly() {
					t.Fatal("accepted unsafe edit layout")
				}
				expectNoWrite(t, v, d, "new")
			}
			if d.writes != 0 || d.flushes != 0 {
				t.Fatalf("mount wrote to the disk %d/%d", d.writes, d.flushes)
			}
		})
	}
	for _, test := range []struct {
		name  string
		off   int
		value uint64
	}{
		{"mounted", 64, 0}, {"quota", 80, 1}, {"allocation-count", 88, 1}, {"snapshots", 216, 1}, {"encrypted", 264, 0}, {"role", 964, 1},
		{"files", 184, 0}, {"folders", 192, 0}, {"next-id", 176, 16}, {"volume-index", 36, 2}, {"clone-tracking", 160, 1},
	} {
		check(test.name, x.super, true, func(b []byte) { put64(b[test.off:], test.value) })
	}
	check("CIB outside pool", x.space, true, func(b []byte) { put64(b[2568:], 0) })
	check("duplicate active bitmap", x.space, true, func(b []byte) { put16(b[320:], u16(b[2528:])) })
	check("free link cycle", x.space, true, func(b []byte) { i := u16(b[320:]); put16(b[2536+2*i:], i) })
	check("pool bitmap", ip, false, func(b []byte) { b[0] ^= 1 })
	check("pool accounting", x.space, true, func(b []byte) { put64(b[200:], u64(b[200:])+1) })
	check("chunk points outside pool", cib, true, func(b []byte) { put64(b[64:], x.blocks) })
	check("bad chunk length", cib, true, func(b []byte) { put32(b[56:], 0) })
	check("chunk accounting", cib, true, func(b []byte) { put32(b[60:], 0) })
	check("missing file allocation", bitmap, false, func(b []byte) { i := x.edit.refs[0].at; b[i/8] &^= 1 << (i % 8) })
	check("unreachable block", bitmap, false, func(b []byte) { i := x.blocks - 2; b[i/8] |= 1 << (i % 8) })
	check("wrong physical owner", u64(x.edit.vol[144:]), true, func(b []byte) {
		tr, r := apOpenTree(b, true, false)
		if r != fs.OK {
			t.Fatal(r)
		}
		_, val, r := tr.item(0)
		if r != fs.OK || len(val) != 20 {
			t.Fatal("bad extent fixture", r)
		}
		put64(val[8:], 2)
	})
	check("overlapping keys", x.omap, true, func(b []byte) { put16(b[56:], 0xfffe) })
	check("ring next descriptor", x.checkpoint, true, func(b []byte) { put32(b[128:], u32(b[136:])) })
	check("ring next data", x.checkpoint, true, func(b []byte) { put32(b[132:], u32(b[144:])) })
	v := mount(t, d, "APFS")
	if v.ReadOnly() {
		t.Fatal("original volume no longer writable")
	}
	expectNoWrite(t, v, d, "non-ASCII-雪")
	if v.ReadOnly() {
		t.Fatal("unsupported new name damaged the volume")
	}
}

// Synthesize a second virtual superblock in slot two, leaving a hole in
// slot one. Both names share the original read-only file tree. No writer
// may treat either volume as owning the container.
func TestAPFSVolumeSlots(t *testing.T) {
	d := fixture(t, "APFS")
	v := mount(t, d, "APFS")
	page := func(at uint64) []byte { return d.data[at*pageSize:][:pageSize] }
	nx := page(v.ap.checkpoint)
	if u32(nx[180:]) < 3 {
		put32(nx[180:], 3)
	}
	oid := u64(nx[88:])
	addr := v.ap.blocks - 1
	second := page(addr)
	copy(second, page(v.ap.super))
	put64(second[8:], oid)
	put32(second[36:], 2)
	second[240] ^= 1
	clear(second[704:960])
	copy(second[704:], "SECOND")
	put64(second, apCheck(second))

	root := page(u64(page(u64(nx[160:]))[48:]))
	tr, r := apOpenTree(root, true, true)
	if r != fs.OK || tr.entries != 1 {
		t.Fatal("bad container map", r)
	}
	key, val, r := tr.item(0)
	if r != fs.OK {
		t.Fatal(r)
	}
	k, b := bytes.Clone(key), bytes.Clone(val)
	header := [32]byte(root)
	tree := apNewPack(root, apOmap, true, true, 2)
	if !tree.add(k, b) {
		t.Fatal("first entry")
	}
	put64(k, oid)
	put64(b[8:], addr)
	if !tree.add(k, b) {
		t.Fatal("second entry")
	}
	tree.close(2, 1, 16, 16)
	copy(root, header[:])
	put64(root, apCheck(root))
	put64(nx[88:], oid+1)
	put64(nx[200:], oid)
	put64(nx, apCheck(nx))

	one := mount(t, d, "APFS")
	if !one.ReadOnly() || one.NextVolume() != 2 || string(one.Label()) != "STICK" {
		t.Fatal("first slot", one.NextVolume())
	}
	two := new(Volume)
	if r := two.MountFrom(d, one.Part(), false, one.NextVolume()); r != fs.OK || !two.ReadOnly() || two.NextVolume() != 0 || string(two.Label()) != "SECOND" || bytes.Equal(one.ID(), two.ID()) {
		t.Fatal("second slot", r, string(two.Label()))
	}
	for _, vol := range []*Volume{one, two} {
		if b, r := vol.Read([]byte("docs/hello.txt")); r != fs.OK || string(b) != "from the Mac" {
			t.Fatal("read", r)
		}
		expectNoWrite(t, vol, d, "file")
	}
	// A locked first volume must not hide the following readable one.
	first := page(v.ap.super)
	put64(first[264:], 0)
	put64(first, apCheck(first))
	blocked := new(Volume)
	if r := blocked.MountFrom(d, one.Part(), true, 0); r != fs.Unsupported || blocked.NextVolume() != 2 {
		t.Fatal("lost next slot", r)
	}
	if d.writes != 0 || d.flushes != 0 {
		t.Fatal("changed multi-volume disk")
	}
}
