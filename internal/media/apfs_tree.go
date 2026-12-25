package media

import "github.com/adrianliechti/capybara/internal/fs"

// APFS stores the table of contents before the keys. Key offsets grow
// forward from the table's end, value offsets backwards from the footer.
type apTree struct {
	b                                []byte
	entries, level, table, keys, end int
	fixed, ghosts                    bool
}

func apOpenTree(b []byte, root, fixed bool) (apTree, fs.Result) {
	flags := u16(b[32:])
	ghosts := fixed && u32(b[28:]) == apFree
	t := apTree{b: b, entries: int(u32(b[36:])), level: int(u16(b[34:])), fixed: fixed, ghosts: ghosts, end: len(b)}
	if (flags&1 != 0) != root || (flags&2 != 0) != (t.level == 0) || (flags&4 != 0) != fixed ||
		flags&^uint16(0x8007) != 0 || t.level >= 12 {
		return t, fs.Unsupported
	}
	if root {
		t.end -= 40
		footer := b[t.end:]
		if int(u32(footer[4:])) != len(b) || fixed && (u32(footer[8:]) != 16 || !ghosts && u32(footer[12:]) != 16 || ghosts && u32(footer[12:]) != 8) {
			return t, fs.Unsupported
		}
	}
	t.table = 56 + int(u16(b[40:]))
	t.keys = t.table + int(u16(b[42:]))
	stride := 8
	if fixed {
		stride = 4
	}
	if t.keys > t.end || t.entries*stride > t.keys-t.table || t.level != 0 && t.entries == 0 {
		return t, fs.Corrupt
	}
	return t, fs.OK
}

func (t *apTree) item(i int) (key, val []byte, r fs.Result) {
	if i < 0 || i >= t.entries {
		return nil, nil, fs.NotFound
	}
	var ko, kl, vo, vl int
	if t.fixed {
		p := t.b[t.table+4*i:]
		ko, vo = int(u16(p)), int(u16(p[2:]))
		kl, vl = 16, 16
		if t.level > 0 || t.ghosts {
			vl = 8
		}
		if t.ghosts && t.level == 0 && vo == 0xffff {
			vo, vl = 0, 0
		}
	} else {
		p := t.b[t.table+8*i:]
		ko, kl, vo, vl = int(u16(p)), int(u16(p[2:])), int(u16(p[4:])), int(u16(p[6:]))
	}
	ko, vo = t.keys+ko, t.end-vo
	if kl < 8 || ko+kl > vo || vo+vl > t.end || t.level > 0 && vl != 8 {
		return nil, nil, fs.Corrupt
	}
	return t.b[ko : ko+kl], t.b[vo : vo+vl], fs.OK
}

// Resolve the newest version of a virtual object at or before the
// selected checkpoint. Physical object-map nodes never need a second map.
func (v *Volume) apResolve(at, oid uint64) (uint64, fs.Result) {
	var buf [apMaxBlock]byte
	b := buf[:v.ap.unit]
	expected := -1
	for {
		kind := uint32(apPhysical | apTreeRoot)
		if expected >= 0 {
			kind = apPhysical | apTreeNode
		}
		if r := v.apObject(at, at, kind, apOmap, b); r != fs.OK {
			return 0, r
		}
		t, r := apOpenTree(b, expected < 0, true)
		if r != fs.OK {
			return 0, r
		}
		if expected >= 0 && t.level != expected {
			return 0, fs.Corrupt
		}
		lo, hi := 0, t.entries
		for lo < hi {
			mid := (lo + hi) / 2
			k, _, r := t.item(mid)
			if r != fs.OK {
				return 0, r
			}
			if u64(k) < oid || u64(k) == oid && u64(k[8:]) <= v.ap.xid {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		k, val, r := t.item(lo - 1)
		if r != fs.OK {
			return 0, r
		}
		if t.level == 0 {
			if u64(k) != oid || u32(val)&1 != 0 {
				return 0, fs.NotFound
			}
			if u32(val)&^uint32(2|16) != 0 || uint64(u32(val[4:])) != v.ap.unit {
				return 0, fs.Unsupported
			}
			return u64(val[8:]), fs.OK
		}
		expected, at = t.level-1, u64(val)
	}
}

// Keep a path, not pointers into cache pages. A lookup performed while
// listing a directory may evict every block of the current path.
type apCursor struct {
	path [12]uint64
	slot [12]int
	top  int
	leaf apTree
	left uint64
}

func (v *Volume) apLoad(oid uint64, b []byte, level int, root bool) (apTree, fs.Result) {
	// A virtual address is stable for one selected checkpoint. Keep
	// the object validation below, including its ID, type and checksum.
	x := &v.ap
	m := &x.locations[oid%uint64(len(x.locations))]
	if m.oid != oid || m.xid != x.xid || m.at == 0 {
		at, r := v.apResolve(x.omap, oid)
		if r != fs.OK {
			return apTree{}, r
		}
		*m = apMapping{oid, x.xid, at}
	}
	at := m.at
	kind := uint32(apTreeNode)
	if root {
		kind = apTreeRoot
	}
	if r := v.apObject(at, oid, kind, apFiles, b); r != fs.OK {
		return apTree{}, r
	}
	t, r := apOpenTree(b, root, false)
	if level >= 0 && level != t.level {
		return t, fs.Corrupt
	}
	return t, r
}

// Find the first record for (object, kind). Separator keys may be the
// first directory name on a new page, so be prepared to cross a leaf.
func (v *Volume) apSeek(c *apCursor, page []byte, id, kind uint64) fs.Result {
	return v.apPosition(c, page, id, kind, 0)
}

// For data, descend to the predecessor of the first extent strictly
// beyond off. A random read need not walk every earlier leaf of the file.
func (v *Volume) apPosition(c *apCursor, page []byte, id, kind, off uint64) fs.Result {
	oid, level := v.ap.root, -1
	for {
		t, r := v.apLoad(oid, page, level, level < 0)
		if r != fs.OK {
			return r
		}
		if level < 0 {
			c.top = t.level
			c.left = v.ap.blocks
		}
		level = t.level
		c.path[level] = oid
		lo, hi := 0, t.entries
		for lo < hi {
			mid := (lo + hi) / 2
			k, _, r := t.item(mid)
			if r != fs.OK {
				return r
			}
			earlier := u64(k)&apMask < id || u64(k)&apMask == id && u64(k)>>60 < kind
			if kind == apExtentRecord && u64(k) == id|kind<<60 {
				if len(k) != 16 {
					return fs.Corrupt
				}
				earlier = u64(k[8:]) <= off
			}
			if earlier {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		if level == 0 {
			if kind == apExtentRecord && lo > 0 {
				lo--
			}
			c.slot[0], c.leaf = lo, t
			return fs.OK
		}
		c.slot[level] = max(0, lo-1)
		_, val, r := t.item(c.slot[level])
		if r != fs.OK {
			return r
		}
		oid = u64(val)
		level--
	}
}

func (v *Volume) apNext(c *apCursor, id, kind uint64) ([]byte, []byte, fs.Result) {
	for c.slot[0] >= c.leaf.entries {
		if c.left == 0 {
			return nil, nil, fs.Corrupt
		}
		c.left--
		page := c.leaf.b
		level := 1
		var oid uint64
		for ; level <= c.top; level++ {
			t, r := v.apLoad(c.path[level], page, level, level == c.top)
			if r != fs.OK {
				return nil, nil, r
			}
			c.slot[level]++
			if c.slot[level] >= t.entries {
				continue
			}
			_, val, r := t.item(c.slot[level])
			if r != fs.OK {
				return nil, nil, r
			}
			oid = u64(val)
			break
		}
		if level > c.top {
			return nil, nil, fs.NotFound
		}
		for level > 0 {
			level--
			t, r := v.apLoad(oid, page, level, false)
			if r != fs.OK {
				return nil, nil, r
			}
			c.path[level], c.slot[level] = oid, 0
			if level == 0 {
				c.leaf = t
				break
			}
			_, val, r := t.item(0)
			if r != fs.OK {
				return nil, nil, r
			}
			oid = u64(val)
		}
	}
	key, val, r := c.leaf.item(c.slot[0])
	if r != fs.OK {
		return nil, nil, r
	}
	if u64(key) != id|kind<<60 {
		return nil, nil, fs.NotFound
	}
	c.slot[0]++
	return key, val, fs.OK
}
