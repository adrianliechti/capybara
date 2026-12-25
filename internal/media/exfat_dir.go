package media

import "github.com/adrianliechti/capybara/internal/fs"

// A normal exFAT entry set consists of a file entry, one stream and up
// to 17 filename entries. Changes preserve the original attributes and
// timestamps. Never discard an unknown secondary entry during an edit.
const exSetSize = 256 * 32

func exSum(set []byte) uint16 {
	var sum uint16
	for i, c := range set {
		if i != 2 && i != 3 {
			sum = (sum>>1 | sum<<15) + uint16(c)
		}
	}
	return sum
}

func (v *Volume) exHash(s []byte) uint16 {
	var sum uint16
	for len(s) >= 2 {
		value := v.upcase[u16(s)]
		sum = (sum>>1 | sum<<15) + value&255
		sum = (sum>>1 | sum<<15) + value>>8
		s = s[2:]
	}
	return sum
}

func (v *Volume) exSet(parent exStream, off uint64, cur *exCursor, b []byte) []byte {
	if !v.read(v.exAt(parent, off, cur), b[:32]) {
		return nil
	}
	if b[0] != 0x85 {
		return b[:32]
	}
	n := (1 + int(b[1])) * 32
	if n < 96 || off+uint64(n) > parent.size {
		v.fail(fs.Corrupt)
		return nil
	}
	if n > len(b) {
		v.fail(fs.Unsupported)
		return nil
	}
	for i := 32; i < n; i += 32 {
		if !v.read(v.exAt(parent, off+uint64(i), cur), b[i:i+32]) {
			return nil
		}
	}
	if b[32] != 0xc0 || u16(b[2:]) != exSum(b[:n]) {
		v.fail(fs.BadData)
		return nil
	}
	return b[:n]
}

func (v *Volume) exScan(d node, q *query) fs.Result {
	var buf [exSetSize]byte
	var raw [510]byte
	var cur exCursor
	parent := d.stream()
	if r := v.exValidate(parent); r != fs.OK {
		return r
	}
	for off := uint64(0); off < parent.size; {
		e := v.exSet(parent, off, &cur, buf[:])
		if e == nil {
			return v.err
		}
		at := off
		off += uint64(len(e))
		if e[0] == 0 {
			// A hidden live entry makes an apparent empty directory
			// unsafe to release. Scan the tail only for rmdir.
			if q.empty {
				for ; off < parent.size; off += 32 {
					if !v.read(v.exAt(parent, off, &cur), buf[:1]) {
						return v.err
					}
					if buf[0]&0x80 != 0 {
						return fs.Corrupt
					}
				}
			}
			break
		}
		if e[0] != 0x85 {
			if e[0]&0x80 != 0 && e[0]&0x20 == 0 && !(d.id == v.root.id && (e[0] == 0x81 || e[0] == 0x82 || e[0] == 0x83)) {
				return fs.Corrupt
			}
			if e[0]&0x80 != 0 && q.empty {
				return fs.NotEmpty
			}
			continue
		}
		if q.empty {
			return fs.NotEmpty
		}
		n := int(e[35]) * 2
		entries := (n + 29) / 30
		if n == 0 || len(e) < (2+entries)*32 {
			return fs.Corrupt
		}
		for i := range entries {
			p := e[64+i*32:]
			if p[0] != 0xc1 || p[1] != 0 {
				return fs.Corrupt
			}
			copy(raw[30*i:], p[2:32])
		}
		for i := (entries + 2) * 32; i < len(e); i += 32 {
			p := e[i : i+32]
			if p[0]&0xe0 != 0xe0 {
				return fs.Corrupt
			}
			if p[0] == 0xe1 {
				cl, size := u32(p[20:]), u64(p[24:])
				if p[1]&1 == 0 || zeroBytes(p[2:18]) || cl == 0 && (size != 0 || p[1]&2 != 0) ||
					cl != 0 && (!v.exUsed(cl) || size > uint64(v.ex.count)*v.ex.unit) ||
					p[1]&2 != 0 && (size == 0 || ceil(size, v.ex.unit) > uint64(v.ex.count-(cl-2))) {
					return fs.Corrupt
				}
			}
		}
		if !zeroBytes(raw[n : entries*30]) {
			return fs.Corrupt
		}
		if v.exHash(raw[:n]) != u16(e[36:]) {
			return fs.BadData
		}
		name := utf8name(v.entry.Name[:], raw[:n])
		if !v.match(q, name) {
			continue
		}
		x := &v.ex
		cl := u32(e[52:])
		f := node{id: uint64(cl), mode: 0644, modified: exTime(e[12:16], e[21], e[23]), size: u64(e[56:])}
		f.ex = exLocation{parent: parent, offset: at, flat: e[33]&2 != 0, valid: u64(e[40:])}
		if f.ex.valid > f.size || f.size > uint64(x.count)*x.unit || f.size == 0 && cl != 0 || f.size > 0 && (!v.exUsed(cl) || f.id == v.root.id || f.id == d.id) {
			return fs.Corrupt
		}
		if e[4]&16 != 0 {
			if f.ex.valid != f.size || f.size%x.unit != 0 || f.size > exMaxDir {
				return fs.Corrupt
			}
			f.mode = fs.HostDir | 0755
		}
		f.locked = u16(e[4:]) & ^uint16(0x37) != 0 || (f.dir() && f.size == 0) || len(e) != (2+entries)*32 || e[33]&^byte(2) != 1 || e[4]&1 != 0 && !f.dir()
		if v.visit(q, name, f) {
			break
		}
	}
	return v.err
}

func (v *Volume) exStore(loc exLocation, b []byte) {
	put16(b[2:], exSum(b))
	var cur exCursor
	for i := 0; i < len(b); i += 32 {
		v.stage(v.exAt(loc.parent, loc.offset+uint64(i), &cur), b[i:i+32], directory)
	}
}

func (v *Volume) exUpdate(f node, now uint64) {
	if f.id == v.root.id {
		v.ex.rootSize = f.size
		return
	}
	var set [exSetSize]byte
	var cur exCursor
	e := v.exSet(f.ex.parent, f.ex.offset, &cur, set[:])
	if len(e) < 96 {
		v.fail(fs.Corrupt)
		return
	}
	e[33] = 1
	if f.ex.flat && f.size != 0 {
		e[33] |= 2
	}
	put64(e[40:], f.ex.valid)
	put32(e[52:], uint32(f.id))
	put64(e[56:], f.size)
	if !f.dir() {
		e[4] |= 32
	}
	exStamp(e, now, false)
	v.exStore(f.ex, e)
}

// Find adjacent unused slots, extending the directory if necessary.
func (v *Volume) exInsert(d node, name, header []byte, now uint64) (node, fs.Result) {
	var raw [510]byte
	n := utf16le(raw[:], name)
	if n == 0 {
		return node{}, fs.BadName
	}
	count := uint64(2 + (n+29)/30)
	var cur exCursor
	var b [1]byte
	off, run := uint64(0), uint64(0)
	for ; off < d.size && run < count; off += 32 {
		if !v.read(v.exAt(d.stream(), off, &cur), b[:]) {
			return node{}, v.err
		}
		if b[0] == 0 {
			break
		}
		if b[0]&128 == 0 {
			run++
		} else {
			run = 0
		}
	}
	// An end marker may be followed by deleted entries, but never
	// consume a live entry hidden behind it. Leave an explicit terminator
	// when inserting across the former end of a directory.
	consumed := off < d.size && run < count
	off -= run * 32
	end := off + count*32
	if consumed {
		for i := off + run*32; i < d.size && i <= end; i += 32 {
			if !v.read(v.exAt(d.stream(), i, &cur), b[:]) {
				return node{}, v.err
			}
			if b[0]&0x80 != 0 {
				return node{}, fs.Corrupt
			}
		}
		if end < d.size {
			v.zero(v.exAt(d.stream(), end, &cur), 32, directory)
		}
	}
	if end > d.size {
		size := ceil(end, v.ex.unit) * v.ex.unit
		if size > exMaxDir {
			return node{}, fs.Full
		}
		if r := v.exResize(&d, size); r != fs.OK {
			return node{}, r
		}
		d.ex.valid = size
		v.exUpdate(d, now)
	}
	var set [exSetSize]byte
	e := set[:count*32]
	copy(e, header[:64])
	e[0], e[1] = 0x85, byte(count-1)
	e[32], e[35] = 0xc0, byte(n/2)
	put16(e[36:], v.exHash(raw[:n]))
	for i := 0; i < n; i += 30 {
		p := e[64+(i/30)*32:]
		p[0] = 0xc1
		copy(p[2:32], raw[i:n])
	}
	f := node{id: uint64(u32(e[52:])), size: u64(e[56:]), mode: 0644}
	f.ex = exLocation{parent: d.stream(), offset: off, valid: u64(e[40:]), flat: e[33]&2 != 0}
	v.exStore(f.ex, e)
	return f, v.err
}

func (v *Volume) exCreate(d node, name []byte, dir bool, now uint64) (node, fs.Result) {
	var head [64]byte
	head[4], head[33] = 32, 1
	if dir {
		f := node{mode: fs.HostDir | 0755}
		if r := v.exResize(&f, v.ex.unit); r != fs.OK {
			return f, r
		}
		head[4], head[33] = 16, 3
		put64(head[40:], v.ex.unit)
		put32(head[52:], uint32(f.id))
		put64(head[56:], v.ex.unit)
	}
	exStamp(head[:], now, true)
	return v.exInsert(d, name, head[:], now)
}

func (v *Volume) exUnlink(f node, buf []byte) fs.Result {
	var cur exCursor
	loc := f.ex
	e := v.exSet(loc.parent, loc.offset, &cur, buf)
	if len(e) < 96 {
		return fs.Corrupt
	}
	cur = exCursor{}
	for i := 0; i < len(e); i += 32 {
		dead := [1]byte{e[i] & 127}
		v.stage(v.exAt(loc.parent, loc.offset+uint64(i), &cur), dead[:], directory)
	}
	return v.err
}

func (v *Volume) exRemove(f node) fs.Result {
	var buf [exSetSize]byte
	if r := v.exUnlink(f, buf[:]); r != fs.OK {
		return r
	}
	return v.exResize(&f, 0)
}

func (v *Volume) exRename(f, dst node, name []byte) fs.Result {
	var buf [exSetSize]byte
	if r := v.exUnlink(f, buf[:]); r != fs.OK {
		return r
	}
	_, r := v.exInsert(dst, name, buf[:], f.modified)
	return r
}
