package media

import "github.com/adrianliechti/capybara/internal/fs"

// Remember exactly the catalogue, physical-reference, object-map
// and volume blocks owned by the checkpoint we are about to publish.
func (v *Volume) apMetadata() (uint64, fs.Result) {
	e := &v.ap.edit
	if e.nmeta == len(e.metadata) {
		return 0, fs.TooLarge
	}
	at, r := v.apAlloc(1)
	if r == fs.OK {
		e.metadata[e.nmeta] = at
		e.nmeta++
	}
	return at, r
}

// Repack the file or physical-extent records. If the root no longer
// fits them directly, write leaf pages and point each separator at the
// first key in its child. Only virtual nodes get object-map entries.
func (v *Volume) apSaveRecords(sub uint32, old []uint64) (uint64, uint64, fs.Result) {
	e := &v.ap.edit
	count, l := e.nref, &e.physical
	if sub == apFiles {
		count, l = e.files.n, &e.catalog
	}
	var plan apPlan
	if !v.apReuseLeaves(sub, count, old, l, &plan) {
		if r := e.packLeaves(sub, count, &plan); r != fs.OK {
			return 0, 0, r
		}
	}
	leaves, split := plan.n, &plan.split
	*l = apLayout{n: leaves, longK: plan.longK, longV: plan.longV}
	rootAt, r := v.apMetadata()
	if r != fs.OK {
		return 0, 0, r
	}
	kind, rootID := uint32(apPhysical|apTreeRoot), rootAt
	if sub == apFiles {
		kind, rootID = apTreeRoot, v.ap.root
		e.objects[0] = apMapping{rootID, v.ap.xid + 1, rootAt}
		e.used = 1
	}
	a := v.apDraft(rootAt, payload)
	if a == nil {
		return 0, 0, v.err
	}
	entries := count
	if leaves > 0 {
		entries = leaves
	}
	root := apNewPack(a.data[:], sub, true, leaves == 0, entries)
	if leaves == 0 && !root.records(e, sub, 0, count) {
		return 0, 0, fs.TooLarge
	}
	for i := 0; i < leaves; i++ {
		l.end[i] = uint16(split[i+1])
		m := plan.keep[i]
		keep := m.at != 0
		if keep {
			if r = e.retain(m.at); r != fs.OK {
				return 0, 0, r
			}
		} else {
			at, r := v.apMetadata()
			if r != fs.OK {
				return 0, 0, r
			}
			m = apMapping{at, v.ap.xid + 1, at}
			if sub == apFiles {
				m.oid = u64(e.nx[88:])
				put64(e.nx[88:], m.oid+1)
			}
		}
		typ := uint32(apPhysical | apTreeNode)
		if sub == apFiles {
			typ = apTreeNode
			if r = e.mapNode(m); r != fs.OK {
				return 0, 0, r
			}
		}
		var child [8]byte
		put64(child[:], m.oid)
		var key [8]byte
		k := key[:]
		if sub == apFiles {
			k, _ = e.files.item(split[i])
		} else {
			put64(k, 2<<60|e.refs[split[i]].at)
		}
		if !root.add(k, child[:]) {
			return 0, 0, fs.TooLarge
		}
		if keep {
			continue
		}
		b := v.apDraft(m.at, payload)
		if b == nil {
			return 0, 0, v.err
		}
		p := apNewPack(b.data[:], sub, false, true, split[i+1]-split[i])
		if !p.records(e, sub, split[i], split[i+1]) {
			return 0, 0, fs.TooLarge
		}
		p.close(0, 0, 0, 0)
		v.apSeal(b, m.oid, typ, sub)
	}
	nodes := uint64(leaves + 1)
	root.close(uint64(count), nodes, plan.longK, plan.longV)
	v.apSeal(a, rootID, kind, sub)
	return rootAt, nodes, v.err
}

func (v *Volume) apSaveMap(ptr []byte, mappings []apMapping) (uint64, fs.Result) {
	at, r := v.apMetadata()
	if r != fs.OK {
		return 0, r
	}
	root, r := v.apMetadata()
	if r != fs.OK {
		return 0, r
	}
	b := v.apDraft(root, payload)
	if b == nil {
		return 0, v.err
	}
	p := apNewPack(b.data[:], apOmap, true, true, len(mappings))
	for _, m := range mappings {
		var k, val [16]byte
		put64(k[:], m.oid)
		put64(k[8:], m.xid)
		put32(val[4:], pageSize)
		put64(val[8:], m.at)
		if !p.add(k[:], val[:]) {
			return 0, fs.TooLarge
		}
	}
	p.close(uint64(len(mappings)), 1, 16, 16)
	v.apSeal(b, root, apPhysical|apTreeRoot, apOmap)
	b = v.apDraft(at, payload)
	if b == nil {
		return 0, v.err
	}
	if r = v.apObject(u64(ptr), u64(ptr), apPhysical|apOmap, 0, b.data[:]); r != fs.OK {
		return 0, r
	}
	put64(b.data[48:], root)
	v.apSeal(b, at, apPhysical|apOmap, 0)
	put64(ptr, at)
	return root, v.err
}

func (v *Volume) apSaveVolume() fs.Result {
	x := &v.ap
	e := &x.edit
	vol := e.vol[:]
	before := e.dataBlocks
	if !e.replaced {
		if r := v.apCheckFiles(false); r != fs.OK {
			return r
		}
	}
	v.apPlaceMetadata()
	// The previous metadata list starts with each tree's root followed
	// by its leaves. New allocations overwrite it during publication.
	old := e.metadata
	refsAt := 2 + e.catalog.n
	_, files, r := v.apSaveRecords(apFiles, old[1:1+e.catalog.n])
	if r != fs.OK {
		return r
	}
	physical, refs, r := v.apSaveRecords(apRefs, old[refsAt:refsAt+e.physical.n])
	if r != fs.OK {
		return r
	}
	put64(vol[144:], physical)
	e.omap, r = v.apSaveMap(vol[128:], e.objects[:e.used])
	if r != fs.OK {
		return r
	}
	// The volume owns its two object-map blocks, snapshot metadata
	// tree, both rebuilt trees and file data, excluding its superblock.
	put64(vol[88:], 3+files+refs+e.dataBlocks)
	// Lifetime counters record file blocks, including both halves of a
	// copy-on-write replacement. Exclude the old metadata in the queue.
	var retired uint64
	for _, z := range e.retired[:e.nretired] {
		retired += z.end - z.first
	}
	if retired < e.reserve || retired-e.reserve > before || before-(retired-e.reserve) > e.dataBlocks {
		return fs.Corrupt
	}
	freed := retired - e.reserve
	added := e.dataBlocks - (before - freed)
	if u64(vol[224:]) > ^uint64(0)-added || u64(vol[232:]) > ^uint64(0)-freed {
		return fs.Unsupported
	}
	put64(vol[224:], u64(vol[224:])+added)
	put64(vol[232:], u64(vol[232:])+freed)
	e.reserve = files + refs + 5
	// Advance the free queues after large deletions and under space
	// pressure, so space can be reused without intervening user edits.
	e.reclaim = e.dataBlocks < before && (before-e.dataBlocks >= uint64(len(v.pages)) || x.free < 2*uint64(len(v.pages)))
	now := max(e.now, u64(vol[64:]), u64(vol[256:]))
	put64(vol[64:], now)
	put64(vol[256:], now)
	if string(trim(vol[320:352])) != "Capybara" {
		copy(vol[368:704], vol[320:656])
		clear(vol[320:352])
		copy(vol[320:352], "Capybara")
	}
	put64(vol[352:], now)
	put64(vol[360:], x.xid+1)
	if u64(vol[992:]) != 0 {
		put64(vol[992:], x.xid+1)
	}
	e.super, r = v.apMetadata()
	if r != fs.OK {
		return r
	}
	oid := u64(vol[8:])
	v.apStage(e.super, oid, apSuper, 0, vol)
	m := [1]apMapping{{oid, x.xid + 1, e.super}}
	_, r = v.apSaveMap(e.nx[160:], m[:])
	return r
}

func (v *Volume) apPublish() fs.Result {
	if r := v.apSaveVolume(); r != fs.OK {
		return r
	}
	if r := v.apSaveCheckpoint(); r != fs.OK {
		return r
	}
	// Leave space for the next full metadata copy, including when
	// the next operation is a deletion on an otherwise full volume.
	e := &v.ap.edit
	if !e.reclaim && u64(e.sm[72:]) < e.reserve {
		return fs.NoSpace
	}
	if e.reclaim && v.ap.xid >= ^uint64(0)-3 {
		return fs.Unsupported
	}
	return fs.OK
}

func (v *Volume) apSaveCheckpoint() fs.Result {
	x := &v.ap
	e := &x.edit
	nx, cp := e.nx[:], e.cp[:]
	desc, dcap := u32(nx[128:]), u32(nx[104:])
	data, capacity := u32(nx[132:]), u32(nx[108:])
	base := u64(nx[120:])
	var reaper [pageSize]byte
	if r := v.apObject(u64(cp[112:]), u64(nx[168:]), apEphemeral|apReaper, 0, reaper[:]); r != fs.OK {
		return r
	}
	for i := uint32(0); i < 4; i++ {
		put64(cp[72+i*40:], base+uint64((data+i)%capacity))
	}
	v.apStage(u64(cp[112:]), u64(nx[168:]), apEphemeral|apReaper, 0, reaper[:])
	if r := v.apSaveSpace(); r != fs.OK {
		return r
	}
	at := uint64(desc) + 1
	v.apStage(at, at, apPhysical|apCheckpoint, 0, cp)
	put64(nx[96:], x.xid+2)
	put32(nx[128:], (desc+2)%dcap)
	put32(nx[132:], (data+4)%capacity)
	put32(nx[136:], desc)
	put32(nx[144:], data)
	e.checkpoint = uint64((desc+1)%dcap) + 1
	// Keep block zero as a locator. A torn write of the last descriptor
	// fails its Fletcher check and cannot supersede the old transaction.
	v.apStage(e.checkpoint, 1, apEphemeral|apContainer, 0, nx)
	return v.err
}

func (v *Volume) apCommitted() {
	x := &v.ap
	e := &x.edit
	if !e.reclaim && e.nmeta != 0 {
		e.checkedRevision = v.revision
	}
	x.checkpoint, x.xid = e.checkpoint, x.xid+1
	x.super, x.omap = e.super, e.omap
	x.space, x.free = u64(e.cp[72:]), u64(e.sm[72:])
	if b := e.files.inode(2); len(b) >= 32 {
		v.root.modified = u64(b[24:])
	}
}

// Only after the original edit is durable can we advance through the
// two generations that protect retired blocks. These checkpoints copy
// the space manager, retaining the same volume and object maps. On an
// interruption each published generation is self-contained.
func (v *Volume) apReclaim() fs.Result {
	for range 2 {
		v.committed()
		if r := v.apPrepare(); r != fs.OK {
			return r
		}
		v.ap.edit.nretired = 0
		if r := v.apSaveCheckpoint(); r != fs.OK {
			return r
		}
		v.commit()
		if v.err != fs.OK {
			return v.err
		}
		v.apCommitted()
	}
	return fs.OK
}

// A checkpoint has just two phases, and all its writes are complete
// pages. Check the whole plan first. Only the container superblock may
// appear after the first flush. No data can be published on its own.
func (v *Volume) apFlush() {
	const whole = uint64(0x0101010101010101)
	slots := v.pending[:v.npending]
	var last *page
	for _, slot := range slots {
		p := &v.pages[slot]
		if p.at-1 == v.ap.edit.checkpoint*pageSize {
			if last != nil || !p.verified || u64(p.dirty[:]) != whole*release {
				v.fail(fs.Corrupt)
				return
			}
			last = p
		} else if u64(p.dirty[:]) != whole*payload {
			v.fail(fs.Corrupt)
			return
		}
	}
	if last == nil || len(slots) < 2 {
		v.fail(fs.Corrupt)
		return
	}
	for len(slots) > 0 {
		p := &v.pages[slots[0]]
		slots = slots[1:]
		if p == last {
			continue
		}
		b := p.data[:]
		for len(slots) != 0 && len(b)+pageSize <= len(v.bulk) {
			q := &v.pages[slots[0]]
			if q == last || q.at != p.at+uint64(len(b)) {
				break
			}
			if len(b) == pageSize {
				copy(v.bulk[:], b)
			}
			n := len(b)
			b = v.bulk[:n+pageSize]
			copy(b[n:], q.data[:])
			slots = slots[1:]
		}
		if !v.raw(p.at-1, b, true) {
			return
		}
	}
	v.flush()
	if v.err == fs.OK && v.raw(last.at-1, last.data[:], true) {
		v.flush()
	}
}
