package media

import "github.com/adrianliechti/capybara/internal/fs"

// exFAT has one allocation bitmap for both kinds of streams. A contiguous
// (NoFatChain) stream need not have any meaningful entries in the FAT.
type exfat struct {
	newTail                              uint32
	updated                              exStream
	last                                 exStream
	cursor                               exCursor
	seek                                 [128]struct{ cl, anchor uint32 }
	nseek                                int
	stride                               uint64
	checked                              exStream
	tail                                 uint32
	fat, heap, unit, bitmap              uint64
	count                                uint32
	mapFirst, mapEnd, caseFirst, caseEnd uint32
	hint, rootSize                       uint64
}

type exStream struct {
	first uint32
	flat  bool
	size  uint64
}

type exLocation struct {
	parent        exStream
	offset, valid uint64
	flat          bool
}

func (n node) stream() exStream { return exStream{uint32(n.id), n.ex.flat, n.size} }

func (v *Volume) exMount() fs.Result {
	b := v.buffer[:sector]
	if !v.read(0, b) || string(b[3:11]) != "EXFAT   " || u16(b[510:]) != 0xaa55 {
		return fs.Corrupt
	}
	if b[108] < 9 || b[108] > 12 || b[109] > 25-b[108] || (b[110] != 1 && b[110] != 2) || u16(b[104:]) != 0x100 {
		return fs.Unsupported
	}
	for _, c := range b[11:64] {
		if c != 0 {
			return fs.Corrupt
		}
	}
	logical := uint64(1) << b[108]
	length := u64(b[72:])
	if length > v.bytes/logical {
		return fs.Corrupt
	}
	v.bytes = length * logical
	x := &v.ex
	x.unit = logical << b[109]
	x.fat = uint64(u32(b[80:])) * logical
	fatSize := uint64(u32(b[84:])) * logical
	x.heap = uint64(u32(b[88:])) * logical
	x.count = u32(b[92:])
	root := u32(b[96:])
	if x.fat < 24*logical || x.fat+fatSize*uint64(b[110]) > x.heap || x.count < 3 || x.count > 0xfffffff5 ||
		fatSize < (uint64(x.count)+2)*4 || x.heap+uint64(x.count)*x.unit > v.bytes || !x.valid(root) {
		return fs.Corrupt
	}
	active := b[106] & 1
	if b[110] == 1 && active != 0 {
		return fs.Corrupt
	}
	x.fat += uint64(active) * fatSize
	// TexFAT switches allocation maps as a pair. Reading the active pair
	// needs no transaction, writing one safely would require both.
	if b[110] == 2 || u16(b[106:]) != 0 {
		v.readOnly = true
	}
	hexSerial(v.id[:9], uint64(u32(b[100:])))
	// The flags and percentage are the only mutable boot-sector fields.
	boot := v.buffer[:12*logical]
	if !v.read(0, boot) {
		return v.err
	}
	var sum uint32
	for i, c := range boot[:11*logical] {
		if i != 106 && i != 107 && i != 112 {
			sum = (sum>>1 | sum<<31) + uint32(c)
		}
	}
	for i := 11 * logical; i < 12*logical; i += 4 {
		if u32(boot[i:]) != sum {
			return fs.BadData
		}
	}
	// Check extended signatures and the redundant boot region. A usable
	// primary is sufficient for reads, but do not edit a damaged volume.
	for i := uint64(2); i <= 9; i++ {
		if u32(boot[i*logical-4:]) != 0xaa550000 {
			v.readOnly = true
		}
	}
	var main [sector]byte
	copy(main[:], boot)
	if !v.read(12*logical, boot) {
		return v.err
	}
	var backup uint32
	for i, c := range boot[:11*logical] {
		if i != 106 && i != 107 && i != 112 {
			backup = (backup>>1 | backup<<31) + uint32(c)
		}
	}
	if backup != sum || string(boot[:106]) != string(main[:106]) || string(boot[108:112]) != string(main[108:112]) || string(boot[113:sector]) != string(main[113:]) {
		v.readOnly = true
	}
	for i := 11 * logical; i < 12*logical; i += 4 {
		if u32(boot[i:]) != sum {
			v.readOnly = true
		}
	}
	if !v.read(x.fat, b[:8]) {
		return v.err
	}
	if u32(b) != 0xfffffff8 || u32(b[4:]) != 0xffffffff {
		v.readOnly = true
	}
	v.root = node{id: uint64(root), mode: fs.HostDir | 0755}
	// The root has no stream extension. Its FAT chain gives its length.
	for cl := root; cl != exEnd; cl = v.exNext(cl) {
		if v.err != fs.OK || v.root.size >= exMaxDir || v.root.size >= uint64(x.count)*x.unit {
			return fs.Corrupt
		}
		v.root.size += x.unit
		x.tail = cl
	}
	label := false
	var caseSum uint32
	var caseBytes uint64
	var cur exCursor
	for off := uint64(0); off < v.root.size; off += 32 {
		at := v.exAt(v.root.stream(), off, &cur)
		e := b[:32]
		if !v.read(at, e) {
			return v.err
		}
		if e[0] == 0 {
			break
		}
		switch e[0] {
		case 0x83:
			if label || e[1] > 11 {
				return fs.Corrupt
			}
			label = true
			v.setLabel(utf8name(v.entry.Name[:], e[2:2+2*int(e[1])]))
		case 0x81:
			if e[1] > 1 {
				return fs.Corrupt
			}
			if e[1] != active {
				continue
			}
			if x.mapFirst != 0 || u64(e[24:]) != ceil(uint64(x.count), 8) {
				return fs.Corrupt
			}
			x.mapFirst = u32(e[20:])
			x.mapEnd = v.exSystemEnd(x.mapFirst, u64(e[24:]))
			x.bitmap = x.at(x.mapFirst)
		case 0x82:
			caseBytes = u64(e[24:])
			if x.caseFirst != 0 || caseBytes == 0 || caseBytes > 131072 || caseBytes%2 != 0 {
				return fs.Corrupt
			}
			caseSum = u32(e[4:])
			x.caseFirst = u32(e[20:])
			x.caseEnd = v.exSystemEnd(x.caseFirst, caseBytes)
		case 0x85:
			off += uint64(e[1]) * 32
		default:
			if e[0]&0xe0 == 0x80 {
				return fs.Unsupported
			}
		}
	}
	if v.err != fs.OK || x.mapFirst == 0 || x.caseFirst == 0 || x.mapFirst < x.caseEnd && x.caseFirst < x.mapEnd {
		return fs.Corrupt
	}
	for _, span := range [2][2]uint32{{x.mapFirst, x.mapEnd}, {x.caseFirst, x.caseEnd}} {
		for cl := span[0]; cl < span[1]; cl++ {
			if !v.bit(x.bitmap, uint64(cl-2)) {
				return fs.Corrupt
			}
		}
	}
	if r := v.exValidate(v.root.stream()); r != fs.OK {
		return r
	}
	return v.exUpcase(x.at(x.caseFirst), caseBytes, caseSum)
}

const (
	exEnd    = 0xffffffff
	exMaxDir = 256 << 20
)

func (x *exfat) valid(cl uint32) bool { return cl >= 2 && cl-2 < x.count }
func (x *exfat) at(cl uint32) uint64  { return x.heap + uint64(cl-2)*x.unit }

func (v *Volume) exUsed(cl uint32) bool {
	x := &v.ex
	return x.valid(cl) && !(cl >= x.mapFirst && cl < x.mapEnd || cl >= x.caseFirst && cl < x.caseEnd) && v.bit(x.bitmap, uint64(cl-2))
}

// The allocation bitmap and up-case table must be separate from file
// data. Only mount layouts where each system file occupies a single run.
func (v *Volume) exSystemEnd(first uint32, n uint64) uint32 {
	x := &v.ex
	if !x.valid(first) || ceil(n, x.unit) > uint64(x.count-(first-2)) {
		v.fail(fs.Corrupt)
		return 0
	}
	end := first + uint32(ceil(n, x.unit))
	for cl := first; cl < end; cl++ {
		next := v.exNext(cl)
		if cl+1 < end && next != cl+1 || cl+1 == end && next != exEnd {
			v.fail(fs.Unsupported)
			return 0
		}
	}
	return end
}

func (v *Volume) exUpcase(at, n uint64, want uint32) fs.Result {
	var sum uint32
	i, skip := 0, false
	for n > 0 {
		b := v.buffer[:min(n, fs.MaxSize)]
		if !v.read(at, b) {
			return v.err
		}
		for j, c := range b {
			sum = (sum>>1 | sum<<31) + uint32(c)
			if j&1 == 0 {
				continue
			}
			code := u16(b[j-1:])
			if i >= len(v.upcase) {
				return fs.Corrupt
			}
			if skip {
				if code == 0 || i+int(code) > len(v.upcase) {
					return fs.Corrupt
				}
				for range code {
					v.upcase[i] = uint16(i)
					i++
				}
				skip = false
			} else if code == 0xffff && i != 65535 {
				skip = true
			} else {
				v.upcase[i] = code
				i++
			}
		}
		n -= uint64(len(b))
		at += uint64(len(b))
	}
	if sum != want || i != len(v.upcase) || skip || !v.safeUpcase() {
		return fs.BadData
	}
	return fs.OK
}

func (v *Volume) exMark(dirty bool) {
	b := v.marker[:sector]
	if !v.markerValid && !v.raw(0, b, false) {
		return
	}
	if string(b[3:11]) != "EXFAT   " || u16(b[510:]) != 0xaa55 || dirty && u16(b[106:]) != 0 || !dirty && u16(b[106:]) != 2 {
		v.fail(fs.Corrupt)
		return
	}
	if dirty {
		b[106] |= 2
	} else {
		b[106] &^= 2
		b[112] = 0xff // percentage unknown
	}
	v.raw(0, b, true)
}

func (v *Volume) exSpace() (uint64, uint64) {
	x := &v.ex
	return uint64(x.count) * x.unit, v.freeBits(x.bitmap, uint64(x.count)) * x.unit
}

func (v *Volume) exNext(cl uint32) uint32 {
	x := &v.ex
	var b [4]byte
	if !x.valid(cl) || !v.read(x.fat+uint64(cl)*4, b[:]) {
		v.fail(fs.Corrupt)
		return exEnd
	}
	next := u32(b[:])
	if next >= 0xfffffff8 {
		return exEnd
	}
	if !x.valid(next) || next == cl {
		v.fail(fs.Corrupt)
		return exEnd
	}
	return next
}

func (v *Volume) exLink(cl, next uint32) {
	v.ex.last = exStream{}
	var b [4]byte
	put32(b[:], next)
	v.stage(v.ex.fat+uint64(cl)*4, b[:], allocation)
}

type exCursor struct {
	cl, anchor uint32
	index      uint64
}

func (v *Volume) exAt(s exStream, off uint64, c *exCursor) uint64 {
	x := &v.ex
	idx := off / x.unit
	if off >= s.size || idx >= uint64(x.count) || !x.valid(s.first) {
		v.fail(fs.Corrupt)
		return 0
	}
	if s.flat {
		if idx >= uint64(x.count-(s.first-2)) {
			v.fail(fs.Corrupt)
			return 0
		}
		c.cl = s.first + uint32(idx)
	} else {
		if c.cl == 0 || idx < c.index {
			c.cl, c.anchor, c.index = s.first, s.first, 0
		}
		for ; c.index < idx; c.index++ {
			if x.mapFirst != 0 && x.caseFirst != 0 && !v.exUsed(c.cl) {
				v.fail(fs.Corrupt)
				return 0
			}
			c.cl = v.exNext(c.cl)
			if c.cl == exEnd || c.anchor == c.cl || c.cl == uint32(v.root.id) {
				v.fail(fs.Corrupt)
				return 0
			}
			if (c.index+1)&c.index == 0 {
				c.anchor = c.cl
			}
		}
	}
	if x.mapFirst != 0 && x.caseFirst != 0 && !v.exUsed(c.cl) {
		v.fail(fs.Corrupt)
		return 0
	}
	return x.at(c.cl) + off%x.unit
}

// Retain a bounded set of positions in the last data chain. Preserve
// the cycle detector's anchor at each position. Directory lookups and
// validation before a mutation still walk their own independent cursors.
func (v *Volume) exFileAt(s exStream, off uint64) uint64 {
	x := &v.ex
	if s.flat {
		var c exCursor
		return v.exAt(s, off, &c)
	}
	if x.last != s {
		x.last, x.cursor, x.nseek = s, exCursor{}, 0
		x.stride = ceil(ceil(s.size, x.unit), uint64(len(x.seek)))
	}
	if off < s.size {
		idx := off / x.unit
		point := int(idx / x.stride)
		if point != 0 && point <= x.nseek && (idx < x.cursor.index || x.cursor.index < uint64(point)*x.stride) {
			pos := x.seek[point-1]
			x.cursor = exCursor{pos.cl, pos.anchor, uint64(point) * x.stride}
		}
		for x.nseek < point {
			at := uint64(x.nseek+1) * x.stride * x.unit
			v.exAt(s, at, &x.cursor)
			if v.err != fs.OK {
				return 0
			}
			pos := &x.seek[x.nseek]
			pos.cl, pos.anchor = x.cursor.cl, x.cursor.anchor
			x.nseek++
		}
	}
	return v.exAt(s, off, &x.cursor)
}

func (v *Volume) exRead(f node, off uint64, data []byte) fs.Result {
	x := &v.ex
	for len(data) > 0 && off < f.ex.valid {
		at := v.exFileAt(f.stream(), off)
		limit := min(f.ex.valid-off, uint64(len(data)), uint64(len(v.bulk)))
		n := min(x.unit-off%x.unit, limit)
		for n < limit && v.exFileAt(f.stream(), off+n) == at+n {
			n = min(n+x.unit, limit)
		}
		if !v.read(at, data[:n]) {
			return v.err
		}
		data, off = data[n:], off+n
	}
	clear(data)
	return fs.OK
}

// Before changing a stream, check its entire allocation. An early EOF,
// a cycle, or a chain with a surplus tail must not free someone else's
// clusters. A chain which crosses the root shares its final cluster.
func (v *Volume) exValidate(s exStream) fs.Result {
	x := &v.ex
	if s.size == 0 {
		if s.first != 0 {
			return fs.Corrupt
		}
		return fs.OK
	}
	if !x.valid(s.first) || s.size > uint64(x.count)*x.unit {
		return fs.Corrupt
	}
	if s == x.checked {
		return fs.OK
	}
	n := ceil(s.size, x.unit)
	if s.flat {
		if n > uint64(x.count-(s.first-2)) {
			return fs.Corrupt
		}
		end := s.first + uint32(n)
		if s.first < x.mapEnd && x.mapFirst < end || s.first < x.caseEnd && x.caseFirst < end {
			return fs.Corrupt
		}
		for cl, steps := uint32(v.root.id), uint64(0); cl != exEnd; cl, steps = v.exNext(cl), steps+1 {
			if steps >= exMaxDir/x.unit {
				return fs.Corrupt
			}
			if cl >= s.first && cl < end {
				return fs.Corrupt
			}
		}
		if v.firstFree(x.bitmap, uint64(s.first-2), uint64(end-2)) != uint64(end-2) {
			return fs.Corrupt
		}
		return v.err
	}
	var cur exCursor
	v.exAt(s, s.size-1, &cur)
	if v.err != fs.OK {
		return v.err
	}
	if cur.cl == x.tail && s.first != uint32(v.root.id) || v.exNext(cur.cl) != exEnd {
		return fs.Corrupt
	}
	return v.err
}
