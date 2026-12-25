package media

import (
	"github.com/adrianliechti/capybara/internal/checksum"
	"github.com/adrianliechti/capybara/internal/fs"
)

// A proof is valid only for this exact cache page revision, block
// and group descriptor. Editing or refetching any sector expires it.
type extMapProof struct {
	revision, at, group uint64
	desc                extGroup
}

// Change one contiguous range within one group. Bitmaps are checked
// before changing them. Checksums cover the meaningful bytes of the bitmap,
// not the padding to the end of the block.
type extMap struct {
	group, base, count, limit uint64
	bits                      [pageSize]byte
	desc                      extGroup
	inode                     bool
}

func (v *Volume) extBitmap(m *extMap, group uint64, inode bool) fs.Result {
	x := &v.ext
	g := &m.desc
	if r := v.extGroup(group, g); r != fs.OK {
		return r
	}
	m.group, m.inode = group, inode
	m.base, m.count = x.first+group*x.perGroup, x.perGroup
	m.limit = min(x.perGroup, x.blocks-m.base)
	uninit, which := uint16(2), 0
	if inode {
		m.base, m.count = group*x.perInodeGroup+1, x.perInodeGroup
		m.limit = m.count
		uninit, which = 1, 2
	}
	free := uint64(u16(g[12+which:]))
	if free > m.limit {
		return fs.Corrupt
	}
	if u16(g[18:])&uninit != 0 {
		// Uninitialised bitmap blocks contain arbitrary old bytes. Rebuild
		// the actual reservations, including neighbouring flex_bg groups,
		// before clearing the flag. Never guess from a free count alone.
		if !x.csum || group == 0 {
			return fs.Corrupt
		}
		if inode && u16(g[18:])&2 != 0 {
			var blocks extMap
			if r := v.extBitmap(&blocks, group, false); r != fs.OK {
				return r
			}
			v.extSaveBits(&blocks, 0, allocation)
			*g = blocks.desc
		}
		clear(m.bits[:])
		reserved := uint64(0)
		if !inode {
			for i := v.zones.at(m.base); i < v.zones.n; i++ {
				z := v.zones.spans[i]
				if z.first >= m.base+m.limit {
					break
				}
				start := max(m.base, z.first) - m.base
				end := min(m.base+m.limit, z.end) - m.base
				reserved += end - start
				for j := start; j < end; j++ {
					m.bits[j/8] |= 1 << (j % 8)
				}
			}
		}
		if free != m.limit-reserved {
			return fs.Corrupt
		}
		for i := m.limit; i < x.unit*8; i++ {
			m.bits[i/8] |= 1 << (i % 8)
		}
		put16(g[18:], u16(g[18:])&^uninit)
		return fs.OK
	}
	at := g.block(which*2) * x.unit
	if !v.read(at, m.bits[:x.unit]) {
		return v.err
	}
	p := v.cached(at &^ (pageSize - 1))
	proof := &x.checkedMaps[(2*group+uint64(which/2))%uint64(len(x.checkedMaps))]
	if p != nil && proof.revision == p.revision && proof.at == at && proof.group == group && proof.desc == *g {
		return fs.OK
	}
	if x.csum {
		sum := x.sum(x.seed, m.bits[:m.count/8])
		if uint16(sum) != u16(g[24+which:]) || x.descSize == 64 && uint16(sum>>16) != u16(g[56+which:]) {
			return fs.BadData
		}
	}
	// Padding must be allocated and the descriptor must agree with all
	// meaningful bits. Do this even without metadata checksums.
	usedBytes := (m.limit + 7) / 8
	pad := m.bits[usedBytes:x.unit]
	if checksum.FullBytes(pad) != len(pad) || checksum.UnusedBits(m.bits[:usedBytes]) != free {
		return fs.Corrupt
	}
	for i := m.limit; i < (m.limit+7)&^7; i++ {
		if !m.used(i) {
			return fs.Corrupt
		}
	}
	if p != nil {
		*proof = extMapProof{p.revision, at, group, *g}
	}
	return fs.OK
}

func (m *extMap) used(n uint64) bool { return m.bits[n/8]&(1<<(n%8)) != 0 }

func (v *Volume) extChange(m *extMap, first, n uint64, take, dir bool) fs.Result {
	x := &v.ext
	g := &m.desc
	if n == 0 || first >= m.limit || n > m.limit-first {
		return fs.Corrupt
	}
	if !m.inode && !v.extData(m.base+first, n) {
		return fs.Corrupt
	}
	for i := first; i < first+n; i++ {
		if m.used(i) == take {
			return fs.Corrupt
		}
		m.bits[i/8] ^= 1 << (i % 8)
	}
	var s [1024]byte
	if !v.read(1024, s[:]) {
		return v.err
	}
	// Never bless a damaged superblock by recalculating its checksum.
	// A previous allocation in this plan has already cleared VALID_FS.
	if u16(s[56:]) != 0xef53 || u16(s[58:]) > 1 || x.csum && x.sum(^uint32(0), s[:1020]) != u32(s[1020:]) {
		return fs.BadData
	}
	if u16(s[58:]) == 0 {
		p := v.cached(0)
		if p == nil || p.dirty[2] == 0 || p.dirty[3] == 0 {
			return fs.Corrupt
		}
	}
	delta, phase := int64(n), byte(release)
	if take {
		delta, phase = -delta, allocation
	}
	which := 0
	if m.inode {
		which = 2
		if take && x.csum {
			unused := min(uint16(m.count-first-n), u16(g[28:]))
			put16(g[28:], unused)
		}
		if dir {
			dirs := int64(u16(g[16:])) - delta
			if dirs < 0 || dirs > int64(m.count) {
				return fs.Corrupt
			}
			put16(g[16:], uint16(dirs))
		}
		free := int64(u32(s[16:])) + delta
		if free < 0 || free > int64(x.inodes) {
			return fs.Corrupt
		}
		put32(s[16:], uint32(free))
	} else {
		free := int64(x.free(s[:])) + delta
		if free < 0 || free > int64(x.blocks) {
			return fs.Corrupt
		}
		put32(s[12:], uint32(free))
		if x.descSize == 64 {
			put32(s[344:], uint32(free>>32))
		}
	}
	free := int64(u16(g[12+which:])) + delta
	if free < 0 || free > int64(m.limit) {
		return fs.Corrupt
	}
	put16(g[12+which:], uint16(free))
	s[58] &^= 1 // the final flush and extMark(false) restore VALID_FS
	x.sumSuper(s[:])
	v.extSaveBits(m, which, phase)
	if x.csum {
		put16(g[30:], 0)
		put16(g[30:], uint16(x.sum(crcNumber(x.seed, uint32(m.group)), g[:x.descSize])))
	}
	v.stage(x.table+m.group*x.descSize, g[:x.descSize], phase)
	v.stage(1024, s[:], phase)
	return v.err
}

// Try to extend the previous run first, then use any group with a
// validated free range. The last group is often shorter than the others.
func (v *Volume) extAlloc(goal, want uint64, inode, dir bool) (uint64, uint64, fs.Result) {
	x := &v.ext
	group, which := uint64(0), 0
	if inode {
		which = 2
		if goal > 0 {
			group = (goal - 1) / x.perInodeGroup
		}
	} else if goal >= x.first {
		group = (goal - x.first) / x.perGroup
	}
	var m extMap
	for i := range x.groups {
		g := (group + i) % x.groups
		if r := v.extGroup(g, &m.desc); r != fs.OK {
			return 0, 0, r
		}
		if u16(m.desc[12+which:]) == 0 {
			continue
		}
		if r := v.extBitmap(&m, g, inode); r == fs.Unsupported {
			continue
		} else if r != fs.OK {
			return 0, 0, r
		}
		start := uint64(0)
		if goal >= m.base && goal-m.base < m.limit && !m.used(goal-m.base) {
			start = goal - m.base
		} else {
			start = firstClear(m.bits[:], 0, m.limit)
		}
		if start == m.limit {
			return 0, 0, fs.Corrupt
		}
		n := uint64(1)
		for n < want && start+n < m.limit && !m.used(start+n) {
			n++
		}
		if inode && m.base+start < x.firstInode || !inode && m.base+start < ceil(x.table+x.groups*x.descSize, x.unit) {
			return 0, 0, fs.Corrupt
		}
		return m.base + start, n, v.extChange(&m, start, n, true, dir)
	}
	return 0, 0, fs.NoSpace
}

func (v *Volume) extFree(first, n uint64, inode, dir bool) fs.Result {
	x := &v.ext
	var m extMap
	for n > 0 {
		var group uint64
		if inode {
			if first < x.firstInode || n != 1 {
				return fs.Corrupt
			}
			group = (first - 1) / x.perInodeGroup
		} else {
			if first < ceil(x.table+x.groups*x.descSize, x.unit) {
				return fs.Corrupt
			}
			group = (first - x.first) / x.perGroup
		}
		if r := v.extBitmap(&m, group, inode); r != fs.OK {
			return r
		}
		count := min(n, m.limit-(first-m.base))
		if r := v.extChange(&m, first-m.base, count, false, dir); r != fs.OK {
			return r
		}
		first, n = first+count, n-count
	}
	return fs.OK
}

func (v *Volume) extSaveBits(m *extMap, which int, phase byte) {
	x, g := &v.ext, &m.desc
	if x.csum {
		sum := x.sum(x.seed, m.bits[:m.count/8])
		put16(g[24+which:], uint16(sum))
		if x.descSize == 64 {
			put16(g[56+which:], uint16(sum>>16))
		}
	}
	v.stage(g.block(which*2)*x.unit, m.bits[:x.unit], phase)
}
