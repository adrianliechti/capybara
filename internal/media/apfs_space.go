package media

import "github.com/adrianliechti/capybara/internal/fs"

const apChunk = pageSize * 8
const apPerCIB = (pageSize - 40) / 32

// The space manager has two different allocators. The internal pool
// contains chunk-info blocks and chunk bitmaps. Its own bitmap rotates
// through another ring. Ordinary blocks are never taken from either.
type apPending struct {
	xid, at, count uint64
}
type apQueue struct {
	ranges [apQueueLimit]apPending
	n      int
}

func (q *apQueue) add(xid, at, n uint64) fs.Result {
	i := q.n
	for i > 0 && q.ranges[i-1].xid == xid && q.ranges[i-1].at > at {
		i--
	}
	left := i > 0 && q.ranges[i-1].xid == xid && q.ranges[i-1].at+q.ranges[i-1].count == at
	right := i < q.n && q.ranges[i].at == at+n
	if i > 0 && q.ranges[i-1].xid == xid && q.ranges[i-1].at+q.ranges[i-1].count > at ||
		i < q.n && q.ranges[i].at < at+n || n == 0 || at+n < at {
		return fs.Corrupt
	}
	switch {
	case left && right:
		q.ranges[i-1].count += n + q.ranges[i].count
		copy(q.ranges[i:], q.ranges[i+1:q.n])
		q.n--
	case left:
		q.ranges[i-1].count += n
	case right:
		q.ranges[i].at = at
		q.ranges[i].count += n
	case q.n == len(q.ranges):
		return fs.TooLarge
	default:
		copy(q.ranges[i+1:q.n+1], q.ranges[i:q.n])
		q.ranges[i] = apPending{xid, at, n}
		q.n++
	}
	return fs.OK
}

func apMarkRange(b []byte, first, count uint64) bool {
	if first >= uint64(len(b))*8 || count == 0 || count > uint64(len(b))*8-first {
		return false
	}
	for count > 0 {
		if first%8 == 0 && count >= 64 {
			p := b[first/8:]
			if u64(p) != 0 {
				return false
			}
			put64(p, ^uint64(0))
			first, count = first+64, count-64
			continue
		}
		at, n := first/8, min(count, 8-first%8)
		mask := byte((1<<n)-1) << (first % 8)
		if b[at]&mask != 0 {
			return false
		}
		b[at] |= mask
		first, count = first+n, count-n
	}
	return true
}

func apClearRange(b []byte, first, count uint64) {
	for count > 0 {
		n := min(count, 8-first%8)
		b[first/8] &^= byte((1<<n)-1) << (first % 8)
		first, count = first+n, count-n
	}
}

func (v *Volume) apRetire(at, n uint64) fs.Result {
	// A fragmented file can have many more runs in logical order
	// than the number of contiguous spans that the free queue needs.
	// Sort all retirements before coalescing into the bounded leaf.
	e := &v.ap.edit
	if e.nretired == len(e.retired) {
		return fs.TooLarge
	}
	i := e.nretired
	for i > 0 && e.retired[i-1].first > at {
		i--
	}
	copy(e.retired[i+1:e.nretired+1], e.retired[i:e.nretired])
	e.retired[i] = zone{at, at + n}
	e.nretired++
	return fs.OK
}

// Keep the new trees and maps together so a checkpoint needs fewer
// transfers. Prefer the high end of a gap in the same allocation chunk,
// leaving the low end free for sequential file growth. The old tree
// sizes plus room for two splits are only a hint, never a reservation.
func (v *Volume) apPlaceMetadata() {
	e := &v.ap.edit
	want := e.reserve + 2
	// Search all gaps in the first usable chunk. This reuses the
	// space released by earlier checkpoints before moving lower.
	var first, limit uint64
	for i := 0; i <= v.zones.n; i++ {
		end := v.ap.blocks
		if i < v.zones.n {
			end = v.zones.spans[i].first
		}
		if limit != 0 {
			end = min(end, limit)
		}
		if end >= first && end-first >= want {
			if limit == 0 {
				limit = min(v.ap.blocks, ((first+want-1)/apChunk+1)*apChunk)
			}
			e.hint = min(end, limit) - want
		}
		if i == v.zones.n || limit != 0 && v.zones.spans[i].end >= limit {
			return
		}
		first = v.zones.spans[i].end
	}
}

// The bitmap is checked against all reachability and deferred frees
// before any new allocation. Do not reuse a retiring block in this edit.
func (v *Volume) apAlloc(n uint64) (uint64, fs.Result) {
	if n == 0 {
		return 0, fs.Corrupt
	}
	if hint := v.ap.edit.hint; n == 1 && hint != 0 && hint < v.ap.blocks && !v.zones.overlaps(hint, 1) {
		v.ap.edit.hint++
		return hint, v.zones.add(hint, 1)
	}
	var first uint64
	for _, z := range v.zones.spans[:v.zones.n] {
		if z.first-first >= n {
			break
		}
		first = z.end
	}
	if first >= v.ap.blocks || n > v.ap.blocks-first {
		return 0, fs.NoSpace
	}
	return first, v.zones.add(first, n)
}

// Prefer one contiguous data run. Near capacity the free space
// between checkpoints can be split into many smaller gaps. Collect
// the complete allocation before changing the reservation map.
func (v *Volume) apDataRuns(n uint64, runs []zone) (int, fs.Result) {
	at, r := v.apAlloc(n)
	if r == fs.OK {
		runs[0] = zone{at, at + n}
		return 1, fs.OK
	}
	if r != fs.NoSpace || n == 1 {
		return 0, r
	}
	count, first := 0, uint64(0)
	for i := 0; i <= v.zones.n && n != 0; i++ {
		end := v.ap.blocks
		if i < v.zones.n {
			end = v.zones.spans[i].first
		}
		if end > first {
			if count == len(runs) {
				return 0, fs.TooLarge
			}
			size := min(n, end-first)
			runs[count] = zone{first, first + size}
			count++
			n -= size
		}
		if i < v.zones.n {
			first = v.zones.spans[i].end
		}
	}
	if n != 0 {
		return 0, fs.NoSpace
	}
	for _, run := range runs[:count] {
		if r := v.zones.add(run.first, run.end-run.first); r != fs.OK {
			return 0, r
		}
	}
	return count, fs.OK
}

func (v *Volume) apLoadQueue(m []byte, at uint64, pool bool) fs.Result {
	x := &v.ap
	e := &x.edit
	buf, r := v.apView(at, u64(m[8:]), apEphemeral|apTreeRoot, apFree)
	if r != fs.OK {
		return r
	}
	t, r := apWritableTree(buf, apFree, true)
	if r != fs.OK {
		return r
	}
	if t.entries > apQueueLimit || u16(m[24:]) == 0 {
		return fs.Unsupported
	}
	var count, first, last, end uint64
	for i := 0; i < t.entries; i++ {
		k, val, r := t.item(i)
		if r != fs.OK {
			return r
		}
		xid, at, n := u64(k), u64(k[8:]), uint64(1)
		if len(val) != 0 {
			n = u64(val)
		}
		if xid == 0 || xid > x.xid || xid < last || xid == last && at < end || at >= x.blocks || n == 0 || n > x.blocks-at {
			return fs.Corrupt
		}
		if i == 0 {
			first = xid
		}
		last, end, count = xid, at+n, count+n
		q := &e.main
		if pool {
			if at < e.ipStart || at+n > e.ipEnd || !apMarkRange(e.ip[:], at-e.ipStart, n) {
				return fs.Corrupt
			}
			q = &e.pool
		} else if r = v.zones.add(at, n); r != fs.OK {
			return r
		}
		// Keep the previous generation readable across checkpoint
		// publication. Free older entries in the new bitmap only.
		if xid < x.xid {
			if pool {
				q = &e.dropIP
			} else {
				q = &e.drop
			}
		}
		if r = q.add(xid, at, n); r != fs.OK {
			return r
		}
	}
	if count != u64(m) || first != u64(m[16:]) {
		return fs.Corrupt
	}
	return fs.OK
}

func (v *Volume) apSaveQueue(q *apQueue, m []byte, at uint64) fs.Result {
	b := v.apDraft(at, payload)
	if b == nil {
		return v.err
	}
	p := apNewPack(b.data[:], apFree, true, true, q.n)
	var count, first uint64
	for _, span := range q.ranges[:q.n] {
		var k [16]byte
		var val [8]byte
		put64(k[:], span.xid)
		put64(k[8:], span.at)
		put64(val[:], span.count)
		size := 8
		if span.count == 1 {
			size = 0
		}
		if !p.add(k[:], val[:size]) {
			return fs.TooLarge
		}
		count += span.count
		if first == 0 {
			first = span.xid
		}
	}
	p.close(uint64(q.n), 1, 16, 8)
	put64(m, count)
	put64(m[16:], first)
	v.apSeal(b, u64(m[8:]), apEphemeral|apTreeRoot, apFree)
	return v.err
}

func (v *Volume) apLoadSpace() fs.Result {
	x := &v.ap
	e := &x.edit
	sm := e.sm[:]
	if r := v.apObject(x.space, u64(e.nx[152:]), apEphemeral|apSpaceManager, 0, sm); r != fs.OK {
		return r
	}
	chunks := ceil(x.blocks, apChunk)
	cibs := ceil(chunks, apPerCIB)
	// Handle a direct CIB array in a version 1 space manager and a one-block
	// internal-pool bitmap. A second device, CAB or allocation zones
	// would require additional ownership checks.
	if 3*(chunks+cibs) > apChunk || 2568+cibs*8 > pageSize || u32(sm[36:]) != apChunk || u32(sm[40:]) != 126 || u32(sm[44:]) != 507 ||
		u64(sm[56:]) != chunks || u64(sm[64:]) != cibs || u64(sm[80:]) != 2568 ||
		!zeroBytes(sm[88:128]) || u64(sm[128:]) != 2568+cibs*8 || u64(sm[136:]) != 0 ||
		u32(sm[144:]) != 1 || u32(sm[148:]) != 16 || u64(sm[152:]) != 3*(chunks+cibs) ||
		u32(sm[160:]) != 1 || u32(sm[164:]) != 16 || !zeroBytes(sm[184:200]) ||
		!zeroBytes(sm[280:320]) || u32(sm[324:]) != 2520 || u32(sm[328:]) != 2528 || u32(sm[332:]) != 2536 ||
		u32(sm[336:]) != 1 || u32(sm[340:]) != 2520 || !zeroBytes(sm[344:2520]) {
		return fs.Unsupported
	}
	e.ipStart = u64(sm[176:])
	e.ipEnd = e.ipStart + u64(sm[152:])
	base := u64(sm[168:])
	if base != u64(e.nx[120:])+uint64(u32(e.nx[108:])) || e.ipStart != base+16 || e.ipEnd > x.blocks {
		return fs.Corrupt
	}
	if r := v.zones.add(0, e.ipEnd); r != fs.OK {
		return r
	}
	if u64(sm[2520:]) != x.xid || u16(sm[2528:]) >= 16 {
		return fs.Corrupt
	}
	active := u16(sm[2528:])
	links := sm[2536:2568]
	visited := uint16(1) << active
	if u16(links[2*active:]) != 0xffff {
		return fs.Corrupt
	}
	for i := u16(sm[320:]); ; i = u16(links[2*i:]) {
		if i >= 16 || visited&(1<<i) != 0 {
			return fs.Corrupt
		}
		visited |= 1 << i
		if i == u16(sm[322:]) {
			if visited != 0xffff || u16(links[2*i:]) != 0xffff {
				return fs.Corrupt
			}
			break
		}
	}
	for index := uint64(0); index < cibs; index++ {
		cib := u64(sm[2568+index*8:])
		if cib < e.ipStart || cib >= e.ipEnd || !apMarkRange(e.ip[:], cib-e.ipStart, 1) {
			return fs.Corrupt
		}
		b, r := v.apCIBView(cib, index)
		if r != fs.OK {
			return r
		}
		for j := uint64(0); j < uint64(u32(b[36:])); j++ {
			ci := b[40+j*32:]
			bitmap := u64(ci[24:])
			first := (index*apPerCIB + j) * apChunk
			if u64(ci) == 0 || u64(ci) > x.xid || u64(ci[8:]) != first || uint64(u32(ci[16:])) != min(x.blocks-first, apChunk) ||
				bitmap != 0 && (bitmap < e.ipStart || bitmap >= e.ipEnd || !apMarkRange(e.ip[:], bitmap-e.ipStart, 1)) {
				return fs.Corrupt
			}
		}
	}
	if r := v.apLoadQueue(sm[200:], u64(e.cp[152:]), true); r != fs.OK {
		return r
	}
	if r := v.apLoadQueue(sm[240:], u64(e.cp[192:]), false); r != fs.OK {
		return r
	}
	check, r := v.apBitmapView(base + uint64(active))
	if r != fs.OK {
		return r
	}
	if string(check) != string(e.ip[:]) {
		return fs.Corrupt
	}
	for _, span := range e.dropIP.ranges[:e.dropIP.n] {
		apClearRange(e.ip[:], span.at-e.ipStart, span.count)
	}
	return fs.OK
}

func (v *Volume) apCIBView(at, index uint64) ([]byte, fs.Result) {
	b, r := v.apView(at, at, apPhysical|apCIB, 0)
	if r != fs.OK {
		return nil, r
	}
	if uint64(u32(b[32:])) != index || uint64(u32(b[36:])) != min(apPerCIB, u64(v.ap.edit.sm[56:])-index*apPerCIB) {
		return nil, fs.Corrupt
	}
	return b, fs.OK
}

// Allocation bitmaps have no object header. Borrow them only for an
// immediate comparison with the reconstructed page.
func (v *Volume) apBitmapView(at uint64) ([]byte, fs.Result) {
	if at == 0 || at >= v.ap.blocks || v.ap.unit != pageSize {
		return nil, fs.Corrupt
	}
	if !v.valid(at*pageSize, pageSize) {
		return nil, v.err
	}
	p := v.get(at * pageSize)
	if p == nil {
		return nil, v.err
	}
	return p.data[:], fs.OK
}

func (e *apEdit) allocIP() (uint64, fs.Result) {
	for i := uint64(0); i < e.ipEnd-e.ipStart; i++ {
		if apMarkRange(e.ip[:], i, 1) {
			return e.ipStart + i, fs.OK
		}
	}
	return 0, fs.NoSpace
}

// Reconstruct the entire expected allocation bitmap. This also catches
// unaccounted allocations with valid object checksums, e.g. clones or
// references from a feature this writer doesn't understand.
func (v *Volume) apBitmaps(save bool) fs.Result {
	x := &v.ap
	e := &x.edit
	var free uint64
	var expected [pageSize]byte
	for index := uint64(0); index < u64(e.sm[64:]); index++ {
		ptr := e.sm[2568+index*8:]
		cib := u64(ptr)
		b, r := v.apCIBView(cib, index)
		if r != fs.OK {
			return r
		}
		// Reading each bitmap can evict its parent CIB.
		copy(e.cib[:], b)
		changed := false
		for j := uint64(0); j < uint64(u32(e.cib[36:])); j++ {
			i := index*apPerCIB + j
			ci := e.cib[40+j*32:]
			first, limit := i*apChunk, min((i+1)*apChunk, x.blocks)
			left := limit - first
			begin := v.zones.at(first)
			if u64(ci[24:]) == 0 && uint64(u32(ci[20:])) == left && (begin == v.zones.n || v.zones.spans[begin].first >= limit) {
				free += left
				continue
			}
			clear(expected[:])
			for j := begin; j < v.zones.n && v.zones.spans[j].first < limit; j++ {
				z := v.zones.spans[j]
				at := max(z.first, first)
				count := min(z.end, limit) - at
				if !apMarkRange(expected[:], at-first, count) {
					return fs.Corrupt
				}
				left -= count
			}
			free += left
			bitmap := u64(ci[24:])
			actual := v.zeros[:pageSize]
			if bitmap != 0 {
				actual, r = v.apBitmapView(bitmap)
				if r != fs.OK {
					return r
				}
			}
			if string(expected[:]) == string(actual) && uint64(u32(ci[20:])) == left {
				continue
			}
			if !save {
				return fs.Corrupt
			}
			if bitmap != 0 {
				if r := e.pool.add(x.xid+1, bitmap, 1); r != fs.OK {
					return r
				}
			}
			fresh, r := e.allocIP()
			if r != fs.OK {
				return r
			}
			v.stage(fresh*pageSize, expected[:], payload)
			put64(ci, x.xid+1)
			put32(ci[20:], uint32(left))
			put64(ci[24:], fresh)
			changed = true
		}
		if changed {
			if r := e.pool.add(x.xid+1, cib, 1); r != fs.OK {
				return r
			}
			at, r := e.allocIP()
			if r != fs.OK {
				return r
			}
			v.apStage(at, at, apPhysical|apCIB, 0, e.cib[:])
			put64(ptr, at)
		}
	}
	if save {
		put64(e.sm[72:], free)
	} else if free != x.free {
		return fs.Corrupt
	}
	return v.err
}

func (v *Volume) apSaveSpace() fs.Result {
	x := &v.ap
	e := &x.edit
	sm := e.sm[:]
	for _, z := range e.retired[:e.nretired] {
		if r := e.main.add(x.xid+1, z.first, z.end-z.first); r != fs.OK {
			return r
		}
	}
	// All data and metadata allocations are complete. Only now remove
	// the expired ranges, so zones describes exactly the bitmap we save.
	for _, span := range e.drop.ranges[:e.drop.n] {
		if r := v.zones.remove(span.at, span.count); r != fs.OK {
			return r
		}
	}
	if r := v.apBitmaps(true); r != fs.OK {
		return r
	}
	// Pop a free bitmap, append the previous active one to the tail.
	head, tail, old := u16(sm[320:]), u16(sm[322:]), u16(sm[2528:])
	links := sm[2536:2568]
	put16(sm[320:], u16(links[2*head:]))
	put16(links[2*head:], 0xffff)
	put16(links[2*tail:], old)
	put16(sm[322:], old)
	put64(sm[2520:], x.xid+1)
	put16(sm[2528:], head)
	v.stage((u64(sm[168:])+uint64(head))*pageSize, e.ip[:], payload)
	if r := v.apSaveQueue(&e.pool, sm[200:], u64(e.cp[152:])); r != fs.OK {
		return r
	}
	if r := v.apSaveQueue(&e.main, sm[240:], u64(e.cp[192:])); r != fs.OK {
		return r
	}
	v.apStage(u64(e.cp[72:]), u64(sm[8:]), apEphemeral|apSpaceManager, 0, sm)
	return v.err
}
