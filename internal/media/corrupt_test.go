package media

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

func expectNoWrite(t *testing.T, v *Volume, d *image, path string) {
	t.Helper()
	before := d.writes
	if _, r := v.HostIO(fs.HostPut, []byte(path), 0, []byte("must not reach storage"), testTime); r == fs.OK || d.writes != before {
		t.Fatalf("edit returned %v and issued %d writes", r, d.writes-before)
	}
}

func TestUncleanMounts(t *testing.T) {
	for _, kind := range writable {
		t.Run(kind, func(t *testing.T) {
			d := fixture(t, kind)
			v := mount(t, d, kind)
			if _, r := v.HostIO(fs.HostPut, []byte("keep"), 0, []byte("old"), testTime); r != fs.OK {
				t.Fatal(r)
			}
			v.mark(true)
			v = mount(t, d, kind)
			if !v.ReadOnly() {
				t.Fatal("unclean volume mounted writable")
			}
			if b, r := v.Read([]byte("keep")); r != fs.OK || string(b) != "old" {
				t.Fatal("could not recover file", r)
			}
			expectNoWrite(t, v, d, "keep")
		})
	}
}

func TestExFATMalformedAllocation(t *testing.T) {
	t.Run("end marker hides live entries", func(t *testing.T) {
		d := fixture(t, "exFAT")
		v := mount(t, d, "exFAT")
		pos := v.ex.at(uint32(v.root.id))
		for d.data[pos] != 0 {
			pos += 32
		}
		d.data[pos+32] = 0x85
		v = mount(t, d, "exFAT")
		expectNoWrite(t, v, d, "new")
	})
	for _, why := range []string{"loop", "long tail", "short chain", "bad cluster", "bitmap cleared", "root reference", "bad entry checksum"} {
		t.Run(why, func(t *testing.T) {
			d := fixture(t, "exFAT")
			v := mount(t, d, "exFAT")
			if _, r := v.HostIO(fs.HostPut, []byte("file"), 0, make([]byte, 3*v.ex.unit), testTime); r != fs.OK {
				t.Fatal(r)
			}
			f, r := v.lookup([]byte("file"))
			if r != fs.OK || !f.ex.flat {
				t.Fatal("fixture", r)
			}
			set := d.data[v.ex.at(uint32(v.root.id))+f.ex.offset:][:96]
			set[33] = 1
			fat := d.data[v.ex.fat+f.id*4:]
			put32(fat, uint32(f.id+1))
			put32(fat[4:], uint32(f.id+2))
			put32(fat[8:], exEnd)
			switch why {
			case "loop":
				put32(fat[4:], uint32(f.id))
			case "long tail":
				put32(fat[8:], uint32(f.id+3))
			case "short chain":
				put32(fat, exEnd)
			case "bad cluster":
				put32(fat[4:], 0xfffffff7)
			case "bitmap cleared":
				d.data[v.ex.bitmap+(f.id-1)/8] &^= 1 << ((f.id - 1) % 8)
			case "root reference":
				put32(fat[4:], uint32(v.root.id))
			}
			put16(set[2:], exSum(set))
			if why == "bad entry checksum" {
				set[2] ^= 1
			}
			v = mount(t, d, "exFAT")
			expectNoWrite(t, v, d, "file")
		})
	}
}

func TestExt4ExtentTail(t *testing.T) {
	const seed = uint32(0x29037468)
	table := crc32.MakeTable(crc32.Castagnoli)
	for size, tail := range map[int]int{1024: 1020, 2048: 2040, 4096: 4092} {
		b := bytes.Repeat([]byte{0xff}, size)
		extEncodeLeaf(b, []extent{{logical: 91, block: 512, length: 19}}, seed, true)
		if u32(b[tail:]) != ^crc32.Update(^seed, table, b[:tail]) || !zeroBytes(b[tail+4:]) {
			t.Errorf("bad extent tail at %d of %d", tail, size)
		}
	}
}

func TestExt4MetadataFences(t *testing.T) {
	for _, which := range []string{"inode table", "bitmap", "journal", "free block", "bad inode checksum"} {
		t.Run(which, func(t *testing.T) {
			d := fixture(t, "ext4")
			v := mount(t, d, "ext4")
			if _, r := v.HostIO(fs.HostPut, []byte("file"), 0, make([]byte, 1024), testTime); r != fs.OK {
				t.Fatal(r)
			}
			f, r := v.lookup([]byte("file"))
			if r != fs.OK {
				t.Fatal(r)
			}
			var e extInode
			if r := v.extGet(f.id, &e, false); r != fs.OK {
				t.Fatal(r)
			}
			var g extGroup
			if r := v.extGroup(0, &g); r != fs.OK {
				t.Fatal(r)
			}
			id := g.block(8)
			switch which {
			case "bitmap":
				id = g.block(0)
			case "journal":
				var j extInode
				if r := v.extReadInode(v.ext.journal, &j, false); r != fs.OK {
					t.Fatal(r)
				}
				id = uint64(u32(j.raw[60:]))
			case "free block":
				id = v.ext.first + v.firstFree(g.block(0)*v.ext.unit, 0, v.ext.perGroup)
			}
			put32(e.raw[60:], uint32(id))
			if which != "bad inode checksum" {
				e.checksum(&v.ext)
			}
			copy(d.data[e.addr:], e.raw[:v.ext.inodeSize])
			v = mount(t, d, "ext4")
			expectNoWrite(t, v, d, "file")
		})
	}
}

// Check the wire encoding directly. A round trip through our decoder
// cannot catch lengths which another reader would treat as negative.
func TestNTFSMappingPairs(t *testing.T) {
	for _, tc := range []struct {
		n    uint64
		wire []byte
	}{
		{127, []byte{0x11, 0x7f, 32, 0}},
		{128, []byte{0x12, 0x80, 0, 32, 0}},
		{134, []byte{0x12, 0x86, 0, 32, 0}},
		{255, []byte{0x12, 0xff, 0, 32, 0}},
		{256, []byte{0x12, 0, 1, 32, 0}},
		{32767, []byte{0x12, 0xff, 0x7f, 32, 0}},
		{32768, []byte{0x13, 0, 0x80, 0, 32, 0}},
		{1 << 31, []byte{0x15, 0, 0, 0, 0x80, 0, 32, 0}},
	} {
		var list ntRunList
		if r := list.add(32, tc.n); r != fs.OK {
			t.Fatal(r)
		}
		dst := make([]byte, len(tc.wire))
		if n := list.encode(dst); n != len(dst) || !bytes.Equal(dst, tc.wire) {
			t.Fatalf("%d clusters encoded as %x, want %x", tc.n, dst, tc.wire)
		}
		if list.encode(dst[:len(dst)-1]) != 0 {
			t.Fatal("accepted truncated buffer")
		}
	}
	var list ntRunList
	for _, at := range []uint64{128, 512, 384, 255} {
		if r := list.add(at, 1); r != fs.OK {
			t.Fatal(r)
		}
	}
	want := []byte{0x21, 1, 128, 0, 0x21, 1, 128, 1, 0x11, 1, 128, 0x21, 1, 127, 255, 0}
	dst := make([]byte, len(want))
	if n := list.encode(dst); n != len(want) || !bytes.Equal(dst, want) {
		t.Fatalf("signed deltas: %x, want %x", dst, want)
	}
}

func TestNTFSSafety(t *testing.T) {
	for _, why := range []string{"hibernation", "mirror", "boot copy", "log", "fixup", "run into MFT", "wrong parent", "stale name"} {
		t.Run(why, func(t *testing.T) {
			d := fixture(t, "NTFS")
			v := mount(t, d, "NTFS")
			if _, r := v.HostIO(fs.HostPut, []byte("file"), 0, bytes.Repeat([]byte("a"), 4096), testTime); r != fs.OK {
				t.Fatal(r)
			}
			x := &v.nt
			switch why {
			case "hibernation":
				if _, r := v.HostIO(fs.HostCreate, []byte("hiberfil.sys"), 0, []byte("hibr"), 0); r != fs.OK {
					t.Fatal(r)
				}
			case "mirror":
				d.data[x.mirror+sector-1] ^= 1
			case "boot copy":
				d.data[len(d.data)-sector+72] ^= 1
			case "log":
				var m ntFile
				if r := v.ntGet(2, &m); r != fs.OK {
					t.Fatal(r)
				}
				at, _, r := v.ntExtent(m.attr(ntData), 0)
				if r != fs.OK {
					t.Fatal(r)
				}
				d.data[at] = 0
			case "fixup", "run into MFT", "wrong parent", "stale name":
				f, r := v.lookup([]byte("file"))
				if r != fs.OK {
					t.Fatal(r)
				}
				var m ntFile
				if r := v.ntGet(0, &m); r != fs.OK {
					t.Fatal(r)
				}
				at, _, r := v.ntExtent(m.attr(ntData), (f.id&ntNumber)*uint64(x.recordSize))
				if r != fs.OK {
					t.Fatal(r)
				}
				if why == "fixup" {
					d.data[at+sector-1] ^= 1
					break
				}
				if r := v.ntGet(f.id, &m); r != fs.OK {
					t.Fatal(r)
				}
				switch why {
				case "wrong parent":
					put64(m.attr(ntName).value(), f.id)
				case "stale name":
					m.attr(ntName).value()[66] ^= 1
				default:
					a := m.attr(ntData)
					runs := a[u16(a[32:]):]
					copy(runs, []byte{0x11, 1, byte(x.mft / x.unit), 0})
				}
				if !ntFix(m[:x.recordSize], true) {
					t.Fatal("packing fixture")
				}
				copy(d.data[at:], m[:x.recordSize])
			}
			v = mount(t, d, "NTFS")
			expectNoWrite(t, v, d, "file")
		})
	}
}

// Exercise the real read path, including mounting, directory iteration and
// file lookup, with mutations of boot records, trees and data descriptors.
// Every fuzz worker owns its in-memory fixtures. No file is ever mounted by
// the host or handed to another implementation during fuzzing.
func FuzzMountAndList(f *testing.F) {
	kinds := []string{"exFAT", "ext4", "NTFS", "APFS"}
	disks := make([]*image, len(kinds))
	for i, k := range kinds {
		disks[i] = fixture(f, k)
		disks[i].ro = true
		for _, pos := range []uint32{0, 3, 11, 32, 48, 108, 512, 1024, 1064, 1112, 2048, 16384, 21504, 1 << 20, 2 << 20} {
			f.Add(byte(i), pos, []byte{0xff, 0xff, 0xff, 0xff})
		}
	}
	v := new(Volume)
	f.Fuzz(func(t *testing.T, kind byte, offset uint32, change []byte) {
		index := int(kind) % len(kinds)
		d := disks[index]
		b := d.data[int(offset)%len(d.data):]
		change = change[:min(len(change), len(b), 128)]
		var original [128]byte
		copy(original[:], b[:len(change)])
		copy(b, change)
		*v = Volume{}
		if v.Mount(d, block.Part{System: kinds[index], Sectors: d.Sectors()}, false) == fs.OK {
			var entries [32]fs.HostEntry
			n, _ := v.List(nil, entries[:], nil)
			for _, e := range entries[:n] {
				name := bytes.TrimRight(e.Name[:], "\x00")
				if e.Mode&fs.HostDir != 0 {
					var children [8]fs.HostEntry
					v.List(name, children[:], nil)
				} else {
					v.Read(name)
				}
			}
		}
		if d.writes != 0 || d.flushes != 0 {
			t.Fatal("read attempted to mutate the device")
		}
		copy(b, original[:len(change)])
	})
}

func TestExt4JournalAndOrphans(t *testing.T) {
	d := fixture(t, "ext4")
	v := mount(t, d, "ext4")
	first := func(id uint64) []byte {
		var inode extInode
		if r := v.extReadInode(id, &inode, false); r != fs.OK {
			t.Fatal(r)
		}
		at := uint64(u32(inode.raw[60:])) * v.ext.unit
		return d.data[at : at+v.ext.unit]
	}
	journal, orphan := first(v.ext.journal), first(v.ext.orphan)
	if !v.ext.csum || u32(orphan[len(orphan)-8:]) != 0x0b10ca04 {
		t.Fatal("missing metadata in fixture")
	}
	for _, test := range []struct {
		name   string
		b      []byte
		offset int
	}{
		{"wrong block size", journal, 12},
		{"journal too large", journal, 16},
		{"first outside journal", journal, 20},
		{"needs replay", journal, 31},
		{"aborted journal", journal, 35},
		{"unknown incompat", journal, 40},
		{"unsupported rocompat", journal, 44},
		{"shared journal", journal, 67},
		{"orphan record", orphan, 0},
		{"orphan magic", orphan, len(orphan) - 8},
		{"orphan checksum", orphan, len(orphan) - 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.b[test.offset] ^= 1
			defer func() { test.b[test.offset] ^= 1 }()
			v := mount(t, d, "ext4")
			if !v.ReadOnly() {
				t.Fatal("accepted damaged metadata")
			}
			expectNoWrite(t, v, d, "bad")
		})
	}
	// Check the big-endian JBD2 checksum field against an independent
	// CRC32C implementation and require a checksum when advertised.
	journal[43], journal[80] = 0x10, 4
	table := crc32.MakeTable(crc32.Castagnoli)
	binary.BigEndian.PutUint32(journal[252:], ^crc32.Update(0, table, journal[:1024]))
	if mount(t, d, "ext4").ReadOnly() {
		t.Fatal("rejected a valid journal checksum")
	}
	journal[252] ^= 1
	if !mount(t, d, "ext4").ReadOnly() {
		t.Fatal("accepted bad journal checksum")
	}
}

func TestNTFSRestartPages(t *testing.T) {
	d := fixture(t, "NTFS")
	v := mount(t, d, "NTFS")
	var m ntFile
	if r := v.ntGet(2, &m); r != fs.OK {
		t.Fatal(r)
	}
	log := m.attr(ntData)
	at, span, r := v.ntExtent(log, 0)
	if r != fs.OK || span < 8192 {
		t.Fatal("expected continuous logfile")
	}
	var page [4096]byte
	copy(page[:], "RSTR")
	put16(page[4:], 32)
	put16(page[6:], 9)
	put32(page[16:], 4096)
	put32(page[20:], 4096)
	put16(page[24:], 64)
	put32(page[26:], 0x10001)
	a := page[64:]
	put16(a[8:], 1)
	put16(a[10:], 0xffff)
	put16(a[14:], 2)
	bits := uint32(67)
	for n := log.size(); n != 0; n >>= 1 {
		bits--
	}
	put32(a[16:], bits)
	put16(a[20:], 48+160)
	put16(a[22:], 48)
	put64(a[24:], log.size())
	put16(a[36:], 48)
	put16(a[38:], 64)
	put32(a[48+16:], 0xffffffff)
	copy(a[48+32:], []byte{'N', 0, 'T', 0, 'F', 0, 'S', 0})
	put32(a[48+28:], 8)
	pack := func(b [4096]byte, dst []byte) {
		if !ntFix(b[:], true) {
			t.Fatal("could not pack restart page")
		}
		copy(dst, b[:])
	}
	pack(page, d.data[at:])
	pack(page, d.data[at+4096:])
	if mount(t, d, "NTFS").ReadOnly() {
		t.Fatal("valid clean log refused")
	}
	for _, tc := range []struct {
		name string
		pos  int
		val  uint16
	}{
		{"misaligned client array", 64 + 22, 47},
		{"huge client count", 64 + 8, 65535},
		{"active clients and dirty flag", 64 + 14, 0},
		{"self loop", 64 + 48 + 18, 0},
		{"client index outside array", 64 + 12, 1},
		{"log length", 64 + 24, 1},
		{"sequence bits", 64 + 16, 8},
		{"record header", 64 + 36, 3},
		{"offset in fixups", 24, 40},
		{"unsupported version", 28, 55},
		{"recovery in progress", 8, 1},
		{"unknown page size", 20, 4098},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := page
			put16(b[tc.pos:], tc.val)
			pack(b, d.data[at+4096:])
			v := mount(t, d, "NTFS")
			if !v.ReadOnly() {
				t.Fatal("unsafe writable mount")
			}
			expectNoWrite(t, v, d, "bad")
		})
	}
}

func TestExt4ExistingInodeBitmap(t *testing.T) {
	d := fixture(t, "ext4")
	v := mount(t, d, "ext4")
	p := []byte("keep")
	if _, r := v.HostIO(fs.HostCreate, p, 0, []byte("old"), testTime); r != fs.OK {
		t.Fatal(r)
	}
	var g extGroup
	if r := v.extGroup(0, &g); r != fs.OK {
		t.Fatal(r)
	}
	// Flip two unrelated bits. Keep the free count and the bits for
	// the root, the journal, the orphan file and the edited file intact.
	b := d.data[g.block(4)*v.ext.unit:]
	b[0] ^= 1
	b[7] ^= 1
	v = mount(t, d, "ext4")
	writes := d.writes
	if n, r := v.HostIO(fs.HostWrite, p, 0, []byte("new"), testTime); n != 0 || r != fs.BadData || d.writes != writes || !v.ReadOnly() {
		t.Fatalf("unsafe in-place edit %d %v %d writes", n, r, d.writes-writes)
	}
	if b, r := v.Read(p); r != fs.OK || string(b) != "old" {
		t.Fatal("changed data", r)
	}
}

func TestExt4WrongParent(t *testing.T) {
	for _, move := range []bool{true, false} {
		d := fixture(t, "ext4")
		v := mount(t, d, "ext4")
		for _, name := range []string{"outer", "leaf"} {
			if _, r := v.HostIO(fs.HostMkdir, []byte(name), 0, nil, testTime); r != fs.OK {
				t.Fatal(r)
			}
		}
		leaf := []byte("leaf")
		f, r := v.lookup(leaf)
		if r != fs.OK {
			t.Fatal(r)
		}
		outer, r := v.lookup([]byte("outer"))
		if r != fs.OK {
			t.Fatal(r)
		}
		var e extInode
		if r := v.extGet(f.id, &e, false); r != fs.OK {
			t.Fatal(r)
		}
		id, r := v.extBlock(&e, 0)
		if r != fs.OK {
			t.Fatal(r)
		}
		b := d.data[id*v.ext.unit:][:v.ext.unit]
		put32(b[12:], uint32(outer.id))
		put32(b[len(b)-4:], crc(e.seed, b[:len(b)-12]))
		writes := d.writes
		v = mount(t, d, "ext4")
		if move {
			r = v.Rename(leaf, []byte("outer/moved"), false, testTime)
		} else {
			_, r = v.HostIO(fs.HostRmdir, leaf, 0, nil, testTime)
		}
		if r != fs.Corrupt || d.writes != writes || !v.ReadOnly() {
			t.Fatalf("move %v: %v, %d writes", move, r, d.writes-writes)
		}
	}
}

func TestExt4ImpossibleGeometry(t *testing.T) {
	d := fixture(t, "ext4")
	v := mount(t, d, "ext4")
	s := d.data[1024:2048]
	old := [1024]byte(s)
	for _, off := range []int{348, 350} {
		put16(s[off:], uint16(v.ext.inodeSize))
		v.ext.sumSuper(s)
		var other Volume
		if r := other.Mount(d, v.Part(), false); r != fs.Corrupt || d.writes != 0 {
			t.Fatal("extra inode fields", off, r)
		}
		copy(s, old[:])
	}
	// Simulate 128-byte inodes with a fractional last inode-table
	// block. The descriptors may not be used with that geometry.
	put32(s[24:], 2)
	put32(s[28:], 2)
	put32(s[20:], 0)
	blocks := v.bytes / 4096
	put32(s[4:], uint32(blocks))
	put32(s[336:], 0)
	put32(s[32:], 4096)
	put32(s[36:], 4096)
	put32(s[:], uint32(40*ceil(blocks, 4096)))
	put32(s[40:], 40)
	put16(s[88:], 128)
	put16(s[348:], 0)
	put16(s[350:], 0)
	v.ext.sumSuper(s)
	if r := new(Volume).Mount(d, v.Part(), false); r != fs.Corrupt || d.writes != 0 {
		t.Fatal("fractional group", r)
	}
}

func TestExtChecksum(t *testing.T) {
	var x ext4
	x.prepareCRC()
	table := crc32.MakeTable(crc32.Castagnoli)
	var buf [pageSize + 7]byte
	for i := range buf {
		buf[i] = byte(i*i>>3 ^ i*137)
	}
	for n := 0; n <= pageSize; n++ {
		off := n % 8
		b := buf[off : off+n]
		seed := uint32(0x9e3779b9 * n)
		if got, want := x.sum(seed, b), ^crc32.Update(^seed, table, b); got != want {
			t.Fatalf("CRC-32C of %d bytes seed %08x = %08x, want %08x", n, seed, got, want)
		}
	}
}
