package media

import "github.com/adrianliechti/capybara/internal/fs"

// Read $I30 in order, including keys stored in internal nodes. A directory
// edit needs the complete set of keys, including DOS aliases and metadata
// files. The bounded workspace only limits edits, not reads or listings.
type ntKeys struct {
	data    [128 << 10]byte
	slots   [1500]uint32
	used, n int
}

func (k *ntKeys) key(i int) []byte {
	b := k.data[k.slots[i]:]
	return b[:u16(b[8:])]
}

func (v *Volume) ntCompare(a, b []byte) int {
	a, b = a[66:], b[66:]
	diff := 0
	for len(a) >= 2 && len(b) >= 2 {
		u, w := u16(a), u16(b)
		if d := int(v.upcase[u]) - int(v.upcase[w]); d != 0 {
			return d
		}
		if diff == 0 {
			diff = int(u) - int(w)
		}
		a, b = a[2:], b[2:]
	}
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return diff
}

func (v *Volume) ntAdd(ref uint64, key []byte) fs.Result {
	k := &v.nt.index
	size := ntAlign(16 + len(key))
	if k.n == len(k.slots) || size > len(k.data)-k.used {
		return fs.Unsupported
	}
	pos := k.n
	for pos > 0 {
		prev := k.key(pos - 1)
		diff := v.ntCompare(prev[16:16+u16(prev[10:])], key)
		if diff == 0 {
			return fs.Exists
		}
		if diff < 0 {
			break
		}
		pos--
	}
	copy(k.slots[pos+1:k.n+1], k.slots[pos:k.n])
	k.slots[pos] = uint32(k.used)
	b := k.data[k.used : k.used+size]
	clear(b)
	put64(b, ref)
	put16(b[8:], uint16(size))
	put16(b[10:], uint16(len(key)))
	copy(b[16:], key)
	k.used += size
	k.n++
	return fs.OK
}

func (m *ntFile) writable() bool {
	info := m.attr(ntStandard).value()
	if len(info) < 48 || u16(m[18:]) != 1 || u32(info[32:])&(1|0x200|0x400|0x800|0x4000) != 0 {
		return false
	}
	var seen uint32
	for at := m.first(); u32(m[at:]) != 0xffffffff; at += int(u32(m[at+4:])) {
		a := m[at:]
		kind := u32(a)
		mask := uint32(1) << (kind / 16)
		if seen&mask != 0 || u16(a[12:]) != 0 {
			return false
		}
		seen |= mask
		switch kind {
		case ntName, ntStandard, ntSecurity:
			if a[9] != 0 {
				return false
			}
		case ntRoot, ntIndex, ntBitmap:
			if !m.dir() || a[9] != 4 || m.attr(kind) == nil {
				return false
			}
		case ntData:
			if m.dir() || a[9] != 0 {
				return false
			}
		default:
			return false
		}
	}
	return m.attr(ntName) != nil && (m.dir() && m.attr(ntRoot) != nil || !m.dir() && m.attr(ntData) != nil)
}

func (v *Volume) ntEntry(q *query, ref uint64, key []byte) (bool, fs.Result) {
	if q == nil {
		return false, v.ntAdd(ref, key)
	}
	if ref&ntNumber < ntFirst || key[65] == 2 {
		if q.empty {
			q.found = true
			return true, fs.OK
		}
		// Protect metadata and short names from being shadowed.
		if len(q.name) > 0 && v.match(q, utf8name(v.entry.Name[:], key[66:])) {
			return false, fs.ReadOnly
		}
		return false, fs.OK
	}
	name := utf8name(v.entry.Name[:], key[66:])
	if !v.match(q, name) {
		return false, fs.OK
	}
	if q.empty {
		return v.visit(q, name, node{}), fs.OK
	}
	var m ntFile
	if r := v.ntGet(ref, &m); r != fs.OK {
		if r == fs.Unsupported && len(q.name) == 0 {
			return v.visit(q, name, node{id: ref, locked: true}), fs.OK
		}
		return false, r
	}
	f := node{id: ref, mode: 0644, locked: !m.writable()}
	if !f.locked {
		// A stale or forged $I30 key must not redirect writes through
		// the parent reference in an unrelated FILE_NAME attribute.
		fn := m.attr(ntName).value()
		if len(fn) != len(key) || u64(fn) != u64(key) || string(fn[64:]) != string(key[64:]) {
			return false, fs.Corrupt
		}
	}
	info := m.attr(ntStandard).value()
	if len(info) < 48 {
		return false, fs.Corrupt
	}
	ft := u64(info[8:])
	if ft >= ntEpoch && ft-ntEpoch <= ^uint64(0)/100 {
		f.modified = (ft - ntEpoch) * 100
	}
	if m.attr(ntReparse) != nil || u32(info[32:])&0x4400 != 0 {
		if len(q.name) > 0 {
			return false, fs.Unsupported
		}
		f.mode, f.locked = 0, true
	} else if m.dir() {
		f.mode = fs.HostDir | 0755
	} else if a := m.attr(ntData); a != nil {
		f.size = a.size()
	} else {
		return false, fs.Unsupported
	}
	return v.visit(q, name, f), fs.OK
}

func (x *ntfs) stride() uint64 {
	if x.unit > uint64(x.indexSize) {
		return uint64(x.indexSize) / sector
	}
	return uint64(x.indexSize) / x.unit
}

// An overwrite changes the duplicate sizes and times in exactly one
// FILE_NAME key. Its length, collation and child pointer must not change.
type ntUpdate struct {
	ref      uint64
	key      []byte
	depth    int
	found    bool
	previous [66 + 2*255]byte
	n        int
}

func (v *Volume) ntRefresh(u *ntUpdate, ref uint64, key []byte, depth int) fs.Result {
	if u.n != 0 && v.ntCompare(u.previous[:u.n], key) >= 0 {
		return fs.Corrupt
	}
	u.n = copy(u.previous[:], key)
	if ref == u.ref {
		if u.found || len(key) != len(u.key) || u64(key) != u64(u.key) || string(key[64:]) != string(u.key[64:]) {
			return fs.Corrupt
		}
		copy(key[8:64], u.key[8:64])
		u.found, u.depth = true, depth
	}
	return fs.OK
}

type ntWalk struct {
	index, bitmap        ntAttr
	blocks, visits, mask uint64
	parent               uint64
	query                *query
	update               *ntUpdate
}

func (v *Volume) ntBranch(w *ntWalk, b []byte, depth int) (bool, fs.Result) {
	if depth > 16 || len(b) < 16 {
		return false, fs.Corrupt
	}
	pos, used, total := int(u32(b)), int(u32(b[4:])), int(u32(b[8:]))
	if pos < 16 || pos%8 != 0 || used > total || total > len(b) || b[12] > 1 {
		return false, fs.Corrupt
	}
	for pos+16 <= used {
		e := b[pos:used]
		size, keySize, flags := int(u16(e[8:])), int(u16(e[10:])), u16(e[12:])
		if size < 16 || size%8 != 0 || size > len(e) || flags > 3 || flags&1 != uint16(b[12]) ||
			16+keySize+8*int(flags&1) > size {
			return false, fs.Corrupt
		}
		if flags&1 != 0 {
			vcn := u64(e[size-8:])
			x := &v.nt
			n := vcn / x.stride()
			if vcn%x.stride() != 0 || n >= w.blocks || w.visits >= w.blocks || w.mask&(1<<n) != 0 {
				return false, fs.Corrupt
			}
			var bits [1]byte
			if r := v.ntAccess(w.bitmap, n/8, bits[:], 0); r != fs.OK {
				return false, r
			}
			if bits[0]&(1<<(n%8)) == 0 {
				return false, fs.Corrupt
			}
			w.mask |= 1 << n
			w.visits++
			if depth >= len(x.stack) {
				return false, fs.Corrupt
			}
			child := x.stack[depth][:x.indexSize]
			if r := v.ntAccess(w.index, n*uint64(x.indexSize), child, 0); r != fs.OK {
				return false, r
			}
			fix := int(u16(child[4:]))
			if string(child[:4]) != "INDX" || u64(child[16:]) != vcn ||
				fix < 40 || fix+2*int(u16(child[6:])) > 24+int(u32(child[24:])) || !ntFix(child, false) {
				return false, fs.Corrupt
			}
			if stop, r := v.ntBranch(w, child[24:], depth+1); stop || r != fs.OK {
				return stop, r
			}
			if u := w.update; u != nil && u.depth == depth+1 {
				if !ntFix(child, true) {
					return false, fs.Corrupt
				}
				if r := v.ntAccess(w.index, n*uint64(x.indexSize), child, directory); r != fs.OK {
					return false, r
				}
				u.depth = -1
			}
		}
		if flags&2 != 0 {
			if pos+size != used || keySize != 0 {
				return false, fs.Corrupt
			}
			return false, fs.OK
		}
		if keySize < 68 || keySize != 66+2*int(e[16+64]) || e[16+65] > 3 || u64(e[16:]) != w.parent {
			return false, fs.Corrupt
		}
		key := e[16 : 16+keySize]
		if w.update != nil {
			if r := v.ntRefresh(w.update, u64(e), key, depth); r != fs.OK {
				return false, r
			}
		} else if stop, r := v.ntEntry(w.query, u64(e), key); stop || r != fs.OK {
			return stop, r
		}
		pos += size
	}
	return false, fs.Corrupt
}

func (v *Volume) ntWalkDir(parent uint64, m *ntFile, q *query, update *ntUpdate) fs.Result {
	root := m.attr(ntRoot).value()
	if len(root) < 32 || u32(root) != ntName || u32(root[4:]) != 1 || int(u32(root[8:])) != v.nt.indexSize {
		return fs.Unsupported
	}
	w := ntWalk{parent: parent, query: q, update: update, index: m.attr(ntIndex), bitmap: m.attr(ntBitmap)}
	if w.index != nil {
		w.blocks = w.index.size() / uint64(v.nt.indexSize)
		if w.index[8] != 1 || w.bitmap == nil || w.bitmap.size() < ceil(w.blocks, 8) || w.index.size()%uint64(v.nt.indexSize) != 0 ||
			w.index.size() > v.bytes {
			return fs.Corrupt
		}
		if q == nil && (w.blocks > 64 || w.bitmap[8] != 0 || w.bitmap.size() > 8) {
			return fs.Unsupported
		}
	} else if w.bitmap != nil {
		return fs.Unsupported
	}
	if q == nil {
		v.nt.index.used, v.nt.index.n = 0, 0
	}
	_, r := v.ntBranch(&w, root[16:], 0)
	if r == fs.OK && q == nil && w.bitmap != nil && w.mask != ntInteger(w.bitmap.value()) {
		return fs.Corrupt
	}
	return r
}

func (v *Volume) ntScan(d node, q *query) fs.Result {
	var m ntFile
	if r := v.ntGet(d.id, &m); r != fs.OK {
		return r
	}
	return v.ntWalkDir(d.id, &m, q, nil)
}
