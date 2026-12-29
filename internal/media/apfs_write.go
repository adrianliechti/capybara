package media

import "github.com/adrianliechti/capybara/internal/fs"

func apTouch(b []byte, mtime, now uint64) {
	put64(b[24:], mtime)
	put64(b[32:], now)
	put32(b[64:], u32(b[64:])+1)
}

// Replace the inode's variable fields, keeping 8-byte alignment relative
// to the start of the field data. The fixed part is packed on disk.
func (c *apCatalog) setInode(id uint64, fixed, name, stream []byte) fs.Result {
	var k [8]byte
	var b [512]byte
	put64(k[:], id|apInodeRecord<<60)
	copy(b[:92], fixed)
	n, used := 1, (len(name)+8)&^7
	if stream != nil {
		n, used = 2, used+40
		put32(b[100:], 0x00282008)
	}
	put16(b[92:], uint16(n))
	put16(b[94:], uint16(used))
	put16(b[96:], 0x0204)
	put16(b[98:], uint16(len(name)+1))
	start := 96 + 4*n
	copy(b[start:], name)
	if stream != nil {
		copy(b[start+used-40:], stream)
	}
	i := c.find(id, apInodeRecord)
	if i < c.n && c.id(i) == u64(k[:]) {
		c.cut(i, i+1)
	}
	return c.insert(i, k[:], b[:start+used])
}

func (v *Volume) apLink(parent, id uint64, name []byte, dir bool, now uint64) fs.Result {
	hash, r := v.apHash(name)
	if r != fs.OK {
		return r
	}
	c := &v.ap.edit.files
	var key [13 + fs.HostName]byte
	var val [18]byte
	put64(key[:], parent|apDirectoryRecord<<60)
	put32(key[8:], hash)
	copy(key[12:], name)
	put64(val[:], id)
	put64(val[8:], now)
	put16(val[16:], 8)
	if dir {
		put16(val[16:], 4)
	}
	i := c.find(parent, apDirectoryRecord)
	for i < c.n && c.id(i) == u64(key[:]) {
		k, _ := c.item(i)
		if u32(k[8:])>>10 >= hash>>10 {
			break
		}
		i++
	}
	if r = c.insert(i, key[:len(name)+13], val[:]); r != fs.OK {
		return r
	}
	b := c.inode(parent)
	put32(b[56:], u32(b[56:])+1)
	apTouch(b, now, now)
	return fs.OK
}

func (c *apCatalog) unlink(parent, id, now uint64) fs.Result {
	for i := c.find(parent, apDirectoryRecord); i < c.n && c.id(i) == parent|apDirectoryRecord<<60; i++ {
		_, val := c.item(i)
		if u64(val) == id {
			c.cut(i, i+1)
			b := c.inode(parent)
			put32(b[56:], u32(b[56:])-1)
			apTouch(b, now, now)
			return fs.OK
		}
	}
	return fs.Corrupt
}

func (v *Volume) apCreate(parent node, name []byte, dir bool, mode, now uint64) (node, fs.Result) {
	if r := v.apBegin(now); r != fs.OK {
		return node{}, r
	}
	e := &v.ap.edit
	p := e.files.inode(parent.id)
	id := u64(e.vol[176:])
	put64(e.vol[176:], id+1)
	var b [92]byte
	put64(b[:], parent.id)
	put64(b[8:], id)
	put64(b[16:], now)
	put64(b[40:], now)
	put64(b[48:], 0x8000)
	put32(b[60:], u32(p[60:]))
	copy(b[72:80], p[72:80])
	f := node{id: id, streamID: id, mode: mode, modified: now}
	count := e.vol[184:]
	if dir {
		f.mode |= fs.HostDir
		count = e.vol[192:]
		put16(b[80:], 0040000|uint16(mode))
	} else {
		put16(b[80:], 0100000|uint16(mode))
		put32(b[56:], 1)
	}
	apTouch(b[:], now, now)
	put64(count, u64(count)+1)
	if r := e.files.setInode(id, b[:], name, nil); r != fs.OK {
		return node{}, r
	}
	return f, v.apLink(parent.id, id, name, dir, now)
}

func (v *Volume) apRemove(d, f node, now uint64) fs.Result {
	if r := v.apBegin(now); r != fs.OK {
		return r
	}
	e := &v.ap.edit
	c := &e.files
	if r := c.unlink(d.id, f.id, now); r != fs.OK {
		return r
	}
	start := c.find(f.id, apInodeRecord)
	stop := start
	for stop < c.n && c.id(stop)&apMask == f.id {
		k, b := c.item(stop)
		if u64(k)>>60 == apExtentRecord {
			if r := v.apRetire(u64(b[8:]), u64(b)/pageSize); r != fs.OK {
				return r
			}
		}
		stop++
	}
	c.cut(start, stop)
	count := e.vol[184:]
	if f.dir() {
		count = e.vol[192:]
	}
	put64(count, u64(count)-1)
	return fs.OK
}

func (v *Volume) apRename(src, f, dst node, name []byte, now uint64) fs.Result {
	if r := v.apBegin(now); r != fs.OK {
		return r
	}
	c := &v.ap.edit.files
	if r := c.unlink(src.id, f.id, now); r != fs.OK {
		return r
	}
	b := c.inode(f.id)
	_, stream, r := apFields(b)
	if r != fs.OK {
		return r
	}
	put64(b, dst.id)
	apTouch(b, u64(b[24:]), now)
	if r = c.setInode(f.id, b, name, stream); r != fs.OK {
		return r
	}
	return v.apLink(dst.id, f.id, name, f.dir(), now)
}

func (v *Volume) apAttrs(f node, mode, mtime, now uint64) fs.Result {
	if r := v.apBegin(now); r != fs.OK {
		return r
	}
	b := v.ap.edit.files.inode(f.id)
	put16(b[80:], u16(b[80:])&^0777|uint16(mode&0777))
	apTouch(b, mtime, now)
	return fs.OK
}

func (e *apEdit) appendRun(at, n uint64) fs.Result {
	if n == 0 {
		return fs.OK
	}
	if e.nref > 0 {
		last := &e.refs[e.nref-1]
		if last.at+last.blocks == at {
			last.blocks += n
			return fs.OK
		}
	}
	if e.nref == len(e.refs) {
		return fs.TooLarge
	}
	e.refs[e.nref] = apRef{at: at, blocks: n}
	e.nref++
	return fs.OK
}

// Share the unchanged prefix and suffix with the preceding checkpoint.
// Only blocks intersecting a write, an extension or a partial truncation
// need fresh storage. Never expose bytes beyond the old EOF on regrowth.
func (v *Volume) apWrite(f node, off uint64, data []byte, size, now uint64) fs.Result {
	onlyWrite := !v.ap.edit.active
	if r := v.apBegin(now); r != fs.OK {
		return r
	}
	e := &v.ap.edit
	c := &e.files
	inode := c.inode(f.id)
	name, prior, r := apFields(inode)
	if r != fs.OK {
		return r
	}
	blocks := ceil(size, pageSize)
	first, last := off/pageSize, ceil(off+uint64(len(data)), pageSize)
	if len(data) == 0 {
		first, last = size/pageSize, blocks
	}
	if size > f.size {
		first = min(first, f.size/pageSize)
		last = blocks
	}
	if last-first > uint64(len(v.pages)) {
		return fs.TooLarge
	}
	var allocated [len(v.pages)]zone
	runCount := 0
	if first < last {
		runCount, r = v.apDataRuns(last-first, allocated[:])
		if r != fs.OK {
			return r
		}
		var b [pageSize]byte
		run, at := 0, allocated[0].first
		for i := first; i < last; i++ {
			if at == allocated[run].end {
				run++
				at = allocated[run].first
			}
			dst := at * pageSize
			at++
			pos := i * pageSize
			if pos >= off && pos+pageSize <= off+uint64(len(data)) {
				v.stage(dst, data[pos-off:pos-off+pageSize], payload)
				if v.err != fs.OK {
					return v.err
				}
				continue
			}
			clear(b[:])
			if pos < f.size && (pos < off || off+uint64(len(data)) < min(pos+pageSize, size)) {
				if r = v.apRead(f, pos, b[:min(f.size, size, pos+pageSize)-pos]); r != fs.OK {
					return r
				}
			}
			from, to := max(pos, off), min(pos+pageSize, off+uint64(len(data)))
			if from < to {
				copy(b[from-pos:], data[from-off:to-off])
			}
			v.stage(dst, b[:], payload)
			if v.err != fs.OK {
				return v.err
			}
		}
	}
	if onlyWrite && size == f.size && prior != nil && len(data) != 0 && runCount == 1 {
		if done, r := v.apReplace(f.id, first, last, allocated[0].first, now, uint64(len(data)), inode, prior); done || r != fs.OK {
			return r
		}
	}
	// Reuse scratch references in logical order for the new run list.
	e.nref = 0
	start := c.find(f.id, 6)
	stop := start
	for stop < c.n && c.id(stop)&apMask == f.id {
		k, b := c.item(stop)
		stop++
		if u64(k)>>60 != apExtentRecord {
			continue
		}
		logical, at, n := u64(k[8:])/pageSize, u64(b[8:]), u64(b)/pageSize
		end := logical + n
		if logical < first {
			if r = e.appendRun(at, min(end, first)-logical); r != fs.OK {
				return r
			}
		}
		left, right := max(first, logical), min(end, last)
		if end > blocks {
			left = min(left, max(blocks, logical))
			right = end
		}
		if left < right {
			if r = v.apRetire(at+left-logical, right-left); r != fs.OK {
				return r
			}
		}
	}
	for _, run := range allocated[:runCount] {
		if r = e.appendRun(run.first, run.end-run.first); r != fs.OK {
			return r
		}
	}
	if last < blocks {
		for i := start; i < stop; i++ {
			k, b := c.item(i)
			if u64(k)>>60 != apExtentRecord {
				continue
			}
			logical := u64(k[8:]) / pageSize
			a, z := max(last, logical), min(blocks, logical+u64(b)/pageSize)
			if a < z {
				if r = e.appendRun(u64(b[8:])+a-logical, z-a); r != fs.OK {
					return r
				}
			}
		}
	}
	apTouch(inode, now, now)
	if size == 0 {
		c.cut(start, stop)
		return c.setInode(f.id, inode, name, nil)
	}
	var stream [40]byte
	copy(stream[:], prior)
	put64(stream[:], size)
	put64(stream[8:], blocks*pageSize)
	put64(stream[24:], u64(stream[24:])+uint64(len(data)))
	var k [16]byte
	var val [24]byte
	existing := 0
	if prior == nil {
		if r = c.setInode(f.id, inode, name, stream[:]); r != fs.OK {
			return r
		}
		put64(k[:], 6<<60|f.id)
		put32(val[:], 1)
		if r = c.insert(start, k[:8], val[:4]); r != fs.OK {
			return r
		}
	} else {
		// The stream and existing extent records have fixed lengths.
		// Reuse their storage and grow or shrink the slot list only by
		// the number of runs that actually changed.
		copy(prior, stream[:])
		existing = stop - start - 1
		if existing > e.nref {
			c.cut(start+1+e.nref, stop)
		}
	}
	put64(k[:], apExtentRecord<<60|f.id)
	pos := uint64(0)
	for i, ref := range e.refs[:e.nref] {
		if i < existing {
			key, b := c.item(start + i + 1)
			put64(key[8:], pos)
			put64(b, ref.blocks*pageSize)
			put64(b[8:], ref.at)
		} else {
			put64(k[8:], pos)
			put64(val[:], ref.blocks*pageSize)
			put64(val[8:], ref.at)
			if r = c.insert(start+i+1, k[:], val[:]); r != fs.OK {
				return r
			}
		}
		pos += ref.blocks * pageSize
	}
	return fs.OK
}
