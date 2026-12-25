package media

import "github.com/adrianliechti/capybara/internal/fs"

// Mapping pairs encode lengths as unsigned integers, but locations are
// signed differences from the previous non-sparse run.
type ntRuns struct {
	pairs       []byte
	last, count uint64
}

func ntInteger(b []byte) uint64 {
	n := uint64(0)
	for i := len(b) - 1; i >= 0; i-- {
		n = n<<8 | uint64(b[i])
	}
	return n
}

func (s *ntRuns) next(limit uint64) (start, length uint64, r fs.Result) {
	b := s.pairs
	if len(b) == 0 {
		return 0, 0, fs.Corrupt
	}
	if b[0] == 0 {
		return 0, 0, fs.OK
	}
	n, d := int(b[0]&15), int(b[0]>>4)
	if n < 1 || n > 8 || d > 8 || n+d+1 > len(b) {
		return 0, 0, fs.Corrupt
	}
	length = ntInteger(b[1 : 1+n])
	if length == 0 || length > limit-s.count {
		return 0, 0, fs.Corrupt
	}
	if d != 0 {
		delta := ntInteger(b[1+n : 1+n+d])
		if b[n+d]&128 != 0 {
			delta |= ^uint64(0) << (8 * d)
		}
		if delta == 0 {
			return 0, 0, fs.Corrupt
		}
		start = s.last + delta
		if start == 0 || start > limit-length {
			return 0, 0, fs.Corrupt
		}
		s.last = start
	}
	s.pairs = s.pairs[1+n+d:]
	s.count += length
	return start, length, fs.OK
}

func (v *Volume) ntExtent(a ntAttr, off uint64) (at, span uint64, r fs.Result) {
	x := &v.nt
	if a == nil || a[8] != 1 || u64(a[16:]) != 0 || u16(a[12:])&0x40ff != 0 {
		return 0, 0, fs.Unsupported
	}
	s := ntRuns{pairs: a[u16(a[32:]):]}
	for {
		start, length, r := s.next(x.count)
		if r != fs.OK || length == 0 || s.count > u64(a[24:])+1 || start == 0 && u16(a[12:])&0x8000 == 0 {
			return 0, 0, fs.Corrupt
		}
		span = length * x.unit
		if off < span {
			if start != 0 {
				at = start*x.unit + off
			}
			return at, span - off, fs.OK
		}
		off -= span
	}
}

// A zero phase reads, any other phase stages a write. A non-resident
// stream may have a hole or an uninitialised suffix. Neither can expose
// old contents of newly allocated clusters.
func (v *Volume) ntAccess(a ntAttr, off uint64, b []byte, phase byte) fs.Result {
	if a == nil || off > a.size() || uint64(len(b)) > a.size()-off {
		return fs.Corrupt
	}
	if a[8] == 0 {
		if phase == 0 {
			copy(b, a.value()[off:])
		} else {
			copy(a.value()[off:], b)
		}
		return fs.OK
	}
	if phase == 0 {
		valid := u64(a[56:])
		if off >= valid {
			clear(b)
			return fs.OK
		}
		if valid-off < uint64(len(b)) {
			clear(b[valid-off:])
			b = b[:valid-off]
		}
	}
	for len(b) > 0 {
		at, span, r := v.ntExtent(a, off)
		if r != fs.OK {
			return r
		}
		n := min(span, uint64(len(b)))
		switch {
		case at == 0:
			if phase != 0 {
				return fs.Unsupported
			}
			clear(b[:n])
		case phase == 0:
			v.read(at, b[:n])
		default:
			v.stage(at, b[:n], phase)
		}
		if v.err != fs.OK {
			return v.err
		}
		off, b = off+n, b[n:]
	}
	return fs.OK
}

func (v *Volume) ntRead(f node, off uint64, data []byte) fs.Result {
	var m ntFile
	if r := v.ntGet(f.id, &m); r != fs.OK {
		return r
	}
	if m.attr(ntReparse) != nil {
		return fs.Unsupported
	}
	return v.ntAccess(m.attr(ntData), off, data, 0)
}

func ntAlign(n int) int { return (n + 7) &^ 7 }

// Replace one whole attribute including its header, or delete it if a is
// empty. Attribute numbers are stable when a resident value grows into runs.
func (m *ntFile) set(kind uint32, a []byte) fs.Result {
	at, old := m.find(kind)
	used := m.used() + len(a) - len(old)
	if used > int(u32(m[28:])) {
		return fs.Unsupported
	}
	if len(a) > 0 {
		put32(a, kind)
		put32(a[4:], uint32(len(a)))
		if old != nil {
			put16(a[14:], u16(old[14:]))
		} else {
			put16(a[14:], u16(m[40:]))
			put16(m[40:], u16(m[40:])+1)
		}
	}
	copy(m[at+len(a):used], m[at+len(old):m.used()])
	copy(m[at:], a)
	if used < m.used() {
		clear(m[used:m.used()])
	}
	put32(m[24:], uint32(used))
	return fs.OK
}

func ntHeader(b []byte, start int, named bool) int {
	put16(b[10:], uint16(start))
	if named {
		b[9] = 4
		copy(b[start:], "$\x00I\x003\x000\x00")
		start += 8
	}
	return start
}

func (m *ntFile) resident(kind uint32, data []byte) fs.Result {
	var buf ntFile
	start := ntHeader(buf[:], 24, m.dir() && kind >= ntRoot)
	n := ntAlign(start + len(data))
	if n > len(buf) {
		return fs.Unsupported
	}
	put32(buf[16:], uint32(len(data)))
	put16(buf[20:], uint16(start))
	if kind == ntName {
		buf[22] = 1
	}
	copy(buf[start:], data)
	return m.set(kind, buf[:n])
}

// Adjacent runs are combined before encoding back into the file record.
type ntRunList struct {
	runs [256]struct{ at, n uint64 }
	n    int
}

func (l *ntRunList) add(at, n uint64) fs.Result {
	if l.n != 0 {
		prev := &l.runs[l.n-1]
		if prev.at+prev.n == at {
			prev.n += n
			return fs.OK
		}
	}
	if l.n >= len(l.runs) {
		return fs.Unsupported
	}
	l.runs[l.n].at, l.runs[l.n].n = at, n
	l.n++
	return fs.OK
}

func (l *ntRunList) encode(dst []byte) int {
	at := 0
	last := uint64(0)
	for i := 0; i < l.n; i++ {
		run := l.runs[i]
		delta := int64(run.at - last)
		n, d := 1, 1
		// Keep a zero sign bit on positive lengths. Some NTFS readers
		// sign-extend both fields, including lengths like 0x80 or 0x8000.
		for run.n>>uint(8*n-1) != 0 {
			n++
		}
		for delta>>uint((8*d)-1) != 0 && delta>>uint((8*d)-1) != -1 {
			d++
		}
		if n > 8 || at+1+n+d >= len(dst) {
			return 0
		}
		dst[at] = byte(n | d<<4)
		at++
		for j := 0; j < n; j++ {
			dst[at] = byte(run.n >> uint(8*j))
			at++
		}
		for j := 0; j < d; j++ {
			dst[at] = byte(delta >> uint(8*j))
			at++
		}
		last = run.at
	}
	dst[at] = 0
	return at + 1
}

// Resize a plain stream. Conversion to non-resident data and both bitmap
// edits happen in the same plan, including when extending $MFT itself.
func (v *Volume) ntResize(m *ntFile, kind uint32, size uint64) fs.Result {
	return v.ntResizeStream(m, kind, size, 0, size)
}

func (v *Volume) ntResizeStream(m *ntFile, kind uint32, size, reserve, zeroTo uint64) fs.Result {
	x := &v.nt
	a := m.attr(kind)
	if size > v.bytes {
		return fs.NoSpace
	}
	var saved ntFile
	var valid uint64
	var list ntRunList
	need := ceil(size, x.unit)
	remaining := need
	if a != nil {
		if u16(a[12:]) != 0 {
			return fs.Unsupported
		}
		if a[8] == 0 {
			valid = min(size, a.size())
			copy(saved[:], a.value()[:valid])
			if size <= uint64(x.recordSize) && m.used()-len(a)+ntAlign(24+int(size)) <= x.recordSize {
				return m.resident(kind, saved[:size])
			}
		} else {
			if u64(a[16:]) != 0 || u64(a[48:]) > u64(a[40:]) {
				return fs.Unsupported
			}
			// Preserve preallocated clusters on growth. In particular a
			// native formatter may have left room for more MFT records.
			if size >= a.size() && size != 0 {
				need = max(need, u64(a[40:])/x.unit)
				remaining = need
			}
			valid = min(size, u64(a[56:]))
			s := ntRuns{pairs: a[u16(a[32:]):]}
			for {
				start, n, r := s.next(x.count)
				if r != fs.OK {
					return r
				}
				if n == 0 {
					break
				}
				if start == 0 {
					return fs.Unsupported
				}
				keep := min(n, remaining)
				if keep > 0 {
					if r = list.add(start, keep); r != fs.OK {
						return r
					}
					remaining -= keep
				}
				for j := keep; j < n; j++ {
					v.setBit(x.bitmap, start+j, false)
					if v.err != fs.OK {
						return v.err
					}
				}
			}
			if s.count*x.unit != u64(a[40:]) || s.count-1 != u64(a[24:]) {
				return fs.Corrupt
			}
			if size == a.size() && size == valid && s.count == need {
				return fs.OK
			}
		}
	}
	growing := remaining != 0
	for remaining > 0 {
		start := x.hint
		if list.n != 0 {
			prev := list.runs[list.n-1]
			start = prev.at + prev.n
		}
		cl := v.firstFree(x.bitmap, start, x.count)
		if cl == x.count {
			cl = v.firstFree(x.bitmap, 1, x.count)
		}
		if v.err != fs.OK {
			return v.err
		}
		if cl == x.count {
			return fs.NoSpace
		}
		if cl == 0 {
			return fs.Corrupt
		}
		v.setBit(x.bitmap, cl, true)
		if r := list.add(cl, 1); r != fs.OK {
			return r
		}
		x.hint = cl + 1
		remaining--
	}
	// Grow the MFT in runs of records. Interleaving single-record
	// allocations and file data would fill its mapping pairs after a
	// few hundred files. Only take a contiguous free suffix and keep
	// both the initialized and logical sizes at the requested EOF.
	if growing && reserve != 0 {
		last := &list.runs[list.n-1]
		limit := ceil(min(v.bytes, size+reserve), x.unit)
		for need < limit && last.at+last.n < x.count {
			cl := last.at + last.n
			if v.bit(x.bitmap, cl) {
				break
			}
			v.setBit(x.bitmap, cl, true)
			if v.err != fs.OK {
				return v.err
			}
			last.n++
			need++
			x.hint = cl + 1
		}
	}
	var buf ntFile
	buf[8] = 1
	start := ntHeader(buf[:], 64, m.dir() && kind >= ntRoot)
	put64(buf[24:], need-1)
	put16(buf[32:], uint16(start))
	put64(buf[40:], need*x.unit)
	put64(buf[48:], size)
	put64(buf[56:], size)
	n := list.encode(buf[start:])
	if n == 0 {
		return fs.Unsupported
	}
	move := a != nil && a[8] == 0
	if r := m.set(kind, buf[:ntAlign(start+n)]); r != fs.OK {
		return r
	}
	a = m.attr(kind)
	if move {
		if r := v.ntAccess(a, 0, saved[:valid], payload); r != fs.OK {
			return r
		}
	}
	// A write that covers the new suffix will stage it immediately.
	// Still initialize the entire gap before it, including any part
	// of the old stream beyond its valid data length.
	for valid < zeroTo {
		n := min(zeroTo-valid, pageSize)
		if r := v.ntAccess(a, valid, v.zeros[:n], payload); r != fs.OK {
			return r
		}
		valid += n
	}
	return v.err
}
