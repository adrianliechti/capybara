package media

import "github.com/adrianliechti/capybara/internal/fs"

// The dot entries and leaf checksum depend on the owning inode
// and logical block number as well as the bytes of the physical page.
type extDirProof struct {
	revision, at, id, logical uint64
	seed                      uint32
}

// Each directory block has its own last record and, when metadata_csum
// is enabled, a 12-byte pseudo-entry containing the leaf checksum.
func (v *Volume) extDirBlock(e *extInode, i uint64, b []byte) (uint64, []byte, fs.Result) {
	id, r := v.extBlock(e, i)
	if r != fs.OK {
		return 0, nil, r
	}
	if id == 0 {
		return 0, nil, fs.Corrupt
	}
	at := id * v.ext.unit
	if !v.read(at, b) {
		return 0, nil, v.err
	}
	if e.flags()&extIndex != 0 && (i == 0 || u32(b) == 0 && int(u16(b[4:])) == len(b) && (v.ext.csum || u16(b[8:]) != 0)) {
		// Enumerate leaves by file offset, without following hash pointers.
		// Index nodes use a different checksum and footer from leaves.
		return at, nil, v.extCheckIndex(e, b, i == 0)
	}
	p := v.cached(at &^ (pageSize - 1))
	proof := &v.ext.checkedDirs[id%uint64(len(v.ext.checkedDirs))]
	if p != nil && proof.revision == p.revision && proof.at == at && proof.id == e.id && proof.logical == i && proof.seed == e.seed {
		return at, b[:v.extDirSize()], fs.OK
	}
	if v.ext.csum {
		end := len(b) - 12
		if u32(b[end:]) != 0 || u32(b[end+4:]) != 0xde00000c || u32(b[end+8:]) != v.ext.sum(e.seed, b[:end]) {
			return 0, nil, fs.BadData
		}
		b = b[:end]
	}
	for pos := 0; pos < len(b); {
		p := b[pos:]
		n, name := extEntry(p)
		if n == 0 {
			return 0, nil, fs.Corrupt
		}
		child := uint64(u32(p))
		if child > v.ext.inodes || child != 0 && (len(name) == 0 || p[7] > 7) {
			return 0, nil, fs.Corrupt
		}
		if child != 0 {
			for _, c := range name {
				if c == 0 || c == '/' {
					return 0, nil, fs.Corrupt
				}
			}
			if (string(name) == "." || string(name) == "..") && p[7] != 0 && p[7] != 2 {
				return 0, nil, fs.Corrupt
			}
			if string(name) == ".." && (e.id == extRoot) != (child == e.id) {
				return 0, nil, fs.Corrupt
			}
			if (child == e.id || child == extRoot) && string(name) != "." && string(name) != ".." {
				return 0, nil, fs.Corrupt
			}
		}
		if i == 0 && pos == 0 && (child != e.id || n != 12 || string(name) != ".") ||
			i == 0 && pos == 12 && (child == 0 || string(name) != "..") ||
			child != 0 && (string(name) == "." && (i != 0 || pos != 0) || string(name) == ".." && (i != 0 || pos != 12)) {
			return 0, nil, fs.Corrupt
		}
		pos += n
	}
	if p != nil {
		*proof = extDirProof{p.revision, at, e.id, i, e.seed}
	}
	return at, b, fs.OK
}

func extEntry(b []byte) (int, []byte) {
	if len(b) < 8 {
		return 0, nil
	}
	n := int(u16(b[4:]))
	if n < 12 || n%4 != 0 || n > len(b) || int(b[6]) > n-8 {
		return 0, nil
	}
	return n, b[8 : 8+int(b[6])]
}

func (v *Volume) extScan(d node, q *query) fs.Result {
	var e, child extInode
	if r := v.extGet(d.id, &e, false); r != fs.OK {
		return r
	}
	if !e.dir() || e.size() == 0 || e.size()%v.ext.unit != 0 || e.size() > v.bytes {
		return fs.Corrupt
	}
	if e.flags()&(extInline|0x800) != 0 {
		return fs.Unsupported
	}
	var buf [pageSize]byte
	for i := range e.size() / v.ext.unit {
		_, b, r := v.extDirBlock(&e, i, buf[:v.ext.unit])
		if r != fs.OK {
			return r
		}
		for len(b) > 0 {
			n, name := extEntry(b)
			if n == 0 {
				return fs.Corrupt
			}
			id, typ := uint64(u32(b)), b[7]
			b = b[n:]
			if id == 0 || string(name) == "." || string(name) == ".." {
				continue
			}
			if q.empty {
				return fs.NotEmpty
			}
			if !v.match(q, name) {
				continue
			}
			if r := v.extGet(id, &child, false); r != fs.OK {
				return r
			}
			mode := u16(child.raw[:]) & 0xf000
			if typ != 0 && (mode == 0x8000 && typ != 1 || mode == 0x4000 && typ != 2) {
				return fs.Corrupt
			}
			if mode != 0x8000 && mode != 0x4000 || child.flags()&(extInline|0x800|4) != 0 {
				if len(q.name) > 0 {
					return fs.Unsupported
				}
				continue
			}
			if child.size() > 1<<32*v.ext.unit {
				return fs.Corrupt
			}
			// Give a visitor a stable slice on the mount, independent
			// of our local copy of the directory block.
			n = copy(v.entry.Name[:], name)
			if v.visit(q, v.entry.Name[:n], child.node()) {
				return fs.OK
			}
		}
	}
	return fs.OK
}

func extDirEntry(b []byte, name []byte, id uint64, dir bool) {
	clear(b)
	put32(b, uint32(id))
	put16(b[4:], uint16(len(b)))
	b[6], b[7] = byte(len(name)), 1
	if dir {
		b[7] = 2
	}
	copy(b[8:], name)
}

func (v *Volume) extSaveDir(e *extInode, at uint64, b []byte) {
	if v.ext.csum {
		end := len(b) - 12
		put32(b[end:], 0)
		put32(b[end+4:], 0xde00000c)
		put32(b[end+8:], v.ext.sum(e.seed, b[:end]))
	}
	v.stage(at, b, directory)
}

func (v *Volume) extDirSize() int {
	if v.ext.csum {
		return int(v.ext.unit) - 12
	}
	return int(v.ext.unit)
}

// Insertion splits a record's unused tail. Removal merges it back into
// the previous record in that block. Indexed directories use the hash
// of the name to select the leaf instead.
func (v *Volume) extLink(d node, name []byte, f node, add bool, now uint64) fs.Result {
	var e extInode
	if r := v.extGet(d.id, &e, false); r != fs.OK {
		return r
	}
	if r := v.extLoadTree(&e); r != fs.OK {
		return r
	}
	if f.dir() {
		links := u16(e.raw[26:])
		if links < 2 || add && links >= 65000 || !add && links == 2 {
			return fs.Unsupported
		}
		if add {
			links++
		} else {
			links--
		}
		put16(e.raw[26:], links)
	}
	e.times(now)
	if e.flags()&extIndex != 0 {
		return v.extIndexedLink(&e, name, f, add, now)
	}
	var buf [pageSize]byte
	page := buf[:v.ext.unit]
	need := (8 + len(name) + 3) &^ 3
	for i := range e.size() / v.ext.unit {
		at, b, r := v.extDirBlock(&e, i, page)
		if r != fs.OK {
			return r
		}
		prev := -1
		for pos := 0; pos < len(b); {
			p := b[pos:]
			n, existing := extEntry(p)
			if n == 0 {
				return fs.Corrupt
			}
			live := 0
			if u32(p) != 0 {
				live = (8 + len(existing) + 3) &^ 3
			}
			if add && live+need <= n {
				if live > 0 {
					put16(p[4:], uint16(live))
				}
				extDirEntry(p[live:n], name, f.id, f.dir())
			} else if !add && uint64(u32(p)) == f.id && string(existing) == string(name) {
				if prev >= 0 {
					put16(b[prev+4:], uint16(pos+n-prev))
				}
				put32(p, 0)
			} else {
				prev, pos = pos, pos+n
				continue
			}
			v.extSaveDir(&e, at, page)
			v.extStore(&e)
			return v.err
		}
	}
	if !add {
		return fs.NotFound
	}
	if r := v.extLoadTree(&e); r != fs.OK {
		return r
	}
	end := e.size() / v.ext.unit
	if r := v.extCover(end, end+1); r != fs.OK {
		return r
	}
	if r := v.extSaveTree(&e, e.size()+v.ext.unit, now); r != fs.OK {
		return r
	}
	id, r := v.extBlock(&e, end)
	if r != fs.OK || id == 0 {
		return fs.Corrupt
	}
	extDirEntry(page[:v.extDirSize()], name, f.id, f.dir())
	v.extSaveDir(&e, id*v.ext.unit, page)
	return v.err
}

func (v *Volume) extCreate(d node, name []byte, dir bool, mode, now uint64) (node, fs.Result) {
	var e extInode
	id, _, r := v.extAlloc(d.id, 1, true, dir)
	if r != fs.OK {
		return node{}, r
	}
	if r = v.extGet(id, &e, true); r != fs.OK {
		return node{}, r
	}
	put16(e.raw[:], 0100000|uint16(mode))
	put16(e.raw[26:], 1)
	put32(e.raw[32:], extExtents)
	e.setTime(8, 140, now)
	if u16(e.raw[128:]) >= 20 {
		e.setTime(144, 148, now)
	}
	extMakeHeader(e.raw[40:100], 0, 0)
	e.times(now)
	if dir {
		put16(e.raw[:], 0040000|uint16(mode))
		put16(e.raw[26:], 2)
		if r = v.extLoadTree(&e); r != fs.OK {
			return node{}, r
		}
		if r = v.extCover(0, 1); r != fs.OK {
			return node{}, r
		}
		if r = v.extSaveTree(&e, v.ext.unit, now); r != fs.OK {
			return node{}, r
		}
		var buf [pageSize]byte
		extDirEntry(buf[:12], []byte("."), id, true)
		extDirEntry(buf[12:v.extDirSize()], []byte(".."), d.id, true)
		v.extSaveDir(&e, v.ext.tree.runs[0].block*v.ext.unit, buf[:v.ext.unit])
	} else {
		v.extStore(&e)
	}
	f := e.node()
	return f, v.extLink(d, name, f, true, now)
}

func (v *Volume) extRemove(d node, name []byte, f node, now uint64) fs.Result {
	var e extInode
	if r := v.extGet(f.id, &e, false); r != fs.OK {
		return r
	}
	if f.dir() {
		if u16(e.raw[26:]) != 2 {
			return fs.Unsupported
		}
		var head [pageSize]byte
		if _, _, r := v.extDirBlock(&e, 0, head[:v.ext.unit]); r != fs.OK {
			return r
		}
		if uint64(u32(head[12:])) != d.id {
			return fs.Corrupt
		}
	}
	if r := v.extLink(d, name, f, false, now); r != fs.OK {
		return r
	}
	if n := u16(e.raw[26:]); !f.dir() && n > 1 {
		put16(e.raw[26:], n-1)
		v.extStore(&e)
		return v.err
	}
	if r := v.extLoadTree(&e); r != fs.OK {
		return r
	}
	if r := v.extTrim(0); r != fs.OK {
		return r
	}
	put16(e.raw[26:], 0)
	put32(e.raw[20:], uint32(now/1e9))
	if r := v.extSaveTree(&e, 0, now); r != fs.OK {
		return r
	}
	return v.extFree(f.id, 1, true, f.dir())
}

func (v *Volume) extRename(src node, old []byte, f, dst node, name []byte, now uint64) fs.Result {
	if r := v.extLink(src, old, f, false, now); r != fs.OK {
		return r
	}
	if r := v.extLink(dst, name, f, true, now); r != fs.OK {
		return r
	}
	var e extInode
	if r := v.extGet(f.id, &e, false); r != fs.OK {
		return r
	}
	if f.dir() && src.id != dst.id {
		if r := v.extLoadTree(&e); r != fs.OK {
			return r
		}
		var buf [pageSize]byte
		at, b, r := v.extDirBlock(&e, 0, buf[:v.ext.unit])
		if r != fs.OK {
			return r
		}
		if uint64(u32(buf[12:])) != src.id {
			return fs.Corrupt
		}
		put32(buf[12:], uint32(dst.id))
		if b == nil {
			v.extSaveIndex(&e, at, buf[:v.ext.unit], 32)
		} else {
			v.extSaveDir(&e, at, buf[:v.ext.unit])
		}
	}
	e.setTime(12, 132, now)
	v.extStore(&e)
	return v.err
}

func (v *Volume) extCheckIndex(e *extInode, b []byte, root bool) fs.Result {
	off := 8
	if root {
		if uint64(u32(b)) != e.id || u16(b[4:]) != 12 || b[6] != 1 || b[8] != '.' || u32(b[12:]) == 0 || int(u16(b[16:])) != len(b)-12 ||
			b[7] != 2 || b[19] != 2 || uint64(u32(b[12:])) > v.ext.inodes || (e.id == extRoot) != (uint64(u32(b[12:])) == e.id) ||
			b[18] != 2 || string(b[20:22]) != ".." || u32(b[24:]) != 0 || b[29] != 8 || b[30] > 2 {
			return fs.Corrupt
		}
		off = 32
	}
	limit, count := int(u16(b[off:])), int(u16(b[off+2:]))
	end := off + limit*8
	if count == 0 || count > limit || end > len(b) || !v.ext.csum && end != len(b) {
		return fs.Corrupt
	}
	for i := 0; i < count; i++ {
		slot := off + 8*i
		child := uint64(u32(b[slot+4:]))
		if child == 0 || child >= e.size()/v.ext.unit || i > 1 && u32(b[slot:]) < u32(b[slot-8:]) {
			return fs.Corrupt
		}
	}
	if v.ext.csum {
		if end+8 != len(b) {
			return fs.Corrupt
		}
		sum := v.ext.sum(e.seed, b[:off+8*count])
		if u32(b[end+4:]) != crcNumber(crc(sum, b[end:end+4]), 0) {
			return fs.BadData
		}
	}
	return fs.OK
}
