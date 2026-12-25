package media

import "github.com/adrianliechti/capybara/internal/fs"

func extBackup(s []byte, group uint64) bool {
	if group == 0 {
		return true
	}
	if u32(s[92:])&0x200 != 0 {
		return group == uint64(u32(s[588:])) || group == uint64(u32(s[592:]))
	}
	if u32(s[100:])&1 == 0 || group == 1 {
		return true
	}
	for _, p := range [...]uint64{3, 5, 7} {
		n := group
		for n%p == 0 {
			n /= p
		}
		if n == 1 {
			return true
		}
	}
	return false
}

func (v *Volume) extProtect(s []byte) fs.Result {
	x := &v.ext
	compat := u32(s[92:])
	base := 1 + ceil(x.groups*x.descSize, x.unit)
	if compat&0x10 != 0 {
		base += uint64(u16(s[206:]))
	}
	tables := ceil(x.perInodeGroup*x.inodeSize, x.unit)
	if x.groups > 1<<20 || tables > x.perGroup || base > x.perGroup {
		return fs.Unsupported
	}
	var blocks, inodes uint64
	for group := range x.groups {
		start := x.first + group*x.perGroup
		if extBackup(s, group) {
			if x.blocks-start < base {
				return fs.Corrupt
			}
			if r := v.zones.add(start, base); r != fs.OK {
				return r
			}
		}
		var g extGroup
		if r := v.extGroup(group, &g); r != fs.OK {
			return r
		}
		if u16(g[18:])&^uint16(7) != 0 || uint64(u16(g[12:])) > min(x.perGroup, x.blocks-start) ||
			uint64(u16(g[14:])) > x.perInodeGroup || uint64(u16(g[16:])) > x.perInodeGroup ||
			uint64(u16(g[28:])) > x.perInodeGroup || !zeroBytes(g[44:52]) {
			return fs.Corrupt
		}
		blocks += uint64(u16(g[12:]))
		inodes += uint64(u16(g[14:]))
		for off := 0; off <= 8; off += 4 {
			count := uint64(1)
			if off == 8 {
				count = tables
			}
			if r := v.zones.add(g.block(off), count); r != fs.OK {
				return r
			}
		}
	}
	// Summary counts can lag the bitmaps after an interrupted mount.
	if x.free(s) != blocks || uint64(u32(s[16:])) != inodes {
		v.readOnly = true
	}
	if compat&4 != 0 {
		x.journal = uint64(u32(s[224:]))
		if x.journal == 0 || u32(s[228:]) != 0 {
			return fs.Unsupported
		}
		if r := v.extProtectInode(x.journal, true); r != fs.OK {
			return r
		}
	}
	if compat&0x1000 != 0 {
		x.orphan = uint64(u32(s[640:]))
		if x.orphan < x.firstInode || x.orphan == x.journal {
			return fs.Corrupt
		}
		if r := v.extProtectInode(x.orphan, false); r != fs.OK {
			return r
		}
	}
	return fs.OK
}

func (v *Volume) extProtectInode(id uint64, journal bool) fs.Result {
	var e extInode
	if id == 0 || id == extRoot {
		return fs.Corrupt
	}
	if r := v.extReadInode(id, &e, false); r != fs.OK {
		return r
	}
	if u16(e.raw[:])&0xf000 != 0x8000 {
		return fs.Corrupt
	}
	if r := v.extLoadTree(&e); r != fs.OK {
		if r == fs.Unsupported {
			v.readOnly = true
			return fs.OK
		}
		return r
	}
	t := &v.ext.tree
	if t.n == 0 || t.runs[0].logical != 0 || u16(e.raw[26:]) != 1 || e.size()%v.ext.unit != 0 {
		return fs.Corrupt
	}
	var blocks uint64
	for _, run := range t.runs[:t.n] {
		if run.logical != blocks || run.unwritten {
			return fs.Corrupt
		}
		blocks += run.length
		if r := v.zones.add(run.block, run.length); r != fs.OK {
			return r
		}
	}
	for _, block := range t.leaves[:t.blocks] {
		if r := v.zones.add(block, 1); r != fs.OK {
			return r
		}
	}
	if blocks != e.size()/v.ext.unit {
		return fs.Corrupt
	}
	if journal {
		if !v.extCleanJournal(t.runs[0].block, blocks) {
			v.readOnly = true
		}
	} else if !v.extCleanOrphans(t, e.seed, blocks) {
		v.readOnly = true
	}
	return v.err
}

func be32(p []byte) uint32 {
	return uint32(p[0])<<24 | uint32(p[1])<<16 | uint32(p[2])<<8 | uint32(p[3])
}

// The JBD2 superblock uses big-endian fields even on little-endian ext4.
// We can use a clean internal journal but cannot replay or reset one.
func (v *Volume) extCleanJournal(first, blocks uint64) bool {
	var h [1024]byte
	if !v.read(first*v.ext.unit, h[:]) {
		return false
	}
	n, start := be32(h[16:]), be32(h[20:])
	compat, incompat := be32(h[36:]), be32(h[40:])
	if be32(h[:]) != 0xc03b3998 || be32(h[4:]) != 4 || uint64(be32(h[12:])) != v.ext.unit ||
		n < 1024 || uint64(n) > blocks || start == 0 || start >= n || !zeroBytes(h[28:36]) ||
		compat & ^uint32(1) != 0 || incompat & ^uint32(0x1f) != 0 || be32(h[44:]) != 0 || be32(h[64:]) != 1 {
		return false
	}
	if incompat&0x18 != 0 {
		if incompat&0x18 == 0x18 || compat&1 != 0 || h[80] != 4 {
			return false
		}
		want := be32(h[252:])
		clear(h[252:256])
		if crc(^uint32(0), h[:]) != want {
			return false
		}
	}
	return true
}

// Validate the orphan file even when the superblock's ORPHAN_PRESENT
// bit is clear. A nonempty record can refer to an interrupted truncation.
func (v *Volume) extCleanOrphans(t *extTree, seed uint32, blocks uint64) bool {
	unit := v.ext.unit
	if blocks > max(512, (2<<20)/unit) {
		return false
	}
	var buf [pageSize]byte
	var number [8]byte
	for _, run := range t.runs[:t.n] {
		for block := run.block; block < run.block+run.length; block++ {
			b := buf[:unit]
			if !v.read(block*unit, b) || u32(b[unit-8:]) != 0x0b10ca04 || !zeroBytes(b[:unit-8]) {
				return false
			}
			if v.ext.csum {
				put64(number[:], block)
				if u32(b[unit-4:]) != crc(crc(seed, number[:]), b[:unit-8]) {
					return false
				}
			}
		}
	}
	return true
}

// Return only blocks known to be in use for data. Never treat a hole as
// a reference to the superblock, including in an old indirect block map.
func (v *Volume) extData(first, n uint64) bool {
	return first > 0 && first < v.ext.blocks && n <= v.ext.blocks-first && !v.zones.overlaps(first, n)
}
