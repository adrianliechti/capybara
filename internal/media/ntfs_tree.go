package media

import "github.com/adrianliechti/capybara/internal/fs"

func ntEnd(b []byte, child bool, vcn uint64) {
	if child {
		put16(b[8:], 24)
		put16(b[12:], 3)
		put64(b[16:], vcn)
	} else {
		put16(b[8:], 16)
		put16(b[12:], 2)
	}
}

// A small index fits inside INDEX_ROOT. A large one uses its terminal
// entry to reach a leaf, or one branch above a set of leaves.
func (v *Volume) ntRoot(m *ntFile, k *ntKeys, top int) fs.Result {
	var buf ntFile
	put32(buf[:], ntName)
	put32(buf[4:], 1)
	put32(buf[8:], uint32(v.nt.indexSize))
	buf[12] = byte(v.nt.stride())
	put32(buf[16:], 16)
	n := 32
	if top < 0 {
		for i := 0; i < k.n; i++ {
			e := k.key(i)
			if n+len(e)+16 > len(buf) {
				return fs.Unsupported
			}
			n += copy(buf[n:], e)
		}
		ntEnd(buf[n:], false, 0)
		n += 16
	} else {
		buf[28] = 1
		ntEnd(buf[n:], true, uint64(top)*v.nt.stride())
		n += 24
	}
	put32(buf[20:], uint32(n-16))
	put32(buf[24:], uint32(n-16))
	return m.resident(ntRoot, buf[:n])
}

func (x *ntfs) indexStart() int {
	return ntAlign(40 + 2*(x.indexSize/sector+1))
}

// Split at a key, which moves to the parent and is no longer present in
// either leaf. The last leaf needs at least one key too.
func (v *Volume) ntBuild(m *ntFile) fs.Result {
	x := &v.nt
	k := &x.index
	if m.attr(ntIndex) == nil {
		if r := v.ntRoot(m, k, -1); r == fs.OK {
			return r
		}
	}
	var split [64]int
	leaves, used := 1, 0
	capacity := x.indexSize - x.indexStart() - 16
	for i := 0; i < k.n; i++ {
		length := len(k.key(i))
		if length > capacity {
			return fs.Unsupported
		}
		if used+length > capacity {
			if leaves >= len(split)-1 {
				return fs.Unsupported
			}
			split[leaves-1] = i
			leaves++
			used = 0
		} else {
			used += length
		}
	}
	if leaves > 1 && used == 0 {
		sep := split[leaves-2] - 1
		if sep < 1 || leaves > 2 && sep <= split[leaves-3]+1 {
			return fs.Unsupported
		}
		split[leaves-2] = sep
	}
	split[leaves-1] = k.n
	blocks := leaves
	if leaves > 1 {
		blocks++
	}
	if r := v.ntRoot(m, k, blocks-1); r != fs.OK {
		return r
	}
	if r := v.ntResize(m, ntIndex, uint64(blocks*x.indexSize)); r != fs.OK {
		return r
	}
	var bits [8]byte
	put64(bits[:], uint64(1)<<uint(blocks)-1)
	if r := m.resident(ntBitmap, bits[:]); r != fs.OK {
		return r
	}
	for i := 0; i < blocks; i++ {
		var page ntFile
		b := page[:x.indexSize]
		copy(b, "INDX")
		put16(b[4:], 40)
		put16(b[6:], uint16(1+x.indexSize/sector))
		put64(b[16:], uint64(i)*x.stride())
		n := x.indexStart()
		put32(b[24:], uint32(n-24))
		put32(b[32:], uint32(len(b)-24))
		if i < leaves {
			first := 0
			if i > 0 {
				first = split[i-1] + 1
			}
			for j := first; j < split[i]; j++ {
				e := k.key(j)
				if n+len(e)+16 > len(b) {
					return fs.Unsupported
				}
				n += copy(b[n:], e)
			}
			ntEnd(b[n:], false, 0)
			n += 16
		} else {
			b[36] = 1
			for j := 0; j < leaves-1; j++ {
				e := k.key(split[j])
				if n+len(e)+8+24 > len(b) {
					return fs.Unsupported
				}
				copy(b[n:], e)
				put16(b[n+8:], uint16(len(e)+8))
				put16(b[n+12:], 1)
				n += len(e)
				put64(b[n:], uint64(j)*x.stride())
				n += 8
			}
			ntEnd(b[n:], true, uint64(leaves-1)*x.stride())
			n += 24
		}
		put32(b[28:], uint32(n-24))
		if !ntFix(b, true) {
			return fs.Corrupt
		}
		if r := v.ntAccess(m.attr(ntIndex), uint64(i*x.indexSize), b, directory); r != fs.OK {
			return r
		}
	}
	return v.err
}

func (v *Volume) ntLink(parent, ref uint64, remove bool, key []byte, now uint64) fs.Result {
	var m ntFile
	if r := v.ntGet(parent, &m); r != fs.OK {
		return r
	}
	if !m.dir() || parent&ntNumber != 5 && !m.writable() {
		return fs.ReadOnly
	}
	if parent&ntNumber != 5 {
		if r := v.ntStorage(&m, false); r != fs.OK {
			return r
		}
	}
	if remove && len(key) != 0 {
		// Validate the entire index, but stage only the block holding
		// this key. A resident key needs its parent MFT record saved.
		u := ntUpdate{ref: ref, key: key}
		if r := v.ntWalkDir(parent, &m, nil, &u); r != fs.OK {
			return r
		}
		if !u.found {
			return fs.Corrupt
		}
		if u.depth == 0 {
			return v.ntStore(parent, &m)
		}
		return v.err
	}
	if r := v.ntWalkDir(parent, &m, nil, nil); r != fs.OK {
		return r
	}
	k := &v.nt.index
	if remove {
		found := false
		for i := 0; i < k.n; i++ {
			if u64(k.key(i)) == ref {
				copy(k.slots[i:k.n-1], k.slots[i+1:k.n])
				k.n--
				if found {
					return fs.Corrupt
				}
				found = true
				i--
			}
		}
		if !found {
			return fs.Corrupt
		}
	}
	if len(key) != 0 {
		if r := v.ntAdd(ref, key); r != fs.OK {
			return r
		}
	}
	if r := v.ntBuild(&m); r != fs.OK {
		return r
	}
	if r := ntTimes(&m, now); r != fs.OK {
		return r
	}
	return v.ntStore(parent, &m)
}
