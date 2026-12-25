package media

import (
	"github.com/adrianliechti/capybara/internal/checksum"
	"github.com/adrianliechti/capybara/internal/fs"
)

const (
	ntStandard = 0x10
	ntList     = 0x20
	ntName     = 0x30
	ntSecurity = 0x50
	ntLabel    = 0x60
	ntVolume   = 0x70
	ntData     = 0x80
	ntRoot     = 0x90
	ntIndex    = 0xa0
	ntBitmap   = 0xb0
	ntReparse  = 0xc0
	ntNumber   = 1<<48 - 1
	ntFirst    = 24 // reserved MFT records precede ordinary files
	ntEpoch    = 116444736000000000
)

type ntfs struct {
	master                      ntFile
	protected, masterValid      bool
	unit, count                 uint64
	recordSize, indexSize       int
	mft, mirror, volume, bitmap uint64
	hint                        uint64
	index                       ntKeys
	stack                       [16]ntFile
}

func (x *ntfs) mirrors() uint64 { return max(4, x.unit/uint64(x.recordSize)) }

func ntSize(code byte, unit uint64) int {
	if code >= 0x80 {
		if code < 0xf0 {
			return 0
		}
		return 1 << (256 - int(code))
	}
	return int(code) * int(unit)
}

func (v *Volume) ntMount() fs.Result {
	b := v.buffer[:sector]
	if !v.read(0, b) || string(b[3:11]) != "NTFS    " || u16(b[510:]) != 0xaa55 {
		return fs.Corrupt
	}
	x := &v.nt
	spc := uint64(b[13])
	if b[13] >= 0xf4 {
		spc = uint64(1) << uint(256-int(b[13]))
	}
	logical := uint64(u16(b[11:]))
	if logical < sector || logical > pageSize || logical&(logical-1) != 0 || spc == 0 || spc&(spc-1) != 0 {
		return fs.Unsupported
	}
	x.unit = spc * logical
	x.recordSize, x.indexSize = ntSize(b[64], x.unit), ntSize(b[68], x.unit)
	if x.recordSize < sector || x.recordSize > pageSize || x.recordSize&(x.recordSize-1) != 0 ||
		x.indexSize < sector || x.indexSize > pageSize || x.indexSize&(x.indexSize-1) != 0 {
		return fs.Unsupported
	}
	sectors := u64(b[40:])
	if sectors > v.bytes/logical || sectors < 16 {
		return fs.Corrupt
	}
	x.count = sectors / spc
	if u64(b[48:]) >= x.count || u64(b[56:]) >= x.count || u64(b[48:]) == 0 || u64(b[56:]) == 0 {
		return fs.Corrupt
	}
	// The secondary boot record follows the reported sector count.
	if sectors >= v.bytes/logical {
		v.readOnly = true
	} else if !v.rawBootMatch(b, sectors*logical) {
		v.readOnly = true
	}
	v.bytes = sectors * logical
	x.mft, x.mirror = u64(b[48:])*x.unit, u64(b[56:])*x.unit
	hexSerial(v.id[:16], u64(b[72:]))
	var m ntFile
	if r := v.ntGet(0, &m); r != fs.OK {
		return r
	}
	data := m.attr(ntData)
	if data == nil || data[8] != 1 || data.size() < uint64(16*x.recordSize) || m.attr(ntBitmap) == nil {
		return fs.Corrupt
	}
	first, span, r := v.ntExtent(data, 0)
	if r != fs.OK || first != x.mft || span < x.mirrors()*uint64(x.recordSize) || x.mft == x.mirror {
		return fs.Corrupt
	}
	x.volume = x.mft + uint64(3*x.recordSize)
	if r = v.ntGet(1, &m); r != fs.OK {
		return r
	}
	mirror := m.attr(ntData)
	length := x.mirrors() * uint64(x.recordSize)
	at, span, r := v.ntExtent(mirror, 0)
	if r != fs.OK || at != x.mirror || span < length || mirror.size() != length ||
		x.mft < x.mirror+length && x.mirror < x.mft+length {
		return fs.Corrupt
	}
	if r = v.ntGet(3, &m); r != fs.OK {
		return r
	}
	info := m.attr(ntVolume).value()
	if len(info) < 12 || info[8] != 3 {
		return fs.Unsupported
	}
	if u16(info[10:]) != 0 || info[9] != 1 {
		v.readOnly = true
	}
	v.setLabel(utf8name(v.entry.Name[:], m.attr(ntLabel).value()))
	if r = v.ntGet(6, &m); r != fs.OK {
		return r
	}
	data = m.attr(ntData)
	if data == nil || data[8] != 1 || data.size() < ceil(x.count, 8) {
		return fs.Corrupt
	}
	x.bitmap, span, r = v.ntExtent(data, 0)
	if r != fs.OK || x.bitmap == 0 {
		return fs.Corrupt
	}
	if span < ceil(x.count, 8) {
		return fs.Unsupported
	}
	x.hint = x.count / 8
	if r = v.ntGet(10, &m); r != fs.OK {
		return r
	}
	data = m.attr(ntData)
	if data == nil || data.size() != 2*uint64(len(v.upcase)) {
		return fs.Corrupt
	}
	for i := 0; i < len(v.upcase); i += len(v.buffer) / 2 {
		if r = v.ntAccess(data, uint64(i*2), v.buffer[:], 0); r != fs.OK {
			return r
		}
		for j := 0; j < len(v.buffer); j += 2 {
			v.upcase[i+j/2] = u16(v.buffer[j:])
		}
	}
	if !v.safeUpcase() {
		return fs.Corrupt
	}
	if r = v.ntGet(5, &m); r != fs.OK {
		return r
	}
	if u16(m[22:])&2 == 0 {
		return fs.Corrupt
	}
	v.root = node{id: m.ref(5), mode: fs.HostDir | 0755}
	if !v.readOnly {
		if !v.ntClean() {
			v.readOnly = true
		} else if r := v.ntProtect(); r == fs.Unsupported {
			v.readOnly = true
		} else if r != fs.OK {
			return r
		}
		// A sleeping Windows system may still have metadata cached.
		if _, r = v.child(v.root, []byte("hiberfil.sys")); r != fs.NotFound {
			v.readOnly = true
		}
	}
	return fs.OK
}

// Validate both copies of the first MFT records and the restart pages of
// the transaction log. Never reset a log that another driver must replay.
func (v *Volume) ntClean() bool {
	x := &v.nt
	var m, copyFile ntFile
	// At least four records, or a full cluster on large-cluster disks.
	// Some mirrored slots are free, so compare their raw contents too.
	for i := uint64(0); i < x.mirrors(); i++ {
		off := i * uint64(x.recordSize)
		a, b := m[:x.recordSize], copyFile[:x.recordSize]
		if !v.read(x.mft+off, a) || !v.read(x.mirror+off, b) {
			return false
		}
		if string(a) == string(b) {
			continue
		}
		if !ntFix(a, false) || !ntFix(b, false) || !m.valid(x) || !copyFile.valid(x) || m.first() != copyFile.first() ||
			string(a[16:42]) != string(b[16:42]) || string(a[m.first():m.used()]) != string(b[copyFile.first():copyFile.used()]) {
			return false
		}
	}
	if v.ntGet(2, &m) != fs.OK {
		return false
	}
	log := m.attr(ntData)
	if log == nil || log.size() < 8192 {
		return false
	}
	b := v.buffer[:4096]
	empty := false
	for i := range 2 {
		if v.ntAccess(log, uint64(i*4096), b, 0) != fs.OK {
			return false
		}
		if blank := u32(b) == 0xffffffff; i == 0 {
			empty = blank
		} else if blank != empty {
			return false
		}
		if empty {
			if checksum.FullBytes(b) != len(b) {
				return false
			}
			continue
		}
		if !ntRestart(b, log.size()) {
			return false
		}
	}
	return true
}

// A clean bit in a malformed restart page cannot establish that the
// log needs no replay. Validate the page, restart area and both lists
// of fixed-size log client records, including back-links and cycles.
func ntRestart(b []byte, logSize uint64) bool {
	const page = 4096
	if len(b) != page || string(b[:4]) != "RSTR" || !ntFix(b, false) || u16(b[4:]) < 30 || u64(b[8:]) != 0 ||
		u32(b[16:]) != page || u32(b[20:]) != page || u32(b[26:]) != 0x10001 && u32(b[26:]) != 0x20000 {
		return false
	}
	at := int(u16(b[24:]))
	if at%8 != 0 || at < int(u16(b[4:]))+2*int(u16(b[6:])) || at+48 > sector-2 {
		return false
	}
	a := b[at:]
	n, size, first := int(u16(a[8:])), int(u16(a[20:])), int(u16(a[22:]))
	length := u64(a[24:])
	if n == 0 || first < 48 || first%8 != 0 || at+first > sector-2 || first+n*160 > size || size > len(a) ||
		length > logSize || length < 3*page || length%page != 0 || u16(a[36:])%8 != 0 || u16(a[38:])%8 != 0 ||
		u16(a[36:]) == 0 || u16(a[38:]) == 0 || int(u16(a[36:]))+int(u16(a[38:])) > page ||
		u16(a[14:])&2 == 0 && u16(a[12:]) != 0xffff {
		return false
	}
	bits := uint32(67)
	for ; length != 0; length >>= 1 {
		bits--
	}
	if u32(a[16:]) != bits {
		return false
	}
	var seen uint32 // at most 25 clients fit on a 4 KiB restart page
	for _, head := range [...]uint16{u16(a[10:]), u16(a[12:])} {
		prev := uint16(0xffff)
		for idx := head; idx != 0xffff; {
			if int(idx) >= n || seen&(1<<idx) != 0 {
				return false
			}
			seen |= 1 << idx
			client := a[first+int(idx)*160:]
			if u16(client[16:]) != prev || u32(client[28:]) > 128 || u32(client[28:])%2 != 0 {
				return false
			}
			prev, idx = idx, u16(client[18:])
		}
	}
	return seen == (1<<uint(n))-1
}

func (v *Volume) ntSpace() (uint64, uint64) {
	x := &v.nt
	return x.count * x.unit, v.freeBits(x.bitmap, x.count) * x.unit
}

func (v *Volume) ntMark(dirty bool) {
	x := &v.nt
	m := (*ntFile)(&v.marker)
	b := m[:x.recordSize]
	if !v.markerValid && !v.raw(x.volume, b, false) || !ntFix(b, false) || !m.valid(x) {
		v.fail(fs.Corrupt)
		return
	}
	info := m.attr(ntVolume).value()
	if len(info) < 12 || info[8] != 3 || info[9] != 1 || dirty && u16(info[10:]) != 0 || !dirty && u16(info[10:]) != 1 {
		v.fail(fs.Corrupt)
		return
	}
	if dirty {
		info[10] |= 1
	} else {
		info[10] &^= 1
	}
	if !ntFix(b, true) {
		v.fail(fs.Corrupt)
		return
	}
	// The primary dirty flag is the first write and the last to clear.
	other := x.mirror + uint64(3*x.recordSize)
	if dirty {
		v.raw(x.volume, b, true)
		v.raw(other, b, true)
	} else {
		v.raw(other, b, true)
		v.raw(x.volume, b, true)
	}
}

// FILE and INDX records protect the final word of each sector with the
// same update sequence number. Validate every sector before unpacking it.
func ntFix(b []byte, pack bool) bool {
	off, n := int(u16(b[4:])), int(u16(b[6:]))
	if off < 8 || off%2 != 0 || n != len(b)/sector+1 || off+2*n > sector-2 {
		return false
	}
	seq := u16(b[off:])
	if pack {
		seq++
		if seq == 0 || seq == 0xffff {
			seq = 1
		}
		put16(b[off:], seq)
	}
	for i := 1; i < n; i++ {
		end := b[i*sector-2:]
		save := b[off+2*i:]
		if pack {
			put16(save, u16(end))
			put16(end, seq)
		} else {
			if u16(end) != seq {
				return false
			}
			put16(end, u16(save))
		}
	}
	return true
}

type ntFile [pageSize]byte
type ntAttr []byte

func (m *ntFile) ref(id uint64) uint64 { return uint64(u16(m[16:]))<<48 | id&ntNumber }
func (m *ntFile) used() int            { return int(u32(m[24:])) }
func (m *ntFile) first() int           { return int(u16(m[20:])) }
func (m *ntFile) dir() bool            { return u16(m[22:])&2 != 0 }

func (m *ntFile) valid(x *ntfs) bool {
	size := x.recordSize
	first, used := m.first(), m.used()
	if string(m[:4]) != "FILE" || first < 42 || u16(m[4:]) < 42 || first%8 != 0 || used%8 != 0 || used > size || used < first+8 ||
		int(u32(m[28:])) != size || int(u16(m[4:]))+2*int(u16(m[6:])) > first {
		return false
	}
	var prev uint32
	for pos := first; pos+8 <= used; {
		if u32(m[pos:]) == 0xffffffff {
			return true
		}
		kind := u32(m[pos:])
		if kind == 0 || kind&15 != 0 || kind > 0x100 || kind < prev {
			return false
		}
		prev = kind
		n := int(u32(m[pos+4:]))
		if n < 24 || n%8 != 0 || n > used-pos {
			return false
		}
		a := m[pos : pos+n]
		name := int(u16(a[10:]))
		end := name + 2*int(a[9])
		if end > n || a[9] != 0 && name%2 != 0 {
			return false
		}
		switch a[8] {
		case 0:
			start := int(u16(a[20:]))
			if start < 24 || a[9] != 0 && (name < 24 || end > start) || start+int(u32(a[16:])) > n {
				return false
			}
		case 1:
			if n < 64 {
				return false
			}
			start := int(u16(a[32:]))
			length, allocated := u64(a[48:]), u64(a[40:])
			header := 64
			if u16(a[12:])&0x80ff != 0 && u64(a[16:]) == 0 {
				header = 72
				if n < header || u64(a[64:]) > allocated || u64(a[64:])%x.unit != 0 {
					return false
				}
			} else if u16(a[34:]) != 0 || allocated > x.count*x.unit || u64(a[24:])+1 > x.count {
				return false
			}
			if start < header || start >= n || a[9] != 0 && (name < header || end > start) || u64(a[56:]) > length || length > allocated ||
				allocated%x.unit != 0 || u64(a[16:]) > u64(a[24:])+1 {
				return false
			}
		default:
			return false
		}
		pos += n
	}
	return false
}

func (m *ntFile) find(kind uint32) (int, ntAttr) {
	for at := m.first(); ; {
		if u32(m[at:]) > kind {
			return at, nil
		}
		n := int(u32(m[at+4:]))
		a := m[at : at+n]
		if u32(a) == kind && (a[9] == 0 || kind >= ntRoot && kind <= ntBitmap && a[9] == 4 && string(a[u16(a[10:]):int(u16(a[10:]))+8]) == "$\x00I\x003\x000\x00") {
			return at, a
		}
		at += n
	}
}

func (m *ntFile) attr(kind uint32) ntAttr { _, a := m.find(kind); return a }
func (a ntAttr) value() []byte {
	if a == nil || a[8] != 0 {
		return nil
	}
	start := int(u16(a[20:]))
	return a[start : start+int(u32(a[16:]))]
}
func (a ntAttr) size() uint64 {
	if a[8] == 0 {
		return uint64(u32(a[16:]))
	}
	return u64(a[48:])
}

// Every MFT reference needs the same mapping pairs and record bitmap.
// Keep the unpacked record zero, expiring it as soon as a plan edits it.
func (v *Volume) ntMaster() fs.Result {
	if !v.nt.masterValid {
		if r := v.ntGet(0, &v.nt.master); r != fs.OK {
			return r
		}
		v.nt.masterValid = true
	}
	return fs.OK
}

func (v *Volume) ntGet(ref uint64, m *ntFile) fs.Result {
	x := &v.nt
	id := ref & ntNumber
	b := m[:x.recordSize]
	if id == 0 {
		if !v.read(x.mft, b) {
			return v.err
		}
	} else {
		master := &x.master
		if r := v.ntMaster(); r != fs.OK {
			return r
		}
		var bit [1]byte
		if r := v.ntAccess(master.attr(ntBitmap), id/8, bit[:], 0); r != fs.OK {
			return r
		}
		if bit[0]&(1<<(id%8)) == 0 {
			return fs.Corrupt
		}
		a := master.attr(ntData)
		if a == nil || a[8] != 1 {
			return fs.Corrupt
		}
		if r := v.ntAccess(a, id*uint64(x.recordSize), b, 0); r != fs.OK {
			return r
		}
	}
	if !ntFix(b, false) || !m.valid(x) || u16(m[4:]) >= 48 && uint64(u32(m[44:])) != id&0xffffffff || u16(m[22:])&1 == 0 || ref > ntNumber && m.ref(id) != ref || u64(m[32:]) != 0 {
		return fs.Corrupt
	}
	if m.attr(ntList) != nil {
		return fs.Unsupported
	}
	return fs.OK
}

func (v *Volume) ntStore(id uint64, m *ntFile) fs.Result {
	x := &v.nt
	id &= ntNumber
	var enc ntFile
	b := enc[:x.recordSize]
	copy(b, m[:x.recordSize])
	if !m.valid(x) || !ntFix(b, true) {
		return fs.Corrupt
	}
	// Only MFT or root directory edits can resize a system stream.
	if id == 0 || id == 5 {
		x.protected = false
	}
	if id == 0 {
		x.masterValid = false
		v.stage(x.mft, b, record)
	} else {
		master := &x.master
		if r := v.ntMaster(); r != fs.OK {
			return r
		}
		a := master.attr(ntData)
		if a == nil || a[8] != 1 {
			return fs.Corrupt
		}
		if r := v.ntAccess(a, id*uint64(x.recordSize), b, record); r != fs.OK {
			return r
		}
	}
	if id < x.mirrors() {
		v.stage(x.mirror+id*uint64(x.recordSize), b, record)
	}
	return v.err
}

// Boot copies can differ in bootstrap code but must agree on geometry
// and identity. Never rewrite a mismatched backup during discovery.
func (v *Volume) rawBootMatch(primary []byte, at uint64) bool {
	backup := v.marker[:sector]
	return v.raw(at, backup, false) && string(backup[3:80]) == string(primary[3:80]) && u16(backup[510:]) == 0xaa55
}
