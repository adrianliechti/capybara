package media

import "github.com/adrianliechti/capybara/internal/fs"

const (
	apInodeRecord     = 3
	apXattrRecord     = 4
	apExtentRecord    = 8
	apDirectoryRecord = 9
)

// An inode's variable-sized fields have a compact descriptor list and
// 8-byte-aligned values. The data-stream field carries the logical size.
func apField(b []byte, kind byte) ([]byte, fs.Result) {
	if len(b) == 0 {
		return nil, fs.OK
	}
	if len(b) < 4 {
		return nil, fs.Corrupt
	}
	n, used := int(u16(b)), int(u16(b[2:]))
	off := 4 + 4*n
	if off+used > len(b) {
		return nil, fs.Corrupt
	}
	end := off + used
	for i := 0; i < n; i++ {
		f := b[4+i*4:]
		size := int(u16(f[2:]))
		if size > end-off {
			return nil, fs.Corrupt
		}
		if f[0] == kind {
			return b[off : off+size], fs.OK
		}
		off += (size + 7) &^ 7
	}
	return nil, fs.OK
}

func (v *Volume) apInode(id uint64) (node, fs.Result) {
	var c apCursor
	if r := v.apSeek(&c, v.ap.inode[:v.ap.unit], id, apInodeRecord); r != fs.OK {
		return node{}, r
	}
	_, b, r := v.apNext(&c, id, apInodeRecord)
	if r != fs.OK {
		return node{}, r
	}
	if len(b) < 92 {
		return node{}, fs.Corrupt
	}
	mode := u16(b[80:])
	f := node{id: id, streamID: u64(b[8:]), modified: u64(b[24:]), mode: uint64(mode & 0777)}
	switch mode & 0170000 {
	case 0040000:
		f.mode |= fs.HostDir
	case 0100000:
		if u32(b[68:])&0x20 != 0 {
			return node{}, fs.Unsupported
		} // decmpfs
		d, r := apField(b[92:], 8)
		if r != fs.OK {
			return node{}, r
		}
		if d != nil {
			if len(d) != 40 || f.streamID == 0 || f.streamID > apMask {
				return node{}, fs.Corrupt
			}
			f.size = u64(d)
		}
	default:
		return node{}, fs.Unsupported
	}
	return f, fs.OK
}

func (v *Volume) apName(key []byte) ([]byte, fs.Result) {
	if len(key) < 11 {
		return nil, fs.Corrupt
	}
	start, n := 10, int(u16(key[8:]))
	if v.ap.flags&9 != 0 {
		start, n = 12, n&1023
	}
	if n < 2 || n+start != len(key) || key[len(key)-1] != 0 {
		return nil, fs.Corrupt
	}
	return key[start : len(key)-1], fs.OK
}

func (v *Volume) apScan(d node, q *query) fs.Result {
	var c apCursor
	if r := v.apSeek(&c, v.ap.page[:v.ap.unit], d.id, apDirectoryRecord); r != fs.OK {
		return r
	}
	for {
		key, val, r := v.apNext(&c, d.id, apDirectoryRecord)
		if r == fs.NotFound {
			return fs.OK
		}
		if r != fs.OK {
			return r
		}
		name, r := v.apName(key)
		if r != fs.OK || len(val) < 18 {
			return fs.Corrupt
		}
		if !v.match(q, name) {
			continue
		}
		if q.empty {
			q.found = true
			return fs.OK
		}
		f, r := v.apInode(u64(val))
		if r == fs.Unsupported && len(q.name) == 0 {
			f = node{locked: true}
		} else if r != fs.OK {
			return r
		}
		if v.visit(q, name, f) {
			return fs.OK
		}
	}
}

func (v *Volume) apRead(f node, off uint64, data []byte) fs.Result {
	var c apCursor
	if r := v.apPosition(&c, v.ap.page[:v.ap.unit], f.streamID, apExtentRecord, off); r != fs.OK {
		return r
	}
	x := &v.ap
	end := uint64(0)
	for len(data) > 0 {
		key, val, r := v.apNext(&c, f.streamID, apExtentRecord)
		if r == fs.NotFound {
			return fs.Corrupt
		}
		if r != fs.OK {
			return r
		}
		if len(key) != 16 || len(val) != 24 {
			return fs.Corrupt
		}
		if u64(val)>>56 != 0 || u64(val[16:]) != 0 {
			return fs.Unsupported
		}
		start, size, block := u64(key[8:]), u64(val), u64(val[8:])
		if size == 0 || size%x.unit != 0 || start%x.unit != 0 || start > off || end != 0 && start != end || size > ^uint64(0)-start || block >= x.blocks || block != 0 && size/x.unit > x.blocks-block {
			return fs.Corrupt
		}
		end = start + size
		if end <= off {
			return fs.Corrupt
		}
		n := min(end-off, uint64(len(data)))
		if block == 0 {
			clear(data[:n])
		} else if !v.read(block*x.unit+off-start, data[:n]) {
			return v.err
		}
		off, data = off+n, data[n:]
	}
	return fs.OK
}

func apFoldEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i, c := range a {
		d := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 32
		}
		if d >= 'A' && d <= 'Z' {
			d += 32
		}
		if c != d {
			return false
		}
	}
	return true
}
