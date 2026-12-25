package media

import (
	"github.com/adrianliechti/capybara/internal/checksum"
	"github.com/adrianliechti/capybara/internal/fs"
)

// A container checkpoint identifies the container object map. Its virtual
// superblocks point to independent volume object maps and file trees. Do
// not mix objects from different transactions or assume object IDs are
// block numbers.
const (
	apEphemeral    = 0x80000000
	apPhysical     = 0x40000000
	apContainer    = 1
	apTreeRoot     = 2
	apTreeNode     = 3
	apSpaceManager = 5
	apOmap         = 11
	apCheckpoint   = 12
	apSuper        = 13
	apFiles        = 14
	apMaxBlock     = 16384
	apMask         = 1<<60 - 1
)

type apfs struct {
	edit                     apEdit
	locations                [32]apMapping
	page, inode              [apMaxBlock]byte
	unit, blocks, xid        uint64
	checkpoint, super, space uint64
	omap, root               uint64
	free                     uint64
	flags                    uint64
	next                     int
}

func apCheck(b []byte) uint64 {
	const mod = uint64(0xffffffff)
	sum, weighted := checksum.Fletcher(b[8:])
	a := mod - (sum+weighted)%mod
	return (mod-(sum+a)%mod)<<32 | a
}

// apView borrows a verified, read-only 4 KiB object. It is valid only
// until the next cache access. Use apObject for editing or a tree walk
// that needs to keep a parent while reading its children.
func (v *Volume) apView(at, oid uint64, kind, sub uint32) ([]byte, fs.Result) {
	x := &v.ap
	if x.unit != pageSize || at == 0 || at >= x.blocks || oid == 0 {
		return nil, fs.Corrupt
	}
	if v.err != fs.OK {
		return nil, v.err
	}
	p := v.get(at * pageSize)
	if p == nil {
		return nil, v.err
	}
	b := p.data[:]
	if !p.verified {
		if u64(b) != apCheck(b) {
			return nil, fs.BadData
		}
		p.verified = true
	}
	if !x.header(b, oid, kind, sub) {
		return nil, fs.Corrupt
	}
	return b, fs.OK
}

func (x *apfs) header(b []byte, oid uint64, kind, sub uint32) bool {
	return u64(b[8:]) == oid && u64(b[16:]) != 0 && u64(b[16:]) <= x.xid &&
		u32(b[24:]) == kind && u32(b[28:]) == sub
}

func (v *Volume) apObject(at, oid uint64, kind, sub uint32, b []byte) fs.Result {
	x := &v.ap
	if uint64(len(b)) != x.unit {
		return fs.Corrupt
	}
	if x.unit == pageSize {
		src, r := v.apView(at, oid, kind, sub)
		if r == fs.OK {
			copy(b, src)
		}
		return r
	}
	if at == 0 || at >= x.blocks || oid == 0 {
		return fs.Corrupt
	}
	if !v.read(at*x.unit, b) {
		return v.err
	}
	if u64(b) != apCheck(b) {
		return fs.BadData
	}
	if !x.header(b, oid, kind, sub) {
		return fs.Corrupt
	}
	return fs.OK
}

func (v *Volume) apCheckpoint(b []byte) fs.Result {
	x := &v.ap
	if !v.read(0, b) || string(b[32:36]) != "NXSB" || u32(b[24:]) != apEphemeral|apContainer || u64(b[8:]) != 1 {
		return fs.Corrupt
	}
	if u64(b) != apCheck(b) {
		return fs.BadData
	}
	x.blocks = u64(b[40:])
	if x.blocks < 8 || x.blocks > v.bytes/x.unit {
		return fs.Corrupt
	}
	v.bytes = x.blocks * x.unit
	if u64(b[64:]) != 2 {
		return fs.Unsupported
	} // no Fusion or pre-release layouts
	start, count := u64(b[112:]), uint64(u32(b[104:]))
	if count == 0 || count > 10000 || start == 0 || start >= x.blocks || count > x.blocks-start {
		return fs.Unsupported
	}
	var uuid [16]byte
	copy(uuid[:], b[72:88])
	hint := u64(b[16:])
	// Block zero may lag the last committed descriptor, even on an intact
	// disk. Keep the newest candidates in case a checkpoint map or an
	// ephemeral object was torn. Never write after falling back.
	type candidate struct{ at, xid uint64 }
	var newest [8]candidate
	for i := uint64(0); i < count; i++ {
		if !v.read((start+i)*x.unit, b) {
			return v.err
		}
		if u32(b[24:]) != apEphemeral|apContainer || u64(b[8:]) != 1 || string(b[32:36]) != "NXSB" ||
			u64(b) != apCheck(b) || string(b[72:88]) != string(uuid[:]) {
			continue
		}
		c := candidate{start + i, u64(b[16:])}
		for j := range newest {
			if c.xid == 0 {
				break
			}
			if c.xid > newest[j].xid {
				newest[j], c = c, newest[j]
			}
		}
	}
	why := fs.Corrupt
	for i, c := range newest {
		if c.at == 0 {
			break
		}
		x.checkpoint, x.xid, x.space = c.at, c.xid, 0
		if r := v.apCheckMap(start, count, b); r == fs.OK {
			if i != 0 || hint > x.xid {
				v.readOnly, v.damaged = true, true
			}
			return fs.OK
		} else if r == fs.Unsupported || v.err != fs.OK {
			return r
		} else if i == 0 {
			why = r
		}
	}
	return why
}

func (v *Volume) apCheckMap(start, count uint64, b []byte) fs.Result {
	x := &v.ap
	if r := v.apObject(x.checkpoint, 1, apEphemeral|apContainer, 0, b); r != fs.OK {
		return r
	}
	if u64(b[64:]) != 2 || u32(b[180:]) > 100 {
		return fs.Unsupported
	}
	spaceID := u64(b[152:])
	first, n := uint64(u32(b[136:])), uint64(u32(b[140:]))
	base, capacity := u64(b[120:]), uint64(u32(b[108:]))
	index, used := uint64(u32(b[144:])), uint64(u32(b[148:]))
	if uint64(u32(b[36:])) != x.unit || u64(b[40:]) != x.blocks || u64(b[112:]) != start || uint64(u32(b[104:])) != count ||
		first >= count || n < 2 || n > count || start+(first+n-1)%count != x.checkpoint || uint64(u32(b[128:])) != (first+n)%count ||
		base == 0 || base >= x.blocks || capacity > x.blocks-base || base < start+count && base+capacity > start ||
		index >= capacity || used == 0 || used > capacity || uint64(u32(b[132:])) != (index+used)%capacity || u64(b[96:]) <= x.xid {
		return fs.Corrupt
	}
	if used > 16384 {
		return fs.Unsupported
	}
	// Mappings must cover the live interval of the data ring exactly once.
	// A large space manager can occupy several consecutive blocks.
	v.zones.n = 0
	var mapPage [apMaxBlock]byte
	cp := mapPage[:x.unit]
	for i := uint64(0); i+1 < n; i++ {
		id := start + (first+i)%count
		if r := v.apObject(id, id, apPhysical|apCheckpoint, 0, cp); r != fs.OK {
			return r
		}
		if u64(cp[16:]) != x.xid || int(u32(cp[36:])) > (len(cp)-40)/40 || (u32(cp[32:])&1 != 0) != (i+2 == n) {
			return fs.Corrupt
		}
		for j := 0; j < int(u32(cp[36:])); j++ {
			m := cp[40+j*40:]
			id, oid, size := u64(m[32:]), u64(m[24:]), uint64(u32(m[8:]))
			if id < base || id >= base+capacity || oid == 0 || u32(m)&0xc0000000 != apEphemeral || size == 0 || size%x.unit != 0 {
				return fs.Corrupt
			}
			pos := (id - base + capacity - index) % capacity
			if pos+size/x.unit > used || v.zones.add(pos, size/x.unit) != fs.OK {
				return fs.Corrupt
			}
			if size > uint64(len(v.buffer)) {
				return fs.Unsupported
			}
			obj := v.buffer[:size]
			take := min(size, (base+capacity-id)*x.unit)
			if !v.read(id*x.unit, obj[:take]) || !v.read(base*x.unit, obj[take:]) {
				return v.err
			}
			if u64(obj) != apCheck(obj) {
				return fs.BadData
			}
			if u64(obj[8:]) != oid || u64(obj[16:]) != x.xid || u64(obj[24:]) != u64(m) {
				return fs.Corrupt
			}
			if oid == spaceID {
				x.free = u64(obj[72:])
				if x.space != 0 || u64(m) != apEphemeral|apSpaceManager || uint64(u32(obj[32:])) != x.unit ||
					u64(obj[48:]) != x.blocks || x.free > x.blocks {
					return fs.Corrupt
				}
				x.space = id
			}
		}
	}
	if x.space == 0 || v.zones.n != 1 || v.zones.spans[0] != (zone{0, used}) {
		return fs.Corrupt
	}
	return v.apObject(x.checkpoint, 1, apEphemeral|apContainer, 0, b)
}

func (v *Volume) apOmapRoot(at uint64) (uint64, fs.Result) {
	var buf [apMaxBlock]byte
	b := buf[:v.ap.unit]
	if r := v.apObject(at, at, apPhysical|apOmap, 0, b); r != fs.OK {
		return 0, r
	}
	if u32(b[40:]) != apPhysical|apTreeRoot {
		return 0, fs.Unsupported
	}
	return u64(b[48:]), fs.OK
}

// NextVolume returns the next APFS volume slot in this container, or zero
// when the mounted filesystem occupies the partition on its own.
func (v *Volume) NextVolume() int { return v.ap.next }

func (v *Volume) apMount(start int) fs.Result {
	x := &v.ap
	if !v.read(0, v.buffer[:sector]) {
		return v.err
	}
	x.unit = uint64(u32(v.buffer[36:]))
	if x.unit < 4096 || x.unit > apMaxBlock || x.unit&(x.unit-1) != 0 || start < 0 || start >= 100 {
		return fs.Unsupported
	}
	b := v.buffer[:x.unit]
	if r := v.apCheckpoint(b); r != fs.OK {
		return r
	}
	root, r := v.apOmapRoot(u64(b[160:]))
	if r != fs.OK {
		return r
	}
	idx := -1
	var oid uint64
	for i := start; i < int(u32(b[180:])); i++ {
		id := u64(b[184+i*8:])
		if id == 0 {
			continue
		}
		if idx >= 0 {
			x.next = i
			break
		}
		idx, oid = i, id
	}
	if idx < 0 {
		return fs.NoVolume
	}
	x.super, r = v.apResolve(root, oid)
	if r != fs.OK {
		return r
	}
	if r = v.apObject(x.super, oid, apSuper, 0, b); r != fs.OK {
		return r
	}
	if string(b[32:36]) != "APSB" || int(u32(b[36:])) != idx {
		return fs.Corrupt
	}
	x.flags = u64(b[56:])
	if u64(b[264:])&1 == 0 || x.flags & ^uint64(1|2|8) != 0 || u32(b[116:]) != apTreeRoot {
		return fs.Unsupported
	}
	x.root = u64(b[136:])
	x.omap, r = v.apOmapRoot(u64(b[128:]))
	if r != fs.OK {
		return r
	}
	v.setUUID(b[240:256])
	v.setLabel(trim(b[704:960]))
	v.root, r = v.apInode(2)
	if r == fs.OK && !v.root.dir() {
		return fs.Corrupt
	}
	if r == fs.OK && !v.readOnly {
		if check := v.apPrepare(); check != fs.OK {
			v.readOnly = true
			v.damaged = check == fs.BadData || check == fs.Corrupt
		}
	}
	return r
}
