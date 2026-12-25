package media

import (
	"github.com/adrianliechti/capybara/internal/checksum"
	"github.com/adrianliechti/capybara/internal/fs"
)

type ext4 struct {
	journal, orphan                              uint64
	unit, blocks, first, perGroup, groups        uint64
	inodes, perInodeGroup, inodeSize, firstInode uint64
	descSize, table                              uint64
	extra                                        uint16
	csum, flex                                   bool
	seed, validDelta                             uint32
	hashSeed                                     [4]uint32
	unsigned                                     bool
	tree                                         extTree
	checkedMaps                                  [16]extMapProof
	checkedDirs                                  [8]extDirProof
	slices                                       checksum.CRC32
}

const (
	extIndex   = 0x1000
	extExtents = 0x80000
	extInline  = 0x10000000
	extRoot    = 2
)

// The ext4 checksum is the uncomplemented CRC-32C accumulator. Its seed
// depends on the object: superblock, filesystem, group, or inode.
// Four bits at a time with the reflected polynomial 0x82f63b78. Keep
// the table immutable, including on concurrent first mounts.
var castagnoli = [16]uint32{
	0x00000000, 0x105ec76f, 0x20bd8ede, 0x30e349b1,
	0x417b1dbc, 0x5125dad3, 0x61c69362, 0x7198540d,
	0x82f63b78, 0x92a8fc17, 0xa24bb5a6, 0xb21572c9,
	0xc38d26c4, 0xd3d3e1ab, 0xe330a81a, 0xf36e6f75,
}

func crc(seed uint32, b []byte) uint32 {
	for _, c := range b {
		seed ^= uint32(c)
		seed = castagnoli[seed&15] ^ seed>>4
		seed = castagnoli[seed&15] ^ seed>>4
	}
	return seed
}

func (x *ext4) prepareCRC() { x.slices.Init(checksum.Castagnoli) }

func (x *ext4) sum(seed uint32, b []byte) uint32 { return x.slices.Raw(seed, b) }

func crcNumber(seed, n uint32) uint32 {
	var buf [4]byte
	put32(buf[:], n)
	return crc(seed, buf[:])
}

func (v *Volume) extMount() fs.Result {
	s := v.buffer[:1024]
	if !v.read(1024, s) || u16(s[56:]) != 0xef53 {
		return fs.Corrupt
	}
	x := &v.ext
	incompat, ro := u32(s[96:]), u32(s[100:])
	// Require directory file types and the ordinary descriptor table.
	// In particular META_BG, BIGALLOC and separate journals have layouts
	// that cannot be interpreted as the standard block groups.
	const supported = 0x2 | 0x4 | 0x40 | 0x80 | 0x100 | 0x200 | 0x400 | 0x2000 | 0x4000 | 0x8000 | 0x10000 | 0x20000
	if incompat&^uint32(supported) != 0 || incompat&2 == 0 || ro&0x200 != 0 || u32(s[24:]) > 2 {
		return fs.Unsupported
	}
	// Never replay a journal, discard an orphan list, bypass MMP, or
	// change metadata protected by an unsupported accounting feature.
	if u16(s[58:]) != 1 || u32(s[232:]) != 0 || u32(s[92:])&^uint32(4|8|0x10|0x20|0x200|0x800|0x1000) != 0 || incompat & ^uint32(2|0x40|0x80|0x200|0x2000) != 0 ||
		incompat&0x40 == 0 || ro & ^uint32(1|2|8|0x20|0x40|0x400) != 0 {
		v.readOnly = true
	}
	x.csum = ro&0x400 != 0
	x.flex = incompat&0x200 != 0
	if x.csum {
		x.prepareCRC()
		// A dirty marker toggles just VALID_FS. CRC-32C is linear, so
		// its change is independent of the other superblock fields.
		x.validDelta = x.sum(crc(0, []byte{1}), v.zeros[:1020-59])
		if s[373] != 1 {
			return fs.Unsupported
		}
		if u32(s[1020:]) != x.sum(^uint32(0), s[:1020]) {
			return fs.BadData
		}
		x.seed = crc(^uint32(0), s[104:120])
		if incompat&0x2000 != 0 {
			x.seed = u32(s[624:])
		}
	}
	x.unit = 1024 << u32(s[24:])
	for i := range x.hashSeed {
		x.hashSeed[i] = u32(s[236+4*i:])
	}
	x.unsigned = u32(s[352:])&2 != 0
	x.blocks = uint64(u32(s[4:]))
	x.first = uint64(u32(s[20:]))
	x.perGroup = uint64(u32(s[32:]))
	x.inodes, x.perInodeGroup = uint64(u32(s)), uint64(u32(s[40:]))
	x.inodeSize, x.firstInode = uint64(u16(s[88:])), uint64(u32(s[84:]))
	// New inodes need both the minimum and the requested extra fields.
	x.extra = max(u16(s[348:]), u16(s[350:]))
	x.descSize = 32
	if incompat&0x80 != 0 {
		x.blocks |= uint64(u32(s[336:])) << 32
		x.descSize = uint64(u16(s[254:]))
		if x.descSize != 64 {
			return fs.Unsupported
		}
	}
	if u32(s[28:]) != u32(s[24:]) || u32(s[36:]) != u32(s[32:]) || x.blocks < 8 || x.blocks > v.bytes/x.unit || x.first != 1024/x.unit ||
		x.perGroup == 0 || x.perGroup > x.unit*8 || x.perGroup%8 != 0 || x.perInodeGroup == 0 || x.perInodeGroup > x.unit*8 || x.perInodeGroup%8 != 0 ||
		x.inodeSize < 128 || x.inodeSize > x.unit || x.unit%x.inodeSize != 0 || x.firstInode < 11 ||
		x.perInodeGroup < x.unit/x.inodeSize || x.perInodeGroup%(x.unit/x.inodeSize) != 0 ||
		x.inodes < x.firstInode || uint64(x.extra) > x.inodeSize-128 || x.extra%4 != 0 {
		return fs.Corrupt
	}
	x.groups = ceil(x.blocks-x.first, x.perGroup)
	x.table = (x.first + 1) * x.unit
	v.bytes = x.blocks * x.unit
	if x.groups > 0xffffffff || x.groups*x.perInodeGroup != x.inodes || x.table+x.groups*x.descSize > v.bytes {
		return fs.Corrupt
	}
	if r := v.extProtect(s); r != fs.OK {
		return r
	}
	v.setUUID(s[104:120])
	v.setLabel(trim(s[120:136]))
	var root extInode
	if r := v.extGet(extRoot, &root, false); r != fs.OK {
		return r
	}
	v.root = root.node()
	if !v.root.dir() || v.root.size == 0 {
		return fs.Corrupt
	}
	return fs.OK
}

func zeroBytes(b []byte) bool { return checksum.Zero(b) }

func (x *ext4) sumSuper(b []byte) {
	if x.csum {
		put32(b[1020:], x.sum(^uint32(0), b[:1020]))
	}
}

func (v *Volume) extMark(dirty bool) {
	x := &v.ext
	b := v.marker[:1024]
	if !v.markerValid {
		if !v.raw(1024, b, false) {
			return
		}
		if u16(b[56:]) != 0xef53 || u16(b[58:]) != 1 || x.csum && u32(b[1020:]) != x.sum(^uint32(0), b[:1020]) {
			v.fail(fs.BadData)
			return
		}
	}
	if !dirty {
		// Allocation may have staged a newer dirty superblock. Keep
		// its free counts when restoring VALID_FS after the data flush.
		if p := v.cached(0); p != nil && p.pinned && p.valid&0x0c == 0x0c {
			copy(b, p.data[1024:2048])
		}
	}
	if (b[58]&1 != 0) != dirty {
		v.fail(fs.Corrupt)
		return
	}
	b[58] ^= 1
	if x.csum {
		put32(b[1020:], u32(b[1020:])^x.validDelta)
	}
	v.raw(1024, b, true)
}

func (x *ext4) free(s []byte) uint64 {
	n := uint64(u32(s[12:]))
	if x.descSize == 64 {
		n |= uint64(u32(s[344:])) << 32
	}
	return n
}

func (v *Volume) extSpace() (uint64, uint64) {
	var b [1024]byte
	v.read(1024, b[:])
	return v.bytes, v.ext.free(b[:]) * v.ext.unit
}

// Group descriptor offsets on disk. The high halves are present only in
// a 64-byte descriptor. flex_bg can put these blocks in another group.
type extGroup [64]byte

func (g *extGroup) block(at int) uint64 {
	return uint64(u32(g[at:])) | uint64(u32(g[32+at:]))<<32
}

func (v *Volume) extGroup(group uint64, g *extGroup) fs.Result {
	x := &v.ext
	if group >= x.groups {
		return fs.Corrupt
	}
	clear(g[:])
	if !v.read(x.table+group*x.descSize, g[:x.descSize]) {
		return v.err
	}
	if x.csum {
		want := u16(g[30:])
		put16(g[30:], 0)
		got := x.sum(crcNumber(x.seed, uint32(group)), g[:x.descSize])
		if uint16(got) != want {
			return fs.BadData
		}
		put16(g[30:], want)
	}
	last := ceil(x.table+x.descSize*x.groups, x.unit)
	bm, im, it := g.block(0), g.block(4), g.block(8)
	tables := ceil(x.perInodeGroup*x.inodeSize, x.unit)
	start := x.first + group*x.perGroup
	end := min(start+x.perGroup, x.blocks)
	if !x.flex && (bm < start || bm >= end || im < start || im >= end || it < start || it >= end || tables > end-it) {
		return fs.Corrupt
	}
	if bm < last || im < last || it < last || it >= x.blocks || tables > x.blocks-it || bm >= x.blocks || im >= x.blocks ||
		bm == im || bm >= it && bm < it+tables || im >= it && im < it+tables {
		return fs.Corrupt
	}
	return fs.OK
}

type extInode struct {
	id, addr uint64
	seed     uint32
	raw      [pageSize]byte
}

func (e *extInode) flags() uint32 { return u32(e.raw[32:]) }
func (e *extInode) size() uint64  { return uint64(u32(e.raw[4:])) | uint64(u32(e.raw[108:]))<<32 }
func (e *extInode) dir() bool     { return u16(e.raw[:])&0xf000 == 0x4000 }

func (e *extInode) node() node {
	mode := uint64(u16(e.raw[:]) & 0777)
	if e.dir() {
		mode |= fs.HostDir
	}
	mtime := e.time(16, 136)
	// Only ordinary extent-mapped data. Refuse immutable, append-only,
	// encrypted, inline, verity, huge-file and external xattr layouts.
	flags := e.flags()
	locked := !e.dir() && flags&extIndex != 0 || u32(e.raw[20:]) != 0 || flags&^(uint32(extExtents|extIndex|0x80|0x40|0x10000|0x20000)) != 0 || flags&extExtents == 0 ||
		u32(e.raw[104:]) != 0 || u16(e.raw[118:]) != 0
	return node{id: e.id, mode: mode, size: e.size(), modified: mtime, locked: locked}
}

func (v *Volume) extGet(id uint64, e *extInode, newFile bool) fs.Result {
	x := &v.ext
	if id == x.journal || id == x.orphan || id != extRoot && id < x.firstInode {
		return fs.Corrupt
	}
	return v.extReadInode(id, e, newFile)
}

func (v *Volume) extReadInode(id uint64, e *extInode, newFile bool) fs.Result {
	x := &v.ext
	if id == 0 || id > x.inodes {
		return fs.Corrupt
	}
	group, index := (id-1)/x.perInodeGroup, (id-1)%x.perInodeGroup
	var g extGroup
	if r := v.extGroup(group, &g); r != fs.OK {
		return r
	}
	e.id, e.addr = id, g.block(8)*x.unit+index*x.inodeSize
	if newFile {
		clear(e.raw[:])
		if x.inodeSize > 128 {
			put16(e.raw[128:], x.extra)
		}
	} else {
		if u16(g[18:])&1 != 0 || !v.bit(g.block(4)*x.unit, index) {
			return fs.Corrupt
		}
		if !v.read(e.addr, e.raw[:x.inodeSize]) {
			return v.err
		}
		if u16(e.raw[26:]) == 0 || x.inodeSize > 128 && (uint64(u16(e.raw[128:])) > x.inodeSize-128 || u16(e.raw[128:])%4 != 0) {
			return fs.Corrupt
		}
	}
	e.seed = crc(crcNumber(x.seed, uint32(id)), e.raw[100:104])
	if x.csum && !newFile {
		low, high := u16(e.raw[124:]), u16(e.raw[130:])
		e.checksum(x)
		if low != u16(e.raw[124:]) || high != u16(e.raw[130:]) {
			return fs.BadData
		}
	}
	return fs.OK
}

func (e *extInode) checksum(x *ext4) {
	size := x.inodeSize
	high := size > 128 && u16(e.raw[128:]) >= 4
	put16(e.raw[124:], 0)
	if high {
		put16(e.raw[130:], 0)
	}
	sum := x.sum(e.seed, e.raw[:size])
	put16(e.raw[124:], uint16(sum))
	if high {
		put16(e.raw[130:], uint16(sum>>16))
	}
}

// The base seconds field is signed. The low two bits of the extra
// timestamp select the epoch above those seconds, including after 2038.
func (e *extInode) time(base, extra int) uint64 {
	sec := int64(int32(u32(e.raw[base:])))
	var ns uint32
	if int(u16(e.raw[128:])) >= extra+4-128 {
		f := u32(e.raw[extra:])
		sec += int64(f&3) << 32
		ns = f >> 2
	}
	return uint64(sec)*1e9 + uint64(ns)
}

func (e *extInode) setTime(base, extra int, now uint64) {
	sec := int64(now) / 1e9
	frac := int64(now) % 1e9
	if frac < 0 {
		sec--
		frac += 1e9
	}
	sec = max(sec, -1<<31)
	if int(u16(e.raw[128:])) >= extra+4-128 {
		epoch := uint32((sec + (1 << 31)) >> 32)
		put32(e.raw[extra:], uint32(frac)<<2|epoch)
	} else {
		sec = min(sec, 1<<31-1)
	}
	put32(e.raw[base:], uint32(sec))
}

func (e *extInode) times(now uint64) {
	e.setTime(12, 132, now)
	e.setTime(16, 136, now)
}

func (v *Volume) extStore(e *extInode) {
	// Rewriting a file in place may leave the allocation maps unchanged.
	// Validate the whole inode bitmap even when no allocation was needed.
	var m extMap
	if r := v.extBitmap(&m, (e.id-1)/v.ext.perInodeGroup, true); r != fs.OK {
		v.fail(r)
		return
	}
	if !m.used(e.id - m.base) {
		v.fail(fs.Corrupt)
		return
	}
	if v.ext.csum {
		e.checksum(&v.ext)
	}
	v.stage(e.addr, e.raw[:v.ext.inodeSize], record)
}

func (v *Volume) extAttrs(f node, mode, when, now uint64) fs.Result {
	var e extInode
	if r := v.extGet(f.id, &e, false); r != fs.OK {
		return r
	}
	put16(e.raw[:], u16(e.raw[:])&^0777|uint16(mode&0777))
	e.setTime(12, 132, now)
	e.setTime(16, 136, when)
	v.extStore(&e)
	return v.err
}
