package media

// A successful publication leaves the exact allocation map, queues and
// checked records in memory. Reuse that state only while every input to
// it is still the very same cached page. Eviction and reload change the
// revision, even for a new page with a valid Fletcher checksum. An edit
// consumes the proof before making its first change.
func (v *Volume) apCheckpointCached(checked uint64) bool {
	x := &v.ap
	e := &x.edit
	if !v.apCatalogCached(checked) || e.reclaim || x.checkpoint != e.checkpoint ||
		x.xid != u64(e.nx[16:]) || u64(e.nx[88:]) > apMask-apMapLimit ||
		u64(e.vol[176:]) >= apMask || u64(e.vol[64:]) == 0 {
		return false
	}
	// The volume superblock and both object maps are included in
	// metadata. Check the descriptor, ephemeral objects, empty snapshot
	// tree, and the headerless internal-pool allocation bitmap as well.
	for _, at := range [...]uint64{1 + uint64(u32(e.nx[136:])), x.space,
		u64(e.cp[112:]), u64(e.cp[152:]), u64(e.cp[192:]), u64(e.vol[152:])} {
		if v.apUnchanged(at, checked, true) == nil {
			return false
		}
	}
	if v.apUnchanged(u64(e.sm[168:])+uint64(u16(e.sm[2528:])), checked, false) == nil {
		return false
	}
	for i := uint64(0); i < u64(e.sm[64:]); i++ {
		cib := v.apUnchanged(u64(e.sm[2568+i*8:]), checked, true)
		if cib == nil {
			return false
		}
		for j := uint32(0); j < u32(cib.data[36:]); j++ {
			at := u64(cib.data[64+j*32:])
			if at != 0 && v.apUnchanged(at, checked, false) == nil {
				return false
			}
		}
	}
	return true
}

func (v *Volume) apUnchanged(at, checked uint64, object bool) *page {
	p := v.cached(at * pageSize)
	if p == nil || p.revision > checked || p.valid != 0xff || object && !p.verified {
		return nil
	}
	p.recent = true
	return p
}

// Match apLoadQueue's two generations. Older ranges stay reserved until
// this edit has finished allocating its replacement tree.
func (q *apQueue) advance(xid uint64, expired *apQueue) {
	n := 0
	for n < q.n && q.ranges[n].xid < xid {
		n++
	}
	expired.n = copy(expired.ranges[:], q.ranges[:n])
	q.n = copy(q.ranges[:], q.ranges[n:q.n])
}
