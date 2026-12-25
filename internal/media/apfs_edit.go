package media

import "github.com/adrianliechti/capybara/internal/fs"

// An APFS edit is entirely copy-on-write. Rebuild small, simple volumes
// from a checked catalog. An unsupported object graph remains readable
// through the more general cursor-based reader.
type apEdit struct {
	catalog, physical        apLayout
	replaced                 bool
	metadata                 [2*apMapLimit + 5]uint64
	nmeta                    int
	checkedRevision          uint64
	retired                  [2048 + 2*apMapLimit]zone
	nretired                 int
	omap, super, checkpoint  uint64
	active, reclaim          bool
	reserve, hint            uint64
	now                      uint64
	nx, cp, sm, cib, ip, vol [pageSize]byte
	ipStart, ipEnd           uint64
	main, pool, drop, dropIP apQueue
	files                    apCatalog
	refs                     [2048]apRef
	nref                     int
	dataBlocks               uint64
	objects                  [apMapLimit]apMapping
	used                     int
}

type apMapping struct {
	oid, xid, at uint64
}

func (v *Volume) apBegin(now uint64) fs.Result {
	e := &v.ap.edit
	if e.active {
		return fs.OK
	}
	if r := v.apPrepare(); r != fs.OK {
		return r
	}
	e.active, e.now = true, now
	return fs.OK
}

func (v *Volume) apPrepare() fs.Result {
	x := &v.ap
	if x.unit != pageSize || x.next != 0 || x.flags != 1 && x.flags != 8 || x.xid >= ^uint64(0)-1 {
		return fs.Unsupported
	}
	e := &x.edit
	e.super, e.omap, e.hint = x.super, x.omap, 0
	checked := e.checkedRevision
	e.checkedRevision = 0
	e.replaced = false
	e.used, e.nretired = 0, 0
	if v.apCheckpointCached(checked) {
		e.main.advance(x.xid, &e.drop)
		e.pool.advance(x.xid, &e.dropIP)
		for _, span := range e.dropIP.ranges[:e.dropIP.n] {
			apClearRange(e.ip[:], span.at-e.ipStart, span.count)
		}
		for _, at := range e.metadata[:e.nmeta] {
			if r := v.apRetire(at, 1); r != fs.OK {
				return r
			}
		}
		e.nmeta = 0
		return fs.OK
	}
	e.main.n, e.pool.n, e.drop.n, e.dropIP.n = 0, 0, 0, 0
	clear(e.ip[:])
	v.zones.n = 0
	nx, cp, vol := e.nx[:], e.cp[:], e.vol[:]
	if r := v.apObject(x.checkpoint, 1, apEphemeral|apContainer, 0, nx); r != fs.OK {
		return r
	}
	// Require a single-volume container, contiguous rings with two
	// descriptor and four ephemeral blocks per transaction, no keylocker,
	// Fusion tier, rolling encryption, volume groups or reservations.
	if u64(nx[48:]) != 0 || u64(nx[56:]) != 0 || u64(nx[88:]) < 1024 || u64(nx[88:]) > apMask-apMapLimit ||
		u64(nx[96:]) != x.xid+1 || u64(nx[112:]) != 1 || u64(nx[120:]) != 1+uint64(u32(nx[104:])) ||
		u32(nx[104:]) < 6 || u32(nx[108:]) < 12 || u32(nx[140:]) != 2 || u32(nx[148:]) != 4 || u32(nx[176:]) != 0 ||
		u64(nx[184:]) == 0 || !zeroBytes(nx[192:984]) || !zeroBytes(nx[1240:1312]) || !zeroBytes(nx[1344:1384]) ||
		!zeroBytes(nx[1392:]) {
		return fs.Unsupported
	}
	at := 1 + uint64(u32(nx[136:]))
	if r := v.apObject(at, at, apPhysical|apCheckpoint, 0, cp); r != fs.OK {
		return r
	}
	if u32(cp[32:]) != 1 || u32(cp[36:]) != 4 || u64(cp[40:]) != apEphemeral|apSpaceManager ||
		u64(cp[80:]) != apEphemeral|apReaper || u64(cp[120:]) != apEphemeral|apTreeRoot|apFree<<32 ||
		u64(cp[160:]) != u64(cp[120:]) || u64(cp[64:]) != u64(nx[152:]) || u64(cp[104:]) != u64(nx[168:]) {
		return fs.Unsupported
	}
	for i := 0; i < 4; i++ {
		m := cp[40+40*i:]
		if u64(m[8:]) != pageSize || u64(m[16:]) != 0 || u64(m[24:]) >= u64(nx[88:]) {
			return fs.Unsupported
		}
		for j := 0; j < i; j++ {
			if u64(m[24:]) == u64(cp[64+40*j:]) {
				return fs.Corrupt
			}
		}
	}
	if r := v.apObject(x.super, u64(nx[184:]), apSuper, 0, vol); r != fs.OK {
		return r
	}
	// A newly formatted volume has never been mounted. Only in this
	// initial state may it lack an unmount timestamp.
	fresh := x.xid == 2 && u64(vol[312:]) == x.xid && zeroBytes(vol[320:704]) && u64(vol[176:]) == 16 && zeroBytes(vol[184:240])
	if u32(vol[36:]) != 0 || u64(vol[40:])&^uint64(2) != 0 || u64(vol[48:]) != 0 ||
		u64(vol[64:]) == 0 && !fresh || u64(vol[72:]) != 0 || u64(vol[80:]) != 0 || u32(vol[120:]) != apPhysical|apTreeRoot ||
		u32(vol[124:]) != apPhysical|apTreeRoot || !zeroBytes(vol[160:176]) || u64(vol[176:]) < 16 ||
		u64(vol[176:]) >= apMask || !zeroBytes(vol[200:224]) || u64(vol[264:]) != 1 ||
		!zeroBytes(vol[964:984]) || !zeroBytes(vol[1000:1040]) || !zeroBytes(vol[1072:1104]) {
		return fs.Unsupported
	}
	buf, r := v.apView(u64(cp[112:]), u64(nx[168:]), apEphemeral|apReaper, 0)
	if r != fs.OK {
		return r
	}
	if !zeroBytes(buf[40:64]) || !zeroBytes(buf[72:104]) || u32(buf[104:]) != 0 {
		return fs.Unsupported
	}
	if r := v.apLoadSpace(); r != fs.OK {
		return r
	}
	if u64(cp[144:]) != u64(e.sm[208:]) || u64(cp[184:]) != u64(e.sm[248:]) {
		return fs.Corrupt
	}
	snap := u64(vol[152:])
	if r := v.zones.add(snap, 1); r != fs.OK {
		return r
	}
	buf, r = v.apView(snap, snap, apPhysical|apTreeRoot, apSnaps)
	if r != fs.OK {
		return r
	}
	if t, r := apWritableTree(buf, apSnaps, true); r != fs.OK || t.entries != 0 {
		return fs.Unsupported
	}
	// A successful commit already validated the catalog and derived
	// its physical references. Never reuse it across a cache miss or
	// an aborted edit. Still verify the space manager, all reservations
	// and the allocation bitmap against the selected checkpoint.
	if v.apCatalogCached(checked) {
		for _, at := range e.metadata[:e.nmeta] {
			if r := v.apClaim(at); r != fs.OK {
				return r
			}
		}
		if r := v.apCheckRefs(true); r != fs.OK {
			return r
		}
		e.nmeta = 0
		return v.apBitmaps(false)
	}
	e.files.n, e.files.used, e.nmeta = 0, 0, 0
	e.catalog.n, e.physical.n = 0, 0
	if r := v.apLoadMap(u64(nx[160:]), true); r != fs.OK {
		return r
	}
	if r := v.apClaim(x.super); r != fs.OK {
		return r
	}
	if r := v.apLoadMap(u64(vol[128:]), false); r != fs.OK {
		return r
	}
	nodes, r := v.apLoadRecords(x.root, apFiles)
	if r != fs.OK {
		return r
	}
	if int(nodes) != e.used || e.used == 0 {
		return fs.Corrupt
	}
	for _, m := range e.objects[:e.used] {
		if m.at != 0 {
			return fs.Corrupt
		}
	}
	if r = v.apCheckFiles(true); r != fs.OK {
		return r
	}
	refs, r := v.apLoadRecords(u64(vol[144:]), apRefs)
	if r != fs.OK {
		return r
	}
	e.reserve = nodes + refs + 5
	if u64(vol[88:]) != 3+nodes+refs+e.dataBlocks {
		return fs.Corrupt
	}
	return v.apBitmaps(false)
}

func (v *Volume) apCatalogCached(checked uint64) bool {
	e := &v.ap.edit
	if checked == 0 || e.nmeta == 0 || uint64(e.nmeta) != e.reserve || e.files.used > len(e.files.data)/2 ||
		v.apUnchanged(v.ap.checkpoint, checked, true) == nil {
		return false
	}
	for _, at := range e.metadata[:e.nmeta] {
		if v.apUnchanged(at, checked, true) == nil {
			return false
		}
	}
	return true
}

func (v *Volume) apClaim(at uint64) fs.Result {
	if at >= v.ap.blocks {
		return fs.Corrupt
	}
	if r := v.zones.add(at, 1); r != fs.OK {
		return r
	}
	return v.apRetire(at, 1)
}

// There can be no historical object-map entries in the writable subset.
// Every mapping must be consumed exactly once when verifying the trees.
func (v *Volume) apLoadMap(at uint64, container bool) fs.Result {
	e := &v.ap.edit
	if r := v.apClaim(at); r != fs.OK {
		return r
	}
	b, r := v.apView(at, at, apPhysical|apOmap, 0)
	if r != fs.OK {
		return r
	}
	if u64(b[32:]) > 1 || u32(b[40:]) != apPhysical|apTreeRoot || !zeroBytes(b[56:]) {
		return fs.Unsupported
	}
	root := u64(b[48:])
	if r := v.apClaim(root); r != fs.OK {
		return r
	}
	b, r = v.apView(root, root, apPhysical|apTreeRoot, apOmap)
	if r != fs.OK {
		return r
	}
	t, r := apWritableTree(b, apOmap, true)
	if r != fs.OK {
		return r
	}
	if t.entries == 0 || t.entries > apMapLimit || container && t.entries != 1 {
		return fs.Unsupported
	}
	var prev uint64
	for i := 0; i < t.entries; i++ {
		k, val, r := t.item(i)
		if r != fs.OK {
			return r
		}
		m := apMapping{u64(k), u64(k[8:]), u64(val[8:])}
		if m.oid <= prev || m.oid >= u64(e.nx[88:]) || m.xid == 0 || m.xid > v.ap.xid ||
			u32(val) != 0 || u32(val[4:]) != pageSize {
			return fs.Unsupported
		}
		prev = m.oid
		if container {
			if m.oid != u64(e.vol[8:]) || m.xid != u64(e.vol[16:]) || m.at != v.ap.super {
				return fs.Corrupt
			}
		} else {
			e.objects[e.used] = m
			e.used++
		}
	}
	return fs.OK
}

func (v *Volume) apLoadNode(oid uint64, sub uint32, root bool, b []byte) (apTree, fs.Result) {
	kind := uint32(apTreeNode)
	if root {
		kind = apTreeRoot
	}
	e := &v.ap.edit
	at, xid := uint64(0), uint64(0)
	if sub == apFiles {
		for i := 0; i < e.used; i++ {
			m := &e.objects[i]
			if m.oid == oid {
				at, xid, m.at = m.at, m.xid, 0
				break
			}
		}
		if at == 0 {
			return apTree{}, fs.Corrupt
		}
	} else {
		kind |= apPhysical
		at = oid
	}
	if r := v.apClaim(at); r != fs.OK {
		return apTree{}, r
	}
	if r := v.apObject(at, oid, kind, sub, b); r != fs.OK {
		return apTree{}, r
	}
	if xid != 0 && u64(b[16:]) != xid {
		return apTree{}, fs.Corrupt
	}
	return apWritableTree(b, sub, root)
}

func (v *Volume) apLoadRecords(oid uint64, sub uint32) (uint64, fs.Result) {
	e := &v.ap.edit
	var a, b [pageSize]byte
	root, r := v.apLoadNode(oid, sub, true, a[:])
	if r != fs.OK {
		return 0, r
	}
	leaves, nodes := 1, uint64(1)
	if root.level != 0 {
		leaves = root.entries
		nodes += uint64(leaves)
	}
	seen := 0
	for i := 0; i < leaves; i++ {
		leaf := root
		if root.level != 0 {
			sep, val, r := root.item(i)
			if r != fs.OK {
				return 0, r
			}
			leaf, r = v.apLoadNode(u64(val), sub, false, b[:])
			if r != fs.OK {
				return 0, r
			}
			k, _, r := leaf.item(0)
			if r != fs.OK || string(k) != string(sep) {
				return 0, fs.Unsupported
			}
		}
		for j := 0; j < leaf.entries; j++ {
			k, val, r := leaf.item(j)
			if r != fs.OK {
				return 0, r
			}
			if sub == apFiles {
				if r = v.apRecord(k, val); r != fs.OK {
					return 0, r
				}
			} else {
				if seen >= e.nref || len(k) != 8 || len(val) != 20 || u32(val[16:]) != 1 {
					return 0, fs.Unsupported
				}
				ref := e.refs[seen]
				if u64(k) != 2<<60|ref.at || u64(val) != 1<<60|ref.blocks || u64(val[8:]) != ref.owner {
					return 0, fs.Unsupported
				}
			}
			seen++
		}
	}
	if sub == apRefs && seen != e.nref || uint64(seen) != u64(a[pageSize-16:]) || nodes != u64(a[pageSize-8:]) {
		return 0, fs.Corrupt
	}
	return nodes, fs.OK
}
