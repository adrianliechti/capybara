package media

import "github.com/adrianliechti/capybara/internal/fs"

// An indexed directory has a fake dot-dot record covering the root table.
// Its first entry contains the limit and count in place of a lower bound.
// Only the occupied prefix and the tail participate in the checksum.
func (v *Volume) extSaveIndex(e *extInode, at uint64, b []byte, off int) {
	if v.ext.csum {
		count := int(u16(b[off+2:]))
		sum := v.ext.sum(e.seed, b[:off+8*count])
		end := len(b) - 8
		put32(b[end+4:], crcNumber(crc(sum, b[end:end+4]), 0))
	}
	v.stage(at, b, directory)
}

type extName struct {
	hash      uint32
	pos, size uint16
}

// Pack a leaf from whole directory records, keeping the file type and
// original spelling. Only the final record takes the free space.
func (v *Volume) extPackDir(e *extInode, at uint64, src []byte, names []extName) {
	var page [pageSize]byte
	dst := page[:v.extDirSize()]
	if len(names) == 0 {
		put16(dst[4:], uint16(len(dst)))
	}
	for i, n := range names {
		size := int(n.size)
		if size > len(dst) || int(n.pos)+size > len(src) {
			v.fail(fs.Corrupt)
			return
		}
		raw := src[n.pos:]
		copy(dst, raw[:8+int(raw[6])])
		if i+1 == len(names) {
			size = len(dst)
		}
		put16(dst[4:], uint16(size))
		dst = dst[size:]
	}
	v.extSaveDir(e, at, page[:v.ext.unit])
}

// Edit a leaf selected by the htree. A full leaf splits at a boundary
// between different hashes. A tree that would require another index level
// or a hash collision continuation stays intact.
func (v *Volume) extIndexedLink(e *extInode, name []byte, f node, add bool, now uint64) fs.Result {
	x := &v.ext
	var root [pageSize]byte
	b := root[:x.unit]
	rootAt, _, r := v.extDirBlock(e, 0, b)
	if r != fs.OK {
		return r
	}
	if b[28] > 2 || b[30] != 0 || b[31] != 0 {
		return fs.Unsupported
	}
	table := b[32:]
	count, limit := int(u16(table[2:])), int(u16(table))
	if uint64(count+1) != e.size()/x.unit {
		return fs.Corrupt
	}
	hash := x.dirHash(b[28], name)
	index := 0
	var seen [pageSize / 8]bool
	for i := 0; i < count; i++ {
		p := table[8*i:]
		child := int(u32(p[4:]))
		if child == 0 || child > count || seen[child] {
			return fs.Corrupt
		}
		seen[child] = true
		if i > 0 {
			if u32(p)&1 != 0 {
				return fs.Unsupported
			}
			if u32(p) <= hash {
				index = i
			}
		}
	}
	lower, upper := uint32(0), ^uint32(0)
	if index != 0 {
		lower = u32(table[index*8:])
	}
	if index+1 < count {
		upper = u32(table[(index+1)*8:])
	}
	var data [pageSize + 264]byte
	logical := uint64(u32(table[index*8+4:]))
	at, leaf, r := v.extDirBlock(e, logical, data[:x.unit])
	if r != fs.OK {
		return r
	}
	if leaf == nil {
		return fs.Corrupt
	}
	// A live directory record occupies at least twelve bytes. Reserve
	// room for one more, with the longest possible new filename.
	var entries [pageSize/12 + 1]extName
	n, total := 0, 0
	removed := false
	if add {
		total = (8 + len(name) + 3) &^ 3
		extDirEntry(data[x.unit:x.unit+uint64(total)], name, f.id, f.dir())
		entries[0] = extName{hash, uint16(x.unit), uint16(total)}
		n++
	}
	for pos := 0; pos < len(leaf); {
		p := leaf[pos:]
		size, key := extEntry(p)
		if size == 0 {
			return fs.Corrupt
		}
		if u32(p) != 0 {
			value := x.dirHash(b[28], key)
			if value < lower || value >= upper {
				return fs.Corrupt
			}
			if string(key) == string(name) {
				if add || removed || uint64(u32(p)) != f.id {
					return fs.Corrupt
				}
				removed = true
			} else {
				live := (8 + len(key) + 3) &^ 3
				entries[n] = extName{value, uint16(pos), uint16(live)}
				total += live
				n++
			}
		}
		pos += size
	}
	if !add && !removed {
		return fs.Corrupt
	}
	if total <= len(leaf) {
		v.extPackDir(e, at, data[:], entries[:n])
		v.extStore(e)
		return v.err
	}
	if count == limit {
		return fs.Unsupported
	}
	for i := 1; i < n; i++ {
		entry := entries[i]
		j := i
		for j > 0 && entries[j-1].hash > entry.hash {
			entries[j] = entries[j-1]
			j--
		}
		entries[j] = entry
	}
	cut, weight := 0, 0
	for i := 1; i < n; i++ {
		weight += int(entries[i-1].size)
		if weight >= total/2 && weight <= len(leaf) && entries[i-1].hash < entries[i].hash {
			cut = i
			break
		}
	}
	if cut == 0 {
		return fs.Unsupported
	}
	end := e.size() / x.unit
	if r := v.extCover(end, end+1); r != fs.OK {
		return r
	}
	if r := v.extSaveTree(e, e.size()+x.unit, now); r != fs.OK {
		return r
	}
	block, r := v.extBlock(e, end)
	if r != fs.OK || block == 0 {
		return fs.Corrupt
	}
	v.extPackDir(e, at, data[:], entries[:cut])
	v.extPackDir(e, block*x.unit, data[:], entries[cut:n])
	slot := (index + 1) * 8
	copy(table[slot+8:(count+1)*8], table[slot:count*8])
	put32(table[slot:], entries[cut].hash)
	put32(table[slot+4:], uint32(end))
	put16(table[2:], uint16(count+1))
	v.extSaveIndex(e, rootAt, b, 32)
	return v.err
}
