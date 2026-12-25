package media

import "github.com/adrianliechti/capybara/internal/fs"

// The MFT bitmap indexes file records. It is independent of the cluster
// bitmap used for nonresident streams, including the MFT's own storage.
func (v *Volume) ntRecordBit(m *ntFile, id uint64, used bool) fs.Result {
	a := m.attr(ntBitmap)
	var b [1]byte
	if r := v.ntAccess(a, id/8, b[:], 0); r != fs.OK {
		return r
	}
	mask := byte(1 << (id % 8))
	if (b[0]&mask != 0) == used {
		return fs.Corrupt
	}
	b[0] ^= mask
	phase := byte(allocation)
	if !used {
		phase = release
	}
	return v.ntAccess(a, id/8, b[:], phase)
}

func (v *Volume) ntNewRecord(m *ntFile, dir bool) (uint64, fs.Result) {
	x := &v.nt
	if !x.protected {
		if r := v.ntProtect(); r != fs.OK {
			return 0, r
		}
	}
	var master ntFile
	if r := v.ntGet(0, &master); r != fs.OK {
		return 0, r
	}
	bits, records := master.attr(ntBitmap), master.attr(ntData)
	if bits == nil || records == nil || records[8] != 1 || bits.size() > v.bytes || bits.size() < ntFirst/8 ||
		records.size()%uint64(x.recordSize) != 0 {
		return 0, fs.Corrupt
	}
	count := records.size() / uint64(x.recordSize)
	if count < ntFirst || count > bits.size()*8 || count > 0xffffffff {
		return 0, fs.Unsupported
	}
	id := uint64(ntFirst)
	for id < count {
		var b [1]byte
		if r := v.ntAccess(bits, id/8, b[:], 0); r != fs.OK {
			return 0, r
		}
		if b[0]&(1<<(id%8)) == 0 {
			break
		}
		id++
	}
	seq := uint16(1)
	if id < count {
		if r := v.ntAccess(records, id*uint64(x.recordSize), m[:x.recordSize], 0); r != fs.OK {
			return 0, r
		}
		if string(m[:4]) == "FILE" {
			if !ntFix(m[:x.recordSize], false) || u16(m[22:])&1 != 0 {
				return 0, fs.Corrupt
			}
			seq = max(1, u16(m[16:]))
		} else if u32(m[:]) != 0 {
			return 0, fs.Corrupt
		}
	} else {
		if id/8 >= bits.size() {
			if r := v.ntResize(&master, ntBitmap, bits.size()+8); r != fs.OK {
				return 0, r
			}
		}
		size := (id + 1) * uint64(x.recordSize)
		if r := v.ntResizeStream(&master, ntData, size, 15*uint64(x.recordSize), size); r != fs.OK {
			return 0, r
		}
	}
	if r := v.ntRecordBit(&master, id, true); r != fs.OK {
		return 0, r
	}
	if r := v.ntStore(0, &master); r != fs.OK {
		return 0, r
	}
	clear(m[:])
	copy(m[:], "FILE")
	put16(m[4:], 48)
	n := 1 + x.recordSize/sector
	put16(m[6:], uint16(n))
	put16(m[16:], seq)
	put16(m[18:], 1)
	first := ntAlign(48 + 2*n)
	put16(m[20:], uint16(first))
	m[22] = 1
	if dir {
		m[22] |= 2
	}
	put32(m[24:], uint32(first+8))
	put32(m[28:], uint32(x.recordSize))
	put32(m[44:], uint32(id))
	put32(m[first:], 0xffffffff)
	return m.ref(id), fs.OK
}

func ntTimes(m *ntFile, now uint64) fs.Result {
	std := m.attr(ntStandard).value()
	if len(std) < 48 {
		return fs.Corrupt
	}
	if now != 0 {
		put64(std[8:], now/100+ntEpoch)
		put64(std[16:], now/100+ntEpoch)
	}
	return fs.OK
}

func (m *ntFile) ntFill(key []byte) fs.Result {
	std := m.attr(ntStandard).value()
	if len(key) < 68 || len(std) < 48 {
		return fs.Corrupt
	}
	copy(key[8:40], std[:32])
	flags := u32(std[32:])
	if m.dir() {
		flags |= 0x10000000
	} else {
		a := m.attr(ntData)
		if a == nil {
			return fs.Corrupt
		}
		if a[8] == 1 {
			put64(key[40:], u64(a[40:]))
		} else {
			put64(key[40:], uint64(ntAlign(int(a.size()))))
		}
		put64(key[48:], a.size())
	}
	put32(key[56:], flags)
	return fs.OK
}

func (m *ntFile) ntFileName(parent uint64, name []byte) fs.Result {
	var buf [66 + 2*255]byte
	n := utf16le(buf[66:], name)
	if n == 0 {
		return fs.BadName
	}
	put64(buf[:], parent)
	buf[64] = byte(n / 2)
	buf[65] = 1 // Win32 long name
	if r := m.ntFill(buf[:]); r != fs.OK {
		return r
	}
	return m.resident(ntName, buf[:66+n])
}

// NTFS 3.x stores a security ID in STANDARD_INFORMATION. Reuse the
// directory's descriptor where available. Older portable volumes use a
// self-relative descriptor in each file instead.
func (v *Volume) ntInfo(m *ntFile, parent uint64, now uint64) fs.Result {
	var p ntFile
	if r := v.ntGet(parent, &p); r != fs.OK {
		return r
	}
	src := p.attr(ntStandard).value()
	var info [72]byte
	for i := 0; i < 32; i += 8 {
		put64(info[i:], ntEpoch+now/100)
	}
	if !m.dir() {
		put32(info[32:], 32)
	}
	if len(src) >= 72 && u32(src[52:]) != 0 {
		put32(info[52:], u32(src[52:]))
		return m.resident(ntStandard, info[:])
	}
	if r := m.resident(ntStandard, info[:48]); r != fs.OK {
		return r
	}
	// Owner and group: BUILTIN\Administrators. One inheritable ACE
	// grants access to Everyone on portable media without a security ID.
	var acl [80]byte
	acl[0] = 1
	put16(acl[2:], 0x8004)
	put32(acl[4:], 20)
	put32(acl[8:], 36)
	put32(acl[16:], 52)
	for i := 20; i <= 36; i += 16 {
		acl[i], acl[i+1], acl[i+7] = 1, 2, 5
		put32(acl[i+8:], 32)
		put32(acl[i+12:], 544)
	}
	acl[52], acl[54], acl[56] = 2, 28, 1
	acl[61], acl[62] = 3, 20
	put32(acl[64:], 0x1f01ff)
	acl[68], acl[69], acl[75] = 1, 1, 1
	return m.resident(ntSecurity, acl[:])
}

func (v *Volume) ntCreate(d node, name []byte, dir bool, now uint64) (node, fs.Result) {
	var m ntFile
	ref, r := v.ntNewRecord(&m, dir)
	if r != fs.OK {
		return node{}, r
	}
	if r = v.ntInfo(&m, d.id, now); r != fs.OK {
		return node{}, r
	}
	f := node{id: ref, mode: 0644, modified: now}
	if dir {
		f.mode = fs.HostDir | 0755
		v.nt.index.n = 0
		r = v.ntRoot(&m, &v.nt.index, -1)
	} else {
		r = m.resident(ntData, nil)
	}
	if r != fs.OK {
		return node{}, r
	}
	if r = m.ntFileName(d.id, name); r != fs.OK {
		return node{}, r
	}
	if r = v.ntStore(ref, &m); r != fs.OK {
		return node{}, r
	}
	return f, v.ntLink(d.id, ref, false, m.attr(ntName).value(), now)
}

func (v *Volume) ntWrite(f node, off uint64, data []byte, size, now uint64) fs.Result {
	var m ntFile
	if r := v.ntGet(f.id, &m); r != fs.OK {
		return r
	}
	if !m.writable() {
		return fs.ReadOnly
	}
	if r := v.ntStorage(&m, false); r != fs.OK {
		return r
	}
	zeroTo := size
	if len(data) != 0 && off+uint64(len(data)) == size {
		zeroTo = off
	}
	if r := v.ntResizeStream(&m, ntData, size, 0, zeroTo); r != fs.OK {
		return r
	}
	if r := v.ntAccess(m.attr(ntData), off, data, payload); r != fs.OK {
		return r
	}
	return v.ntSaveInfo(f, &m, now, now)
}

// The parent index keeps a second copy of file sizes and timestamps.
func (v *Volume) ntSaveInfo(f node, m *ntFile, when, now uint64) fs.Result {
	std := m.attr(ntStandard).value()
	if len(std) < 48 {
		return fs.Corrupt
	}
	put64(std[8:], when/100+ntEpoch)
	put64(std[16:], now/100+ntEpoch)
	key := m.attr(ntName).value()
	if r := m.ntFill(key); r != fs.OK {
		return r
	}
	if r := v.ntStore(f.id, m); r != fs.OK {
		return r
	}
	return v.ntLink(u64(key), f.id, true, key, now)
}

func (v *Volume) ntRemove(d, f node, now uint64) fs.Result {
	var m ntFile
	if r := v.ntGet(f.id, &m); r != fs.OK {
		return r
	}
	if !m.writable() {
		return fs.ReadOnly
	}
	if r := v.ntStorage(&m, false); r != fs.OK {
		return r
	}
	key := m.attr(ntName).value()
	if len(key) < 68 || u64(key) != d.id {
		return fs.Corrupt
	}
	if r := v.ntLink(d.id, f.id, true, nil, now); r != fs.OK {
		return r
	}
	for _, kind := range [...]uint32{ntData, ntIndex, ntBitmap, ntSecurity} {
		if a := m.attr(kind); a != nil && a[8] == 1 {
			if r := v.ntResize(&m, kind, 0); r != fs.OK {
				return r
			}
		}
	}
	put16(m[16:], max(1, u16(m[16:])+1))
	put16(m[18:], 0)
	put16(m[22:], 0)
	if r := v.ntStore(f.id, &m); r != fs.OK {
		return r
	}
	if r := v.ntGet(0, &m); r != fs.OK {
		return r
	}
	if r := v.ntRecordBit(&m, f.id&ntNumber, false); r != fs.OK {
		return r
	}
	return v.ntStore(0, &m)
}

func (v *Volume) ntRename(src, f, dst node, name []byte, now uint64) fs.Result {
	var m ntFile
	if r := v.ntGet(f.id, &m); r != fs.OK {
		return r
	}
	if !m.writable() {
		return fs.ReadOnly
	}
	if r := v.ntStorage(&m, false); r != fs.OK {
		return r
	}
	key := m.attr(ntName).value()
	if len(key) < 68 || u64(key) != src.id {
		return fs.Corrupt
	}
	if r := m.ntFileName(dst.id, name); r != fs.OK {
		return r
	}
	if r := v.ntStore(f.id, &m); r != fs.OK {
		return r
	}
	if r := v.ntLink(src.id, f.id, true, nil, now); r != fs.OK {
		return r
	}
	return v.ntLink(dst.id, f.id, false, m.attr(ntName).value(), now)
}
