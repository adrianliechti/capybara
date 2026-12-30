package media

import (
	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

// Volume fits in one kernel memory block. A separate cache per mount also
// means an unplug cannot leave cached sectors for the next disk in the slot.
type Volume struct {
	// Notify owners of open paths after a committed rename or removal.
	// An empty destination means the old name was removed.
	OnMove func(v *Volume, from, to []byte)
	pages  [240]page
	bulk   [block.MaxTransfer]byte
	fileTest
	traffic                                 Traffic
	clock                                   func() uint64
	zones                                   zones
	ap                                      apfs
	disk                                    block.Device
	part                                    block.Part
	bytes                                   uint64
	readOnly, damaged, changed, markerValid bool
	err                                     fs.Result
	label                                   [fs.MaxLabel]byte
	id                                      fs.UUID
	root                                    node
	ex                                      exfat
	ext                                     ext4
	nt                                      ntfs
	upcase                                  [65536]uint16
	pending                                 [240]uint8
	npending                                int
	hand                                    int
	buckets                                 [512]uint8
	revision                                uint64
	zeros                                   [pageSize]byte
	marker                                  [pageSize]byte
	entry                                   fs.HostEntry
	changes                                 uint32
}

type node struct {
	streamID             uint64
	id                   uint64 // first cluster, inode number or MFT reference
	size, modified, mode uint64
	locked               bool // visible, but cannot be safely changed
	ex                   exLocation
}

func (n node) dir() bool { return n.mode&fs.HostDir != 0 }

func (v *Volume) System() string   { return v.part.System }
func (v *Volume) ReadOnly() bool   { return v.readOnly }
func (v *Volume) Damaged() bool    { return v.damaged }
func (v *Volume) Part() block.Part { return v.part }
func (v *Volume) Label() []byte    { return trim(v.label[:]) }
func (v *Volume) ID() []byte       { return trim(v.id[:]) }
func (v *Volume) Changes() uint32  { return v.changes }

func trim(s []byte) []byte {
	for len(s) > 0 && s[len(s)-1] == 0 {
		s = s[:len(s)-1]
	}
	return s
}

func (v *Volume) setLabel(name []byte) {
	if fs.ValidLabel(name) {
		copy(v.label[:], name)
	}
}

// Mount is for a fresh Volume. It only reads the disk, including on a
// writable mount. A dirty filesystem may still be useful for recovering files.
func (v *Volume) Mount(d block.Device, part block.Part, ro bool) fs.Result {
	return v.MountFrom(d, part, ro, 0)
}

// MountFrom selects a volume in an APFS container. For other filesystems use slot zero.
func (v *Volume) MountFrom(d block.Device, part block.Part, ro bool, slot int) fs.Result {
	if part.Sectors < 8 || part.Sectors > ^uint64(0)/sector || part.First >= d.Sectors() || part.Sectors > d.Sectors()-part.First {
		return fs.Corrupt
	}
	v.disk, v.part, v.bytes = d, part, part.Sectors*sector
	v.readOnly = ro || d.ReadOnly()
	var r fs.Result
	switch part.System {
	case "exFAT":
		r = v.exMount()
	case "ext4":
		r = v.extMount()
	case "NTFS":
		r = v.ntMount()
	case "APFS":
		r = v.apMount(slot)
	default:
		r = fs.Unsupported
	}
	return v.finish(r)
}

// A query either looks up a single component, tests for an empty directory,
// or visits every entry for the shell or SFTP. An empty name can't be a file.
type query struct {
	name  []byte
	found bool
	file  node
	empty bool
	list  []fs.HostEntry
	ids   []uint64
	skip  uint64
	page  bool
	show  func(fs.Info)
	count int
}

// match is called before reading the inode of an entry. An unrepresentable
// name still counts for rmdir and can never alias its truncated spelling.
func (v *Volume) match(q *query, name []byte) bool {
	if q.empty {
		return true
	}
	if len(q.name) == 0 {
		return validName(name)
	}
	return v.SameName(q.name, name)
}

// SameName compares a single component using the mount's lookup rules.
func (v *Volume) SameName(a, b []byte) bool {
	if v.part.System == "APFS" && v.ap.flags&1 != 0 {
		return apFoldEqual(a, b)
	}
	if v.part.System == "ext4" || v.part.System == "APFS" {
		return string(a) == string(b)
	}
	return v.equal(a, b)
}

func (v *Volume) visit(q *query, name []byte, n node) bool {
	if q.empty || len(q.name) != 0 {
		q.found, q.file = true, n
		return true
	}
	if q.skip > 0 {
		q.skip--
		return false
	}
	if v.readOnly {
		n.mode &^= 0222
	}
	if q.show != nil {
		q.show(fs.Info{Name: name, Size: n.size, Directory: n.dir()})
	} else if q.count < len(q.list) {
		n.describe(&q.list[q.count], name)
		if q.ids != nil {
			q.ids[q.count] = n.inode()
		}
	} else {
		v.fail(fs.Full)
		return true
	}
	q.count++
	return q.page && q.count == len(q.list)
}

// A file's first exFAT cluster changes on truncate and can be zero for
// many files. Its directory entry is stable through writes and resizes.
func (n node) inode() uint64 {
	if n.ex.parent.first != 0 {
		return uint64(n.ex.parent.first)<<32 | n.ex.offset/32
	}
	return n.id
}

func (n node) describe(dst *fs.HostEntry, name []byte) {
	*dst = fs.HostEntry{Mode: n.mode, Size: n.size, Modified: n.modified}
	if n.locked {
		dst.Mode &^= 0222
	}
	copy(dst.Name[:], name)
}

func (v *Volume) scan(d node, q *query) fs.Result {
	if !d.dir() {
		return fs.NotDirectory
	}
	switch v.part.System {
	case "exFAT":
		return v.exScan(d, q)
	case "ext4":
		return v.extScan(d, q)
	case "NTFS":
		return v.ntScan(d, q)
	case "APFS":
		return v.apScan(d, q)
	}
	return fs.NoVolume
}

func (v *Volume) child(d node, name []byte) (node, fs.Result) {
	q := query{name: name}
	if r := v.scan(d, &q); r != fs.OK {
		return node{}, r
	}
	if !q.found {
		return node{}, fs.NotFound
	}
	return q.file, fs.OK
}

// Walk only directory entries. Never expand a symlink, junction or a
// dot-dot component supplied by a guest or by a disk.
func (v *Volume) parent(path []byte, avoid uint64) (node, []byte, fs.Result) {
	d := v.root
	if len(path) >= fs.HostPath {
		return d, nil, fs.TooDeep
	}
	for depth := 0; ; depth++ {
		if depth > fs.MaxDepth {
			return d, nil, fs.TooDeep
		}
		base := 0
		for base < len(path) && path[base] != '/' {
			base++
		}
		name := path[:base]
		if !validName(name) {
			return d, nil, fs.BadName
		}
		if len(name) == len(path) {
			return d, name, fs.OK
		}
		next, r := v.child(d, name)
		if r != fs.OK {
			return d, nil, r
		}
		if !next.dir() {
			return d, nil, fs.NotDirectory
		}
		if avoid != 0 && next.id == avoid {
			return d, nil, fs.TooDeep
		}
		d, path = next, path[base+1:]
	}
}

func (v *Volume) lookup(path []byte) (node, fs.Result) {
	if len(path) == 0 {
		return v.root, fs.OK
	}
	d, name, r := v.parent(path, 0)
	if r != fs.OK {
		return node{}, r
	}
	return v.child(d, name)
}

func (v *Volume) Stat(path []byte, out *fs.HostEntry) fs.Result {
	_, r := v.StatInode(path, out)
	return r
}

func (v *Volume) StatInode(path []byte, out *fs.HostEntry) (uint64, fs.Result) {
	n, r := v.lookup(path)
	if r == fs.OK {
		for i := len(path) - 1; i >= 0; i-- {
			if path[i] == '/' {
				path = path[i+1:]
				break
			}
		}
		n.describe(out, path)
		if v.readOnly {
			out.Mode &^= 0222
		}
	}
	return n.inode(), v.finish(r)
}

func (v *Volume) List(path []byte, list []fs.HostEntry, show func(fs.Info)) (int, fs.Result) {
	return v.list(path, query{list: list, show: show})
}

// ReadDir returns a bounded window in disk order. The shell requests inode
// numbers for getdents, while SFTP only needs the directory entries.
func (v *Volume) ReadDir(path []byte, skip uint64, list []fs.HostEntry, ids []uint64) (int, fs.Result) {
	if len(list) == 0 || ids != nil && len(ids) < len(list) {
		return 0, fs.BadData
	}
	return v.list(path, query{list: list, ids: ids, skip: skip, page: true})
}

func (v *Volume) list(path []byte, q query) (int, fs.Result) {
	d, r := v.lookup(path)
	if r == fs.OK {
		r = v.scan(d, &q)
	}
	return q.count, v.finish(r)
}

func (v *Volume) Read(path []byte) ([]byte, fs.Result) {
	n, r := v.HostIO(fs.HostRead, path, 0, v.buffer[:], 0)
	return v.buffer[:n], r
}

func (v *Volume) Space() (total, free uint64, r fs.Result) {
	switch v.part.System {
	case "exFAT":
		total, free = v.exSpace()
	case "ext4":
		total, free = v.extSpace()
	case "NTFS":
		total, free = v.ntSpace()
	case "APFS":
		total, free = v.bytes, v.ap.free*v.ap.unit
	}
	return total, free, v.finish(fs.OK)
}

func (v *Volume) HostIO(op uint64, path []byte, off uint64, data []byte, now uint64) (int, fs.Result) {
	mode := uint64(0644)
	if op == fs.HostMkdir {
		mode = 0755
	}
	n, r := v.operate(op, path, off, data, now, mode)
	if r = v.finish(r); r != fs.OK {
		return 0, r
	}
	if op == fs.HostUnlink || op == fs.HostRmdir {
		v.notifyMove(path, nil)
	}
	return n, fs.OK
}

// Create applies the caller's masked mode in the creation transaction on
// filesystems with Unix permissions. Windows media use their own defaults.
func (v *Volume) Create(path []byte, dir bool, mode, now uint64) fs.Result {
	op := uint64(fs.HostCreate)
	if dir {
		op = fs.HostMkdir
	}
	_, r := v.operate(op, path, 0, nil, now, mode&0777)
	return v.finish(r)
}

func (v *Volume) operate(op uint64, path []byte, off uint64, data []byte, now, mode uint64) (int, fs.Result) {
	if op == fs.HostSpace {
		if len(data) != 32 && len(data) != 40 {
			return 0, fs.BadName
		}
		if _, r := v.lookup(path); r != fs.OK {
			return 0, r
		}
		total, free, r := v.Space()
		clear(data)
		put64(data, total/fs.BlockSize)
		put64(data[8:], free/fs.BlockSize)
		if len(data) == 40 {
			put64(data[32:], fs.HostName)
		}
		return len(data), r
	}
	if op != fs.HostRead && v.readOnly {
		return 0, fs.ReadOnly
	}
	if len(data) != 0 && (op == fs.HostMkdir || op == fs.HostUnlink || op == fs.HostRmdir || op == fs.HostResize) {
		return 0, fs.BadName
	}
	if len(path) == 0 {
		return 0, fs.IsDirectory
	}
	d, name, r := v.parent(path, 0)
	if r != fs.OK {
		return 0, r
	}
	f, r := v.child(d, name)
	if r != fs.OK && r != fs.NotFound {
		return 0, r
	}
	if op == fs.HostRead {
		if r != fs.OK {
			return 0, r
		}
		if f.dir() {
			return 0, fs.IsDirectory
		}
		if off >= f.size {
			return 0, fs.OK
		}
		data = data[:min(uint64(len(data)), f.size-off)]
		switch v.part.System {
		case "exFAT":
			r = v.exRead(f, off, data)
		case "ext4":
			r = v.extRead(f, off, data)
		case "NTFS":
			r = v.ntRead(f, off, data)
		case "APFS":
			r = v.apRead(f, off, data)
		}
		return len(data), r
	}
	if d.locked {
		return 0, fs.ReadOnly
	}
	if r == fs.NotFound {
		if op != fs.HostPut && op != fs.HostCreate && op != fs.HostMkdir {
			return 0, r
		}
		if !v.newName(name) {
			return 0, fs.BadName
		}
		switch v.part.System {
		case "exFAT":
			f, r = v.exCreate(d, name, op == fs.HostMkdir, now)
		case "ext4":
			f, r = v.extCreate(d, name, op == fs.HostMkdir, mode, now)
		case "NTFS":
			f, r = v.ntCreate(d, name, op == fs.HostMkdir, now)
		case "APFS":
			f, r = v.apCreate(d, name, op == fs.HostMkdir, mode, now)
		}
		if r != fs.OK || len(data) == 0 {
			return 0, r
		}
	} else if op == fs.HostMkdir || op == fs.HostCreate {
		return 0, fs.Exists
	}
	if f.locked {
		return 0, fs.ReadOnly
	}
	switch op {
	case fs.HostUnlink, fs.HostRmdir:
		if f.dir() {
			if op == fs.HostUnlink {
				return 0, fs.IsDirectory
			}
			q := query{empty: true}
			if r := v.scan(f, &q); r != fs.OK {
				return 0, r
			}
			if q.found {
				return 0, fs.NotEmpty
			}
		} else if op == fs.HostRmdir {
			return 0, fs.NotDirectory
		}
		return 0, v.remove(d, name, f, now)
	case fs.HostAttrs:
		if len(data) != 8 {
			return 0, fs.BadName
		}
		when := u64(data)
		if v.part.System != "ext4" && v.part.System != "APFS" && off&0777 != f.mode&0777 {
			return 0, fs.Unsupported // no POSIX mode bits on Windows media
		}
		switch v.part.System {
		case "ext4":
			return 0, v.extAttrs(f, off, when, now)
		case "APFS":
			return 0, v.apAttrs(f, off, when, now)
		case "exFAT":
			v.exUpdate(f, when)
			return 0, v.err
		case "NTFS":
			var m ntFile
			if r := v.ntGet(f.id, &m); r != fs.OK {
				return 0, r
			}
			if r := v.ntStorage(&m, false); r != fs.OK {
				return 0, r
			}
			return 0, v.ntSaveInfo(f, &m, when, now)
		}
		return 0, fs.Unsupported
	}
	if f.dir() {
		return 0, fs.IsDirectory
	}
	size := uint64(len(data))
	switch op {
	case fs.HostWritePages:
		if v.part.System != "APFS" || off != 0 {
			return 0, fs.Unsupported
		}
		return len(data), v.apWritePages(f, data, now)
	case fs.HostPut, fs.HostCreate:
		off = 0
	case fs.HostWrite, fs.HostAppend:
		if op == fs.HostAppend {
			off = f.size
		}
		if size == 0 {
			return 0, fs.OK
		}
		if off > ^uint64(0)-size || off > f.size && off-f.size > fs.HostPutLimit {
			return 0, fs.TooLarge
		}
		size = max(f.size, off+size)
	case fs.HostResize:
		if off > f.size && off-f.size > fs.HostPutLimit {
			return 0, fs.TooLarge
		}
		size, off, data = off, 0, nil
	default:
		return 0, fs.Unsupported
	}
	if size > v.bytes {
		return 0, fs.NoSpace
	}
	switch v.part.System {
	case "exFAT":
		r = v.exWrite(f, off, data, size, now)
	case "ext4":
		r = v.extWrite(f, off, data, size, now)
	case "NTFS":
		r = v.ntWrite(f, off, data, size, now)
	case "APFS":
		r = v.apWrite(f, off, data, size, now)
	}
	return len(data), r
}

func (v *Volume) remove(d node, name []byte, f node, now uint64) fs.Result {
	switch v.part.System {
	case "exFAT":
		return v.exRemove(f)
	case "ext4":
		return v.extRemove(d, name, f, now)
	case "NTFS":
		return v.ntRemove(d, f, now)
	case "APFS":
		return v.apRemove(d, f, now)
	}
	return fs.Unsupported
}

func (v *Volume) Rename(from, to []byte, replace bool, now uint64) fs.Result {
	r := v.move(from, to, replace, now)
	moved := v.changed || v.ap.edit.active
	r = v.finish(r)
	if r == fs.OK && moved {
		v.notifyMove(from, to)
	}
	return r
}

func (v *Volume) notifyMove(from, to []byte) {
	if v.OnMove != nil {
		// finish has released the transfer buffer. Use it for the callback
		// so the caller's stack paths never escape in the bare-metal build.
		n := copy(v.bulk[:], from)
		k := copy(v.bulk[n:], to)
		v.OnMove(v, v.bulk[:n], v.bulk[n:n+k])
	}
}

func (v *Volume) move(from, to []byte, replace bool, now uint64) fs.Result {
	if v.readOnly {
		return fs.ReadOnly
	}
	src, old, r := v.parent(from, 0)
	if r != fs.OK {
		return r
	}
	f, r := v.child(src, old)
	if r != fs.OK {
		return r
	}
	var avoid uint64
	if f.dir() {
		avoid = f.id
	}
	dst, name, r := v.parent(to, avoid)
	if r != fs.OK {
		return r
	}
	if f.locked || src.locked || dst.locked {
		return fs.ReadOnly
	}
	if !v.newName(name) {
		return fs.BadName
	}
	other, r := v.child(dst, name)
	if r == fs.OK {
		same := f.id == other.id
		if v.System() == "exFAT" {
			// Every empty exFAT file has first cluster zero. Compare
			// its directory slot, not the location of its data.
			same = src.id == dst.id && f.ex.offset == other.ex.offset
		}
		caseOnly := same && src.id == dst.id && string(old) != string(name) && v.System() != "ext4"
		if !caseOnly {
			if !replace {
				return fs.Exists
			}
			if same {
				return fs.OK
			} // includes two links to one ext4 inode
			if other.locked {
				return fs.ReadOnly
			}
			if other.dir() {
				return fs.IsDirectory
			}
			if f.dir() {
				return fs.NotDirectory
			}
			if r = v.remove(dst, name, other, now); r != fs.OK {
				return r
			}
		}
	} else if r != fs.NotFound {
		return r
	}
	switch v.part.System {
	case "exFAT":
		return v.exRename(f, dst, name)
	case "ext4":
		return v.extRename(src, old, f, dst, name, now)
	case "NTFS":
		return v.ntRename(src, f, dst, name, now)
	case "APFS":
		return v.apRename(src, f, dst, name, now)
	}
	return fs.Unsupported
}

func (v *Volume) setUUID(uuid []byte) {
	if !zeroBytes(uuid) {
		const digits = "0123456789abcdef"
		j := 0
		for i, c := range uuid {
			if i == 4 || i == 6 || i == 8 || i == 10 {
				v.id[j] = '-'
				j++
			}
			v.id[j], v.id[j+1] = digits[c>>4], digits[c&15]
			j += 2
		}
	}
}
