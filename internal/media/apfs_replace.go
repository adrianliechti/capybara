package media

import "github.com/adrianliechti/capybara/internal/fs"

// One-past record numbers in the leaves of the last committed tree.
// A root that contains records directly has no leaves here.
type apLayout struct {
	end          [apMapLimit]uint16
	dirty        [apMapLimit]bool
	n            int
	longK, longV int
}

func (l *apLayout) change(pos, delta int) {
	if l.n == 0 {
		return
	}
	i := 0
	for i+1 < l.n && int(l.end[i]) <= pos {
		i++
	}
	l.dirty[i] = true
	for ; i < l.n; i++ {
		l.end[i] = uint16(int(l.end[i]) + delta)
	}
}

func (e *apEdit) refAt(at uint64) int {
	lo, hi := 0, e.nref
	for lo < hi {
		mid := (lo + hi) / 2
		if e.refs[mid].at < at {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

// Replace the interior of a single checked extent. A prefix and suffix
// stay at their old addresses. The middle already owns a new, disjoint
// allocation. Stream length, data block count and directory links stay put.
// Fall back to the general run builder for multi-extent writes and growth.
func (v *Volume) apReplace(id, first, last, fresh, now, written uint64, inode, stream []byte) (bool, fs.Result) {
	e := &v.ap.edit
	c := &e.files
	start := c.find(id, apExtentRecord)
	lo, hi := start, c.find(id+1, 0)
	for lo < hi {
		mid := (lo + hi) / 2
		k, _ := c.item(mid)
		if u64(k[8:])/pageSize <= first {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == start || first >= last {
		return false, fs.Corrupt
	}
	index := lo - 1
	key, val := c.item(index)
	base, at, blocks := u64(key[8:])/pageSize, u64(val[8:]), u64(val)/pageSize
	end := base + blocks
	if last > end {
		return false, fs.OK
	}
	old := e.refAt(at)
	if old == e.nref || e.refs[old] != (apRef{at, blocks, id}) {
		return false, fs.Corrupt
	}
	var runs [3]apRef
	n := 0
	if first > base {
		runs[n] = apRef{at, first - base, id}
		n++
	}
	middle := n
	runs[n] = apRef{fresh, last - first, id}
	n++
	if end > last {
		runs[n] = apRef{at + last - base, end - last, id}
		n++
	}
	if e.nref+n-1 > len(e.refs) || c.n+n-1 > len(c.slots) || c.used+40*(n-1) > len(c.data) {
		return false, fs.OK
	}
	if r := v.apRetire(at+first-base, last-first); r != fs.OK {
		return false, r
	}
	// The first record keeps the original key, even if the entire
	// run is replaced. Any added keys lie strictly inside the old run.
	e.catalog.change(c.find(id, apInodeRecord), 0)
	e.catalog.change(index, n-1)
	pos := base
	for i, run := range runs[:n] {
		if i == 0 {
			put64(val, run.blocks*pageSize)
			put64(val[8:], run.at)
		} else {
			var k [16]byte
			var b [24]byte
			put64(k[:], apExtentRecord<<60|id)
			put64(k[8:], pos*pageSize)
			put64(b[:], run.blocks*pageSize)
			put64(b[8:], run.at)
			if r := c.insert(index+i, k[:], b[:]); r != fs.OK {
				return false, r
			}
		}
		pos += run.blocks
	}
	if pos != end {
		return false, fs.Corrupt
	}
	// Replace one physical record by its retained portions. Insert the
	// new allocation separately, maintaining physical order and checking
	// its two neighbours before it can reach the reference tree.
	e.physical.change(old, n-2)
	copy(e.refs[old+n-1:e.nref+n-2], e.refs[old+1:e.nref])
	e.nref += n - 2
	j := old
	for i, run := range runs[:n] {
		if i != middle {
			e.refs[j] = run
			j++
		}
	}
	j = e.refAt(fresh)
	if j > 0 && e.refs[j-1].at+e.refs[j-1].blocks > fresh || j < e.nref && fresh+last-first > e.refs[j].at {
		return false, fs.Corrupt
	}
	e.physical.change(j, 1)
	copy(e.refs[j+1:e.nref+1], e.refs[j:e.nref])
	e.refs[j] = runs[middle]
	e.nref++
	apTouch(inode, now, now)
	put64(stream[24:], u64(stream[24:])+written)
	e.replaced = true
	return true, fs.OK
}

// Several outstanding, disjoint page overwrites can share one copy-on-write
// transaction. Keep a private copy of the offsets, since the caller can
// change its buffer during I/O. File growth and partial pages take the
// ordinary write path. No request can see a successful partial group.
func (v *Volume) apWritePages(f node, data []byte, now uint64) fs.Result {
	const stride = 8 + fs.HostPageSize
	count := len(data) / stride
	var logical [fs.HostPageLimit]uint64
	if count < 2 || count > len(logical) || len(data)%stride != 0 {
		return fs.Unsupported
	}
	for i := range count {
		off := u64(data[i*stride:])
		if off%pageSize != 0 || off > f.size || f.size-off < pageSize ||
			i != 0 && off/pageSize <= logical[i-1] {
			return fs.Unsupported
		}
		logical[i] = off / pageSize
	}
	if r := v.apBegin(now); r != fs.OK {
		return r
	}
	e := &v.ap.edit
	inode := e.files.inode(f.id)
	_, stream, r := apFields(inode)
	if r != fs.OK {
		return r
	}
	if stream == nil || u64(stream) != f.size {
		return fs.Corrupt
	}
	// Fill existing holes in physical order. Requiring one large
	// allocation here strands small gaps across generations, eventually
	// leaving too many separate ranges for a later delete to retire.
	for i, block := range logical[:count] {
		fresh, r := v.apAlloc(1)
		if r != fs.OK {
			return r
		}
		v.stage(fresh*pageSize, data[i*stride+8:(i+1)*stride], payload)
		if v.err != fs.OK {
			return v.err
		}
		done, r := v.apReplace(f.id, block, block+1, fresh, now, pageSize, inode, stream)
		if r != fs.OK {
			return r
		}
		if !done {
			return fs.TooLarge
		}
	}
	return fs.OK
}
