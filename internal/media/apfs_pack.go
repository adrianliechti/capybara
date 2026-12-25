package media

import "github.com/adrianliechti/capybara/internal/fs"

const (
	apCIB        = 7
	apFree       = 9
	apRefs       = 15
	apSnaps      = 16
	apReaper     = 17
	apMapLimit   = 111 // fixed key/value pairs in a 4 KiB object map root
	apQueueLimit = 142
)

// New trees use a compact table with no freelist holes. Offsets in the
// value column run backwards from the end of the node (before the footer).
type apPack struct {
	b                                  []byte
	base, end, n, keys, values, stride int
}

func apTable(entries int) int { return max(8, (entries+7)&^7) * 8 }

func apNewPack(b []byte, sub uint32, root, leaf bool, entries int) apPack {
	clear(b)
	flags, size, end := uint16(0), apTable(entries), len(b)
	if root {
		flags |= 1
		end -= 40
	}
	if leaf {
		flags |= 2
	} else {
		put16(b[34:], 1)
	}
	stride := 8
	if sub == apOmap || sub == apFree {
		flags |= 4
		stride = 4
		size = 112 * 4
		if sub == apFree {
			size = 144 * 4
		}
	}
	put16(b[32:], flags)
	put16(b[42:], uint16(size))
	put16(b[48:], 0xffff)
	put16(b[52:], 0xffff)
	p := apPack{b: b, base: 56 + size, end: end, stride: stride}
	if root {
		f := b[end:]
		put32(f[4:], uint32(len(b)))
		switch sub {
		case apOmap:
			put32(f, 18)
			put32(f[8:], 16)
			put32(f[12:], 16)
		case apFree:
			put32(f, 14)
			put32(f[8:], 16)
			put32(f[12:], 8)
		case apFiles:
			put32(f, 66)
		case apRefs:
			put32(f, 82)
		}
	}
	return p
}

func (p *apPack) add(key, val []byte) bool {
	if 56+(p.n+1)*p.stride > p.base || p.base+p.keys+len(key)+p.values+len(val) > p.end {
		return false
	}
	t := p.b[56+p.n*p.stride:]
	put16(t, uint16(p.keys))
	t = t[2:]
	if p.stride == 8 {
		put16(t, uint16(len(key)))
		put16(t[4:], uint16(len(val)))
		t = t[2:]
	}
	copy(p.b[p.base+p.keys:], key)
	p.keys += len(key)
	p.values += len(val)
	if len(val) == 0 {
		put16(t, 0xffff)
	} else {
		put16(t, uint16(p.values))
		copy(p.b[p.end-p.values:], val)
	}
	p.n++
	return true
}

// Write a complete leaf, including a root with no children. Physical
// references all have 8-byte keys and 20-byte values, so we can check
// space once and encode each directly at its final offset.
func (p *apPack) records(e *apEdit, sub uint32, first, end int) bool {
	n := end - first
	if p.n != 0 || p.stride != 8 || 56+n*8 > p.base {
		return false
	}
	if sub == apRefs {
		if p.base+28*n > p.end {
			return false
		}
		for i, ref := range e.refs[first:end] {
			offset := (i + 1) * 20
			put64(p.b[56+i*8:], uint64(i*8)|8<<16|uint64(offset)<<32|20<<48)
			put64(p.b[p.base+i*8:], 2<<60|ref.at)
			v := p.b[p.end-offset:]
			put64(v, 1<<60|ref.blocks)
			put64(v[8:], ref.owner)
			put32(v[16:], 1)
		}
		p.n, p.keys, p.values = n, 8*n, 20*n
		return true
	}
	for _, s := range e.files.slots[first:end] {
		at := int(s.at)
		if s.key == 16 && s.val == 24 {
			// File extents dominate the catalog on fragmented files.
			if p.base+p.keys+40+p.values > p.end {
				return false
			}
			p.values += 24
			put64(p.b[56+p.n*8:], uint64(p.keys)|16<<16|uint64(p.values)<<32|24<<48)
			r := e.files.data[at : at+40]
			copy(p.b[p.base+p.keys:p.base+p.keys+16], r[:16])
			copy(p.b[p.end-p.values:p.end-p.values+24], r[16:])
			p.n++
			p.keys += 16
			continue
		}
		val := at + int(s.key)
		if !p.add(e.files.data[at:val], e.files.data[val:val+int(s.val)]) {
			return false
		}
	}
	return true
}

func (p *apPack) close(entries, nodes uint64, longestKey, longestValue int) {
	put32(p.b[36:], uint32(p.n))
	put16(p.b[44:], uint16(p.keys))
	put16(p.b[46:], uint16(p.end-p.base-p.keys-p.values))
	if p.end < len(p.b) {
		f := p.b[p.end:]
		put32(f[16:], uint32(longestKey))
		put32(f[20:], uint32(longestValue))
		put64(f[24:], entries)
		put64(f[32:], nodes)
	}
}

// Pin a complete new object before filling it. There is exactly one
// writer per block in a checkpoint. Even a failed pack leaves the old
// tree untouched because the unpublished pages are discarded together.
func (v *Volume) apDraft(at uint64, phase byte) *page {
	if v.readOnly {
		v.fail(fs.ReadOnly)
		return nil
	}
	if at == 0 || at >= v.ap.blocks || v.ap.unit != pageSize {
		v.fail(fs.Corrupt)
		return nil
	}
	if !v.valid(at*pageSize, pageSize) {
		return nil
	}
	p := v.fetch(at*pageSize, true)
	if p == nil {
		return nil
	}
	if p.pinned {
		v.fail(fs.Corrupt)
		return nil
	}
	v.revised(p)
	p.all(phase)
	v.pinPage(p)
	return p
}

func (v *Volume) apSeal(p *page, oid uint64, typ, sub uint32) {
	b := p.data[:]
	put64(b[8:], oid)
	put64(b[16:], v.ap.xid+1)
	put32(b[24:], typ)
	put32(b[28:], sub)
	put64(b, apCheck(b))
	p.verified = true
}

// Only the final superblock is staged in the release phase. Failure at
// any earlier stage leaves the previous checkpoint's reachability intact.
func (v *Volume) apStage(at, oid uint64, typ, sub uint32, b []byte) {
	phase := byte(payload)
	if typ == apEphemeral|apContainer {
		phase = release
	}
	p := v.apDraft(at, phase)
	if p != nil {
		copy(p.data[:], b)
		v.apSeal(p, oid, typ, sub)
		copy(b[:32], p.data[:32]) // keep the working header in step with the checkpoint
	}
}

// Writes deliberately use a smaller subset of the reader's B-tree
// layouts. Only ordinary, unsealed, 4 KiB roots with at most one level
// below the root can be completely checked and rebuilt in one transaction.
func apWritableTree(b []byte, sub uint32, root bool) (apTree, fs.Result) {
	t, r := apOpenTree(b, root, sub == apOmap || sub == apFree)
	if r != fs.OK {
		return t, r
	}
	if u16(b[32:])&^uint16(7) != 0 || t.level > 1 || (!root || t.fixed) && t.level != 0 {
		return t, fs.Unsupported
	}
	if root {
		f := b[t.end:]
		flags := uint32(82)
		switch sub {
		case apOmap:
			flags = 18
		case apFree:
			flags = 14
		case apFiles:
			flags = 66
		}
		if u32(f) != flags || !t.fixed && u64(f[8:]) != 0 {
			return t, fs.Unsupported
		}
		if t.level == 0 && (u64(f[24:]) != uint64(t.entries) || u64(f[32:]) != 1) {
			return t, fs.Corrupt
		}
	}
	// Refuse aliased key/value storage, including records on opposite
	// sides of a corrupt free-space entry.
	var occupied [pageSize / 8]byte
	for i := 0; i < t.entries; i++ {
		k, val, r := t.item(i)
		if r != fs.OK {
			return t, r
		}
		d := b[t.table:]
		stride, offset := 8, 4
		if t.fixed {
			stride, offset = 4, 2
		}
		d = d[stride*i:]
		if !apMarkRange(occupied[:], uint64(t.keys)+uint64(u16(d)), uint64(len(k))) ||
			len(val) != 0 && !apMarkRange(occupied[:], uint64(t.end-int(u16(d[offset:]))), uint64(len(val))) {
			return t, fs.Corrupt
		}
	}
	return t, fs.OK
}
