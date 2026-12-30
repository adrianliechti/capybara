package media

import "github.com/adrianliechti/capybara/internal/fs"

// A bounded, sorted working copy of ordinary file-tree records. The
// offsets remain valid when records move or get replaced in an edit.
type apSlot struct {
	at       uint32
	key, val uint16
}
type apCatalog struct {
	data    [232 << 10]byte
	slots   [4096]apSlot
	n, used int
}

func (c *apCatalog) item(i int) ([]byte, []byte) {
	s := c.slots[i]
	a, b := int(s.at), int(s.at)+int(s.key)
	return c.data[a:b], c.data[b : b+int(s.val)]
}

func (c *apCatalog) id(i int) uint64 {
	k, _ := c.item(i)
	return u64(k)
}

// APFS sorts by the low 60 bits first, then the record kind. Only
// directories and file extents have a suffix in this subset.
func apBefore(a, b []byte) bool {
	x, y := u64(a), u64(b)
	if x&apMask != y&apMask {
		return x&apMask < y&apMask
	}
	if x != y {
		return x < y
	}
	switch x >> 60 {
	case apDirectoryRecord:
		return u32(a[8:])>>10 < u32(b[8:])>>10
	case apExtentRecord:
		return u64(a[8:]) < u64(b[8:])
	}
	return false
}

func (c *apCatalog) find(id, kind uint64) int {
	lo, hi := 0, c.n
	for lo < hi {
		mid := (lo + hi) / 2
		key := c.id(mid)
		if key&apMask < id || key&apMask == id && key>>60 < kind {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

func (c *apCatalog) inode(id uint64) []byte {
	i := c.find(id, apInodeRecord)
	if i == c.n || c.id(i) != id|apInodeRecord<<60 {
		return nil
	}
	_, val := c.item(i)
	return val
}

func (c *apCatalog) cut(first, end int) {
	copy(c.slots[first:], c.slots[end:c.n])
	c.n -= end - first
}

func (c *apCatalog) insert(i int, k, b []byte) fs.Result {
	if c.n == len(c.slots) || c.used+len(k)+len(b) > len(c.data) {
		return fs.TooLarge
	}
	if i > 0 {
		prev, _ := c.item(i - 1)
		if !apBefore(prev, k) {
			return fs.Unsupported
		}
	}
	if i < c.n {
		next, _ := c.item(i)
		if !apBefore(k, next) {
			return fs.Unsupported
		}
	}
	copy(c.slots[i+1:c.n+1], c.slots[i:c.n])
	c.slots[i] = apSlot{uint32(c.used), uint16(len(k)), uint16(len(b))}
	c.used += copy(c.data[c.used:], k)
	c.used += copy(c.data[c.used:], b)
	c.n++
	return fs.OK
}

// Directory hashes use the low 22 bits of CRC-32C over the normalized
// UTF-32LE spelling. Restrict edits to ASCII until normalization and case
// folding are available for the volume's exact Unicode version.
func (v *Volume) apHash(name []byte) (uint32, fs.Result) {
	h := ^uint32(0)
	if !validName(name) {
		return 0, fs.BadName
	}
	for _, ch := range name {
		if ch >= 128 {
			return 0, fs.Unsupported
		}
		if v.ap.flags&1 != 0 && ch >= 'A' && ch <= 'Z' {
			ch += 32
		}
		h = crcNumber(h, uint32(ch))
	}
	return h<<10 | uint32(len(name)+1), fs.OK
}

// Every writable inode has just a name and, for nonempty files, a
// private data stream. Preserve the remaining fixed fields verbatim.
func apFields(b []byte) (name, stream []byte, r fs.Result) {
	if len(b) < 100 || u64(b[48:]) != 0x8000 || u32(b[68:]) != 0 || u16(b[80:])&07000 != 0 ||
		u16(b[82:]) != 0 || u64(b[84:]) != 0 || u64(b[8:]) == 0 {
		return nil, nil, fs.Unsupported
	}
	n := int(u16(b[92:]))
	if n != 1 && n != 2 || len(b) != 96+4*n+int(u16(b[94:])) || u16(b[96:]) != 0x0204 {
		return nil, nil, fs.Unsupported
	}
	start, count := 96+4*n, int(u16(b[98:]))
	end := start + ((count + 7) &^ 7)
	if count < 2 || end > len(b) || b[start+count-1] != 0 {
		return nil, nil, fs.Corrupt
	}
	name = b[start : start+count-1]
	if n == 2 {
		if len(b) != end+40 || u32(b[100:]) != 0x00282008 || u64(b[end+16:]) != 0 {
			return nil, nil, fs.Unsupported
		}
		stream = b[end:]
	} else if end != len(b) {
		return nil, nil, fs.Corrupt
	}
	return name, stream, fs.OK
}

func (v *Volume) apRecord(k, b []byte) fs.Result {
	id := u64(k) & apMask
	if id == 0 || id >= u64(v.ap.edit.vol[176:]) || id > 3 && id < 16 {
		return fs.Corrupt
	}
	switch u64(k) >> 60 {
	case apInodeRecord:
		if len(k) != 8 {
			return fs.Corrupt
		}
		if _, _, r := apFields(b); r != fs.OK {
			return r
		}
		if u64(b[8:]) != id {
			return fs.Unsupported
		}
	case apXattrRecord:
		// macOS can add this inline record to files and directories,
		// including the root. Preserve the entire key and value verbatim.
		// Other names, flags and data streams require separate validation.
		const name = "com.apple.provenance\x00"
		const embedded = 2
		const size = 11
		if id == 1 || id == 3 || len(k) != 10+len(name) || int(u16(k[8:])) != len(name) || string(k[10:]) != name ||
			len(b) != 4+size || u16(b) != embedded || u16(b[2:]) != size {
			return fs.Unsupported
		}
	case 6:
		if len(k) != 8 || len(b) != 4 || u32(b) != 1 {
			return fs.Unsupported
		}
	case apExtentRecord:
		if len(k) != 16 || len(b) != 24 || u64(b)>>56 != 0 || u64(b[16:]) != 0 || u64(b[8:]) == 0 {
			return fs.Unsupported
		}
	case apDirectoryRecord:
		name, r := v.apName(k)
		if r != fs.OK {
			return r
		}
		hash, r := v.apHash(name)
		if r != fs.OK {
			return r
		}
		if u32(k[8:]) != hash || len(b) != 18 || u16(b[16:]) != 4 && u16(b[16:]) != 8 {
			return fs.Unsupported
		}
	default:
		return fs.Unsupported
	}
	c := &v.ap.edit.files
	return c.insert(c.n, k, b)
}

type apRef struct {
	at, blocks, owner uint64
}

// File records arrive in logical order. A fragmented file can have
// thousands of extents in arbitrary physical order. Radix sort small
// indices, then move each reference once, avoiding quadratic shifts.
func (e *apEdit) sortRefs() {
	var a, b [len(e.refs)]uint16
	src, dst := a[:e.nref], b[:e.nref]
	var varying uint64
	for i, ref := range e.refs[:e.nref] {
		src[i] = uint16(i)
		varying |= ref.at ^ e.refs[0].at
	}
	for shift := uint(0); varying != 0; shift, varying = shift+8, varying>>8 {
		if byte(varying) == 0 {
			continue
		}
		var count [256]uint16
		for _, i := range src {
			count[byte(e.refs[i].at>>shift)]++
		}
		var offset uint16
		for i, n := range count {
			count[i], offset = offset, offset+n
		}
		for _, i := range src {
			bucket := byte(e.refs[i].at >> shift)
			dst[count[bucket]] = i
			count[bucket]++
		}
		src, dst = dst, src
	}
	for i, next := range src {
		if int(next) == i {
			continue
		}
		first, j := e.refs[i], uint16(i)
		for src[j] != uint16(i) {
			next = src[j]
			e.refs[j], src[j] = e.refs[next], j
			j = next
		}
		e.refs[j], src[j] = first, j
	}
}

// Check both directions of every directory relation and derive an
// independent extent-reference tree from the actual file records.
func (v *Volume) apCheckFiles(reserve bool) fs.Result {
	e := &v.ap.edit
	c := &e.files
	e.nref, e.dataBlocks = 0, 0
	var files, dirs, links, inodes uint64
	for i := 0; i < c.n; {
		id := c.id(i) & apMask
		if id != 1 {
			if c.id(i) != id|apInodeRecord<<60 {
				return fs.Corrupt
			}
			_, b := c.item(i)
			name, stream, r := apFields(b)
			if r != fs.OK {
				return r
			}
			if u64(b[8:]) != id || u64(b) == 0 || id < 16 && (u64(b) != 1 || id != 2 && id != 3) || id >= 16 && u64(b) == 1 {
				return fs.Corrupt
			}
			inodes++
			i++
			// apRecord permits one inline attribute and the catalog
			// rejects duplicate keys. It owns no blocks or stream.
			if i < c.n && c.id(i) == id|apXattrRecord<<60 {
				i++
			}
			switch u16(b[80:]) & 0170000 {
			case 0040000:
				if stream != nil || id == 3 && u32(b[56:]) != 0 {
					return fs.Unsupported
				}
				for parent, depth := u64(b), 0; parent != 1; depth++ {
					p := c.inode(parent)
					if depth > fs.MaxDepth || len(p) < 92 || u16(p[80:])&0170000 != 0040000 {
						return fs.Unsupported
					}
					parent = u64(p)
				}
				if id >= 16 {
					dirs++
				}
				if id == 2 && string(name) != "root" || id == 3 && string(name) != "private-dir" {
					return fs.Corrupt
				}
			case 0100000:
				if id < 16 || u32(b[56:]) != 1 {
					return fs.Unsupported
				}
				files++
				if stream == nil {
					continue
				}
				if i >= c.n || c.id(i) != id|6<<60 {
					return fs.Corrupt
				}
				i++
				var size uint64
				for i < c.n && c.id(i) == id|apExtentRecord<<60 {
					k, val := c.item(i)
					at, n := u64(val[8:]), u64(val)
					if u64(k[8:]) != size || n == 0 || n%pageSize != 0 || at == 0 || at >= v.ap.blocks || n/pageSize > v.ap.blocks-at {
						return fs.Corrupt
					}
					if e.nref == len(e.refs) {
						return fs.TooLarge
					}
					e.refs[e.nref] = apRef{at, n / pageSize, id}
					e.nref++
					size += n
					i++
				}
				if size != u64(stream[8:]) || ceil(u64(stream), pageSize) != size/pageSize {
					return fs.Unsupported
				}
				e.dataBlocks += size / pageSize
				continue
			default:
				return fs.Unsupported
			}
		}
		start := i
		for i < c.n && c.id(i) == id|apDirectoryRecord<<60 {
			k, val := c.item(i)
			name, r := v.apName(k)
			if r != fs.OK {
				return r
			}
			inode := c.inode(u64(val))
			saved, _, r := apFields(inode)
			if r != fs.OK || string(saved) != string(name) || u64(inode) != id || u16(inode[80:])>>12 != u16(val[16:]) {
				return fs.Corrupt
			}
			links++
			i++
		}
		if i == start && id == 1 || id == 1 && i-start != 2 || id != 1 && uint32(i-start) != u32(c.inode(id)[56:]) {
			return fs.Corrupt
		}
	}
	if inodes != links || inodes != files+dirs+2 || files != u64(e.vol[184:]) || dirs != u64(e.vol[192:]) {
		return fs.Corrupt
	}
	e.sortRefs()
	return v.apCheckRefs(reserve)
}

// The physical references are in address order. Check every boundary,
// then reserve adjacent ranges in one pass, even across file boundaries.
// Keep the owners and exact lengths in the reference tree itself.
func (v *Volume) apCheckRefs(reserve bool) fs.Result {
	e := &v.ap.edit
	var start, end, total uint64
	for _, ref := range e.refs[:e.nref] {
		if ref.at == 0 || ref.at < end || ref.at >= v.ap.blocks || ref.blocks == 0 || ref.blocks > v.ap.blocks-ref.at {
			return fs.Corrupt
		}
		if ref.at != end {
			if reserve && end != 0 {
				if r := v.zones.add(start, end-start); r != fs.OK {
					return r
				}
			}
			start = ref.at
		}
		end = ref.at + ref.blocks
		total += ref.blocks
	}
	if total != e.dataBlocks {
		return fs.Corrupt
	}
	if reserve && end != 0 {
		return v.zones.add(start, end-start)
	}
	return fs.OK
}
