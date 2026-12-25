package media

import "github.com/adrianliechti/capybara/internal/fs"

// An extent maps a run of file blocks to consecutive disk blocks.
// Unwritten extents and gaps both read as zero.
type extent struct {
	logical, block, length uint64
	unwritten              bool
}

func (x *ext4) extent(b []byte) (extent, bool) {
	n := uint64(u16(b[4:]))
	t := extent{logical: uint64(u32(b)), block: uint64(u32(b[8:])) | uint64(u16(b[6:]))<<32, length: n}
	if n > 32768 {
		t.length -= 32768
		t.unwritten = true
	}
	return t, n != 0 && t.block >= ceil(x.table+x.groups*x.descSize, x.unit) && t.block < x.blocks && t.length <= x.blocks-t.block && t.logical+t.length <= 1<<32
}

// Index entries and extents are both 12 bytes. The inode's own header
// fits four. The checksum follows the last slot, before any padding.
func (v *Volume) extHeader(e *extInode, b []byte, depth int) ([]byte, fs.Result) {
	count, limit := int(u16(b[2:])), int(u16(b[4:]))
	if u16(b) != 0xf30a || int(u16(b[6:])) != depth || depth > 5 || limit == 0 || count > limit || limit > (len(b)-12)/12 || count == 0 && depth != 0 {
		return nil, fs.Corrupt
	}
	if v.ext.csum && len(b) > 60 {
		end := 12 + 12*limit
		if end+4 > len(b) || u32(b[end:]) != v.ext.sum(e.seed, b[:end]) {
			return nil, fs.BadData
		}
	}
	var next uint64
	for i := 0; i < count; i++ {
		item := b[12+12*i:]
		logical := uint64(u32(item))
		if logical < next {
			return nil, fs.Corrupt
		}
		if depth == 0 {
			run, ok := v.ext.extent(item)
			if !ok || !v.extData(run.block, run.length) {
				return nil, fs.Corrupt
			}
			next = logical + run.length
		} else {
			block := uint64(u32(item[4:])) | uint64(u16(item[8:]))<<32
			if !v.extData(block, 1) {
				return nil, fs.Corrupt
			}
			next = logical + 1
		}
	}
	return b[12 : 12+count*12], fs.OK
}

func (v *Volume) extLeaf(index, dst []byte) (uint64, fs.Result) {
	id := uint64(u32(index[4:])) | uint64(u16(index[8:]))<<32
	if !v.extData(id, 1) {
		return 0, fs.Corrupt
	}
	if !v.read(id*v.ext.unit, dst) {
		return 0, v.err
	}
	return id, fs.OK
}

func (v *Volume) extBlock(e *extInode, logical uint64) (uint64, fs.Result) {
	id, _, r := v.extRun(e, logical)
	return id, r
}

func (v *Volume) extRun(e *extInode, logical uint64) (uint64, uint64, fs.Result) {
	if e.flags()&extExtents == 0 {
		id, r := v.extIndirect(e, logical)
		return id, 1, r
	}
	var buf [pageSize]byte
	b := e.raw[40:100]
	for depth := int(u16(b[6:])); ; depth-- {
		entries, r := v.extHeader(e, b, depth)
		if r != fs.OK {
			return 0, 1, r
		}
		var hit []byte
		for len(entries) >= 12 && uint64(u32(entries)) <= logical {
			hit = entries[:12]
			entries = entries[12:]
		}
		if hit == nil {
			return 0, 1, fs.OK
		}
		if depth == 0 {
			t, ok := v.ext.extent(hit)
			if !ok {
				return 0, 1, fs.Corrupt
			}
			if t.unwritten || logical >= t.logical+t.length {
				return 0, 1, fs.OK
			}
			return t.block + (logical - t.logical), t.logical + t.length - logical, fs.OK
		}
		base := u32(hit)
		b = buf[:v.ext.unit]
		if _, r = v.extLeaf(hit, b); r != fs.OK {
			return 0, 1, r
		}
		if u16(b[2:]) == 0 || u32(b[12:]) != base {
			return 0, 1, fs.Corrupt
		}
	}
}

// Old files still using an ext2/3 block map are accessible for reading.
func (v *Volume) extIndirect(e *extInode, logical uint64) (uint64, fs.Result) {
	if e.flags()&extInline != 0 {
		return 0, fs.Unsupported
	}
	if logical < 12 {
		id := uint64(u32(e.raw[40+4*logical:]))
		if id != 0 && !v.extData(id, 1) {
			return 0, fs.Corrupt
		}
		return id, fs.OK
	}
	logical -= 12
	per := v.ext.unit / 4
	span := per
	for level := 0; level < 3; level++ {
		if logical < span {
			id := uint64(u32(e.raw[88+level*4:]))
			for span > 1 && id != 0 {
				if !v.extData(id, 1) {
					return 0, fs.Corrupt
				}
				var buf [4]byte
				span /= per
				if !v.read(id*v.ext.unit+(logical/span)*4, buf[:]) {
					return 0, v.err
				}
				id = uint64(u32(buf[:]))
				logical %= span
			}
			if id != 0 && !v.extData(id, 1) {
				return 0, fs.Corrupt
			}
			return id, fs.OK
		}
		logical -= span
		span *= per
	}
	return 0, fs.Corrupt
}

func (v *Volume) extRead(f node, off uint64, data []byte) fs.Result {
	var e extInode
	if r := v.extGet(f.id, &e, false); r != fs.OK {
		return r
	}
	unit := v.ext.unit
	for len(data) > 0 {
		id, blocks, r := v.extRun(&e, off/unit)
		if r != fs.OK {
			return r
		}
		n := min(uint64(len(data)), blocks*unit-off%unit)
		if id == 0 {
			clear(data[:n])
		} else if !v.read(id*unit+off%unit, data[:n]) {
			return v.err
		}
		off, data = off+n, data[n:]
	}
	return fs.OK
}

// Editing is bounded to a root and at most four leaf blocks. Reads walk
// deeper trees as well. No metadata is published if a split won't fit.
type extTree struct {
	runs   [4 * ((pageSize - 12) / 12)]extent
	n      int
	leaves [4]uint64
	blocks int
}

func (v *Volume) extLoadTree(e *extInode) fs.Result {
	x, t := &v.ext, &v.ext.tree
	t.n, t.blocks = 0, 0
	root := e.raw[40:100]
	depth := int(u16(root[6:]))
	if e.flags()&extExtents == 0 || depth > 1 {
		return fs.Unsupported
	}
	list, r := v.extHeader(e, root, depth)
	if r != fs.OK {
		return r
	}
	var buf [pageSize]byte
	total := uint64(0)
	for len(list) > 0 {
		leaf := list
		if depth == 0 {
			list = nil
		} else {
			block := buf[:x.unit]
			id, r := v.extLeaf(list, block)
			if r != fs.OK {
				return r
			}
			leaf, r = v.extHeader(e, block, 0)
			if r != fs.OK {
				return r
			}
			if len(leaf) == 0 || u32(leaf) != u32(list) {
				return fs.Corrupt
			}
			list = list[12:]
			t.leaves[t.blocks] = id
			t.blocks++
		}
		for len(leaf) > 0 {
			item, ok := x.extent(leaf)
			if !ok || t.n > 0 && t.runs[t.n-1].logical+t.runs[t.n-1].length > item.logical {
				return fs.Corrupt
			}
			if item.unwritten && (e.dir() || e.id == x.journal || e.id == x.orphan) {
				return fs.Unsupported
			}
			if !item.unwritten && item.logical+item.length > ceil(e.size(), x.unit) {
				return fs.Corrupt
			}
			t.runs[t.n] = item
			t.n++
			total += item.length
			leaf = leaf[12:]
		}
	}
	allocated := uint64(u32(e.raw[28:])) | uint64(u16(e.raw[116:]))<<32
	if (total+uint64(t.blocks))*x.unit/sector != allocated {
		return fs.Corrupt
	}
	if e.id != x.journal && e.id != x.orphan {
		return v.extCheckStorage(t)
	}
	return fs.OK
}

func (v *Volume) extTrim(blocks uint64) fs.Result {
	t := &v.ext.tree
	for t.n != 0 {
		last := &t.runs[t.n-1]
		if last.logical+last.length <= blocks {
			break
		}
		n := min(last.length, last.logical+last.length-blocks)
		last.length -= n
		if r := v.extFree(last.block+last.length, n, false, false); r != fs.OK {
			return r
		}
		if last.length > 0 {
			break
		}
		t.n--
	}
	return fs.OK
}

// Turn only the touched part of a preallocation into written blocks.
// The old disk contents of an unwritten extent have no file meaning and
// can belong to a previous user. Zero even partial head and tail blocks.
func (v *Volume) extInitialize(i int, start, end uint64) fs.Result {
	t := &v.ext.tree
	run := t.runs[i]
	var split [3]extent
	n := 0
	if start > run.logical {
		split[n] = extent{run.logical, run.block, start - run.logical, true}
		n++
	}
	block := run.block + start - run.logical
	split[n] = extent{start, block, end - start, false}
	n++
	if end < run.logical+run.length {
		split[n] = extent{end, block + end - start, run.logical + run.length - end, true}
		n++
	}
	if t.n+n-1 > len(t.runs) {
		return fs.TooLarge
	}
	copy(t.runs[i+n:t.n+n-1], t.runs[i+1:t.n])
	copy(t.runs[i:i+n], split[:n])
	t.n += n - 1
	v.zero(block*v.ext.unit, (end-start)*v.ext.unit, payload)
	return v.err
}

func (t *extTree) coalesce() {
	n := 0
	for _, r := range t.runs[:t.n] {
		if n > 0 {
			last := &t.runs[n-1]
			if last.logical+last.length == r.logical && last.block+last.length == r.block &&
				last.unwritten == r.unwritten && (last.length+r.length < 32768 || !r.unwritten && last.length+r.length == 32768) {
				last.length += r.length
				continue
			}
		}
		t.runs[n] = r
		n++
	}
	t.n = n
}

// Cover [start,end) with written extents. Leave holes outside it sparse.
func (v *Volume) extCover(start, end uint64) fs.Result {
	x, t := &v.ext, &v.ext.tree
	if end > 1<<32 {
		return fs.TooLarge
	}
	i := 0
	for start < end {
		for i < t.n && t.runs[i].logical+t.runs[i].length <= start {
			i++
		}
		if i < t.n && t.runs[i].logical <= start {
			until := min(end, t.runs[i].logical+t.runs[i].length)
			if t.runs[i].unwritten {
				if r := v.extInitialize(i, start, until); r != fs.OK {
					return r
				}
			}
			start = until
			continue
		}
		goal, until := uint64(0), end
		if i > 0 {
			goal = t.runs[i-1].block + t.runs[i-1].length
		}
		if i < t.n {
			until = min(until, t.runs[i].logical)
		}
		block, n, r := v.extAlloc(goal, min(32768, until-start), false, false)
		if r != fs.OK {
			return r
		}
		v.zero(block*x.unit, n*x.unit, payload)
		if v.err != fs.OK {
			return v.err
		}
		if i > 0 && !t.runs[i-1].unwritten && block == goal && t.runs[i-1].logical+t.runs[i-1].length == start && t.runs[i-1].length+n <= 32768 {
			t.runs[i-1].length += n
		} else {
			if t.n == len(t.runs) {
				return fs.Unsupported
			}
			copy(t.runs[i+1:t.n+1], t.runs[i:t.n])
			t.runs[i] = extent{block: block, logical: start, length: n}
			i++
			t.n++
		}
		start += n
	}
	return fs.OK
}

func extMakeHeader(b []byte, count, depth int) {
	clear(b)
	put16(b, 0xf30a)
	put16(b[2:], uint16(count))
	put16(b[4:], uint16((len(b)-12)/12))
	put16(b[6:], uint16(depth))
}

func extEncode(b []byte, runs []extent) {
	extMakeHeader(b, len(runs), 0)
	for i, t := range runs {
		p := b[12+i*12:]
		put32(p, uint32(t.logical))
		put16(p[4:], uint16(t.length))
		if t.unwritten {
			p[5] |= 0x80
		}
		put16(p[6:], uint16(t.block>>32))
		put32(p[8:], uint32(t.block))
	}
}

func extEncodeLeaf(b []byte, runs []extent, seed uint32, checksum bool) {
	extEncode(b, runs)
	if checksum {
		// A 2 KiB block has eight bytes left after the last extent slot.
		// The checksum occupies the first four, as on 1 and 4 KiB media.
		end := 12 + 12*int(u16(b[4:]))
		put32(b[end:], crc(seed, b[:end]))
	}
}

func (v *Volume) extSaveTree(e *extInode, size, now uint64) fs.Result {
	x, t := &v.ext, &v.ext.tree
	t.coalesce()
	per := (int(x.unit) - 12) / 12
	need := 0
	if t.n > 4 {
		need = (t.n + per - 1) / per
	}
	if need > len(t.leaves) {
		return fs.Unsupported
	}
	for i := need; i < t.blocks; i++ {
		if r := v.extFree(t.leaves[i], 1, false, false); r != fs.OK {
			return r
		}
	}
	for i := t.blocks; i < need; i++ {
		id, _, r := v.extAlloc(0, 1, false, false)
		if r != fs.OK {
			return r
		}
		t.leaves[i] = id
	}
	root := e.raw[40:100]
	if need == 0 {
		extEncode(root, t.runs[:t.n])
	} else {
		extMakeHeader(root, need, 1)
		var buf [pageSize]byte
		for i, id := range t.leaves[:need] {
			b := buf[:x.unit]
			extEncodeLeaf(b, t.runs[i*per:min(t.n, (i+1)*per)], e.seed, x.csum)
			v.stage(id*x.unit, b, record)
			idx := root[12+i*12:]
			put32(idx, uint32(t.runs[i*per].logical))
			put32(idx[4:], uint32(id))
			put16(idx[8:], uint16(id>>32))
		}
	}
	total := uint64(need)
	for _, item := range t.runs[:t.n] {
		total += item.length
	}
	sectors := total * x.unit / sector
	put32(e.raw[28:], uint32(sectors))
	put16(e.raw[116:], uint16(sectors>>32))
	put32(e.raw[4:], uint32(size))
	put32(e.raw[108:], uint32(size>>32))
	e.times(now)
	v.extStore(e)
	return v.err
}

func (v *Volume) extWrite(f node, off uint64, data []byte, size, now uint64) fs.Result {
	var e extInode
	if r := v.extGet(f.id, &e, false); r != fs.OK {
		return r
	}
	if r := v.extLoadTree(&e); r != fs.OK {
		return r
	}
	unit := v.ext.unit
	if ceil(size, unit) > 1<<32 {
		return fs.TooLarge
	}
	if size < f.size {
		if r := v.extTrim(ceil(size, unit)); r != fs.OK {
			return r
		}
	}
	if len(data) > 0 {
		if r := v.extCover(off/unit, ceil(off+uint64(len(data)), unit)); r != fs.OK {
			return r
		}
	}
	for _, t := range v.ext.tree.runs[:v.ext.tree.n] {
		if t.unwritten {
			continue
		}
		start, end := t.logical*unit, (t.logical+t.length)*unit
		// A short final block must never leak its old suffix upon growth.
		if at := min(size, f.size); at%unit != 0 && at >= start && at < end && size != f.size {
			v.zero(t.block*unit+at-start, unit-at%unit, payload)
		}
		if off >= start && off < end && len(data) > 0 {
			n := min(uint64(len(data)), end-off)
			v.stage(t.block*unit+off-start, data[:n], payload)
			data, off = data[n:], off+n
		}
	}
	if len(data) != 0 {
		return fs.Corrupt
	}
	return v.extSaveTree(&e, size, now)
}

func (t *extTree) storage(i int) (uint64, uint64) {
	if i < t.n {
		return t.runs[i].block, t.runs[i].length
	}
	return t.leaves[i-t.n], 1
}

// Extents may be ordered in the logical file while still aliasing one
// another on disk. Verify the physical runs and their allocation bits
// before any data, directory or extent block can be changed.
func (v *Volume) extCheckStorage(t *extTree) fs.Result {
	x := &v.ext
	var m extMap
	for i := 0; i < t.n+t.blocks; i++ {
		block, n := t.storage(i)
		end := block + n
		for j := 0; j < i; j++ {
			other, size := t.storage(j)
			if block < other+size && other < end {
				return fs.Corrupt
			}
		}
		for block < end {
			if block < m.base || block >= m.base+m.limit {
				group := (block - x.first) / x.perGroup
				if r := v.extBitmap(&m, group, false); r != fs.OK {
					return r
				}
			}
			stop := min(m.base+m.limit, end)
			if firstClear(m.bits[:], block-m.base, stop-m.base) != stop-m.base {
				return fs.Corrupt
			}
			block = stop
		}
	}
	return fs.OK
}
