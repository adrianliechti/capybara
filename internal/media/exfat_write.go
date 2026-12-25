package media

import "github.com/adrianliechti/capybara/internal/fs"

func (v *Volume) exAlloc(prefer uint32) uint32 {
	x := &v.ex
	i := uint64(x.count)
	if x.valid(prefer) && !v.bit(x.bitmap, uint64(prefer-2)) {
		i = uint64(prefer - 2)
	} else {
		i = v.firstFree(x.bitmap, x.hint, uint64(x.count))
		if i == uint64(x.count) && x.hint != 0 {
			i = v.firstFree(x.bitmap, 0, uint64(x.count))
		}
	}
	if i == uint64(x.count) {
		v.fail(fs.NoSpace)
		return 0
	}
	cl := uint32(i + 2)
	if cl >= x.mapFirst && cl < x.mapEnd || cl >= x.caseFirst && cl < x.caseEnd || uint64(cl) == v.root.id {
		v.fail(fs.Corrupt)
		return 0
	}
	v.setBit(x.bitmap, i, true)
	x.hint = i + 1
	return cl
}

func (v *Volume) exResize(f *node, size uint64) fs.Result {
	x := &v.ex
	if r := v.exValidate(f.stream()); r != fs.OK {
		return r
	}
	old, want := ceil(f.size, x.unit), ceil(size, x.unit)
	if want > uint64(x.count) {
		return fs.NoSpace
	}
	first := uint32(f.id)
	if old > want {
		// Cut a chain only after checking that the part being dropped
		// really belongs to the file, right through to its end marker.
		cur := exCursor{}
		cl := first
		if want > 0 {
			v.exAt(f.stream(), (want-1)*x.unit, &cur)
			if f.ex.flat {
				cl = cur.cl + 1
			} else {
				cl = v.exNext(cur.cl)
				v.exLink(cur.cl, exEnd)
			}
		}
		for i := want; i < old; i++ {
			if !v.exUsed(cl) || uint64(cl) == v.root.id {
				return fs.Corrupt
			}
			next := cl + 1
			if !f.ex.flat {
				next = v.exNext(cl)
				if (next == exEnd) != (i+1 == old) {
					return fs.Corrupt
				}
				v.exLink(cl, 0)
			}
			v.setBit(x.bitmap, uint64(cl-2), false)
			x.hint = min(x.hint, uint64(cl-2))
			cl = next
		}
		if want == 0 {
			f.id, f.ex.flat = 0, false
		}
	}
	if old < want {
		var cur exCursor
		if old != 0 {
			v.exAt(f.stream(), (old-1)*x.unit, &cur)
			if !f.ex.flat && v.exNext(cur.cl) != exEnd {
				return fs.Corrupt
			}
		}
		last := cur.cl
		for i := old; i < want && v.err == fs.OK; i++ {
			cl := v.exAlloc(last + 1)
			if v.err != fs.OK {
				return v.err
			}
			if i == 0 {
				f.id, f.ex.flat = uint64(cl), true
				first = cl
			} else if f.ex.flat && cl != last+1 {
				// A formerly contiguous stream now needs FAT links.
				for j := first; j < last && v.err == fs.OK; j++ {
					if !v.exUsed(j) {
						return fs.Corrupt
					}
					v.exLink(j, j+1)
				}
				f.ex.flat = false
			}
			if !f.ex.flat {
				v.exLink(last, cl)
				v.exLink(cl, exEnd)
			}
			if f.dir() {
				v.zero(x.at(cl), x.unit, directory)
			}
			last = cl
			if f.id == v.root.id {
				x.newTail = cl
			}
		}
	}
	f.size = size
	f.ex.valid = min(f.ex.valid, size)
	return v.err
}

func (v *Volume) exWrite(f node, off uint64, data []byte, size, now uint64) fs.Result {
	if r := v.exResize(&f, size); r != fs.OK {
		return r
	}
	// Data beyond ValidDataLength reads as zero. Do not expose old
	// contents of allocated clusters when writing after a hole.
	if len(data) != 0 {
		for at := f.ex.valid; at < off && v.err == fs.OK; {
			n := min(off-at, v.ex.unit-at%v.ex.unit)
			v.zero(v.exFileAt(f.stream(), at), n, payload)
			at += n
		}
		for len(data) > 0 && v.err == fs.OK {
			n := min(uint64(len(data)), v.ex.unit-off%v.ex.unit)
			v.stage(v.exFileAt(f.stream(), off), data[:n], payload)
			off, data = off+n, data[n:]
		}
		f.ex.valid = max(f.ex.valid, off)
	}
	v.exUpdate(f, now)
	v.ex.updated = f.stream()
	return v.err
}

// exFAT stores local calendar fields, a signed quarter-hour offset and
// hundredths within a two-second interval. New timestamps use UTC.
func monthDays(y, m int) int {
	switch m {
	case 2:
		if y%4 == 0 && (y%100 != 0 || y%400 == 0) {
			return 29
		}
		return 28
	case 4, 6, 9, 11:
		return 30
	}
	return 31
}

const exEpoch = 315532800

func exTime(b []byte, cs, tz byte) uint64 {
	date, t := int(u16(b[2:])), int(u16(b))
	y, m, d := 1980+(date>>9), (date>>5)&15, date&31
	if m < 1 || m > 12 || d < 1 || d > monthDays(y, m) || cs > 199 || t>>11 > 23 || t>>5&63 > 59 || t&31 > 29 {
		return 0
	}
	days := d - 1
	for i := 1980; i < y; i++ {
		days += 337 + monthDays(i, 2)
	}
	for i := 1; i < m; i++ {
		days += monthDays(y, i)
	}
	sec := exEpoch + days*86400 + (t>>11)*3600 + ((t>>5)&63)*60 + (t&31)*2
	if tz&128 != 0 {
		sec -= int(int8(tz<<1)>>1) * 900
	}
	return uint64(sec)*1e9 + uint64(cs)*1e7
}

func exStamp(e []byte, now uint64, newFile bool) {
	sec := min(max(int(now/1e9), exEpoch), 4354819199)
	days := (sec - exEpoch) / 86400
	y, m := 1980, 1
	for days >= 337+monthDays(y, 2) {
		days -= 337 + monthDays(y, 2)
		y++
	}
	for days >= monthDays(y, m) {
		days -= monthDays(y, m)
		m++
	}
	put16(e[12:], uint16((sec/3600%24)<<11|(sec/60%60)<<5|sec%60/2))
	put16(e[14:], uint16((y-1980)<<9|m<<5|(days+1)))
	e[21], e[23] = byte((sec%2)*100+int(now/1e7%100)), 0x80
	if newFile {
		copy(e[8:12], e[12:16])
		copy(e[16:20], e[12:16])
		e[20], e[22], e[24] = e[21], 0x80, 0x80
	}
}
