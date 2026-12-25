package media

import "github.com/adrianliechti/capybara/internal/fs"

// Account for the storage which the NTFS metadata files own. In
// particular, a corrupt data run must never let an ordinary write modify
// the MFT, the log, the root index or either allocation bitmap.
func (v *Volume) ntProtect() fs.Result {
	v.zones.n = 0
	boot := ceil(8192, v.nt.unit)
	if v.firstFree(v.nt.bitmap, 0, boot) != boot {
		return fs.Corrupt
	}
	if r := v.zones.add(0, boot); r != fs.OK {
		return r
	}
	var m ntFile
	for _, id := range [...]uint64{0, 1, 2, 3, 4, 5, 6, 8, 9, 10, 11} {
		if r := v.ntGet(id, &m); r != fs.OK {
			return r
		}
		if r := v.ntStorage(&m, true); r != fs.OK {
			return r
		}
	}
	// $Extend owns metadata outside the reserved record range. Include
	// the quota, object ID, reparse point and change journal streams too.
	if r := v.ntWalkDir(m.ref(11), &m, nil, nil); r != fs.OK {
		return r
	}
	k := &v.nt.index
	for i := range k.n {
		ref := u64(k.key(i))
		if ref&ntNumber < ntFirst {
			return fs.Unsupported
		}
		if r := v.ntGet(ref, &m); r != fs.OK {
			return r
		}
		if m.dir() {
			return fs.Unsupported
		}
		if r := v.ntStorage(&m, true); r != fs.OK {
			return r
		}
	}
	v.nt.protected = true
	return fs.OK
}

func (v *Volume) ntStorage(m *ntFile, system bool) fs.Result {
	x := &v.nt
	if !system && !x.protected {
		if r := v.ntProtect(); r != fs.OK {
			return r
		}
	}
	var used ntRunList
	for off := m.first(); u32(m[off:]) != 0xffffffff; off += int(u32(m[off+4:])) {
		a := m[off : off+int(u32(m[off+4:]))]
		if a[8] == 0 {
			continue
		}
		flags := u16(a[12:])
		if u64(a[16:]) != 0 || flags != 0 && !(system && flags == 0x8000) {
			return fs.Unsupported
		}
		s := ntRuns{pairs: a[u16(a[32:]):]}
		for {
			start, n, r := s.next(x.count)
			if r != fs.OK {
				return r
			}
			if n == 0 {
				break
			}
			// $BadClus:$Bad is a volume-sized stream of holes, except
			// for bad clusters. It need not carry the sparse flag.
			if start == 0 && system && (flags == 0x8000 || u32(m[44:]) == 8) {
				continue
			}
			if start == 0 || v.firstFree(x.bitmap, start, start+n) != start+n {
				return fs.Corrupt
			}
			if system {
				if r = v.zones.add(start, n); r != fs.OK {
					return r
				}
			} else {
				if v.zones.overlaps(start, n) {
					return fs.Corrupt
				}
				for _, run := range used.runs[:used.n] {
					if run.at < start+n && start < run.at+run.n {
						return fs.Corrupt
					}
				}
				if r = used.add(start, n); r != fs.OK {
					return r
				}
			}
		}
		if s.count != u64(a[24:])+1 || s.count*x.unit != u64(a[40:]) {
			return fs.Corrupt
		}
	}
	return v.err
}
