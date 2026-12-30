package fs

import (
	"github.com/adrianliechti/capybara/internal/block"
	checksums "github.com/adrianliechti/capybara/internal/checksum"
)

type Result uint8

const (
	OK Result = iota
	NoVolume
	TooSmall
	Corrupt
	IOError
	ReadOnly
	BadName
	NotFound
	Exists
	Full
	TooLarge
	BadData
	NoSpace
	IsDirectory
	NotDirectory
	NotEmpty
	TooDeep
	Busy
	OtherDisk
	Unsupported
)

func (e Result) String() string {
	switch e {
	case OK:
		return "ok"
	case NoVolume:
		return "no filesystem mounted"
	case TooSmall:
		return "disk too small"
	case Corrupt:
		return "no valid filesystem"
	case IOError:
		return "disk I/O failed"
	case ReadOnly:
		return "filesystem is read-only"
	case BadName:
		return "invalid filename"
	case NotFound:
		return "file not found"
	case Exists:
		return "destination already exists"
	case Full:
		return "too many entries"
	case TooLarge:
		return "too large"
	case BadData:
		return "file checksum mismatch"
	case NoSpace:
		return "disk full"
	case IsDirectory:
		return "is a directory"
	case NotDirectory:
		return "not a directory"
	case NotEmpty:
		return "directory not empty"
	case TooDeep:
		return "too deep, or a directory inside itself"
	case Busy:
		return "file in use"
	case OtherDisk:
		return "it is on another disk"
	case Unsupported:
		return "unsupported filesystem feature"
	}
	return "unknown filesystem error"
}

// A Volume has the shell's files. It owns all its scratch space except for
// what Mount and Extend get. Operations are synchronous and serialized by the
// caller. No heap is needed by the kernel.
type Volume struct {
	data    [MaxSize]byte
	staging [MaxSize]byte

	// UnixNames is for private application mounts only. Keep shell and
	// volume names printable and unambiguous in the command language.
	UnixNames bool

	// Guard is locked for changes, which the volume store may be part of.
	Guard interface {
		Lock()
		Unlock()
	}

	// Beside tells that this disk was prepared next to a main one and should
	// not take its place. Format puts it into the superblocks, where Found and
	// Mount get it from.
	Beside bool
	UUID   UUID
	label  [MaxLabel]byte

	// Set after Mount if the device accepts synchronous transfers up to
	// block.MaxBatch from the mount's transfer buffer.
	BatchIO bool

	// A private mount can reuse a few empty store chunks between
	// rewrites. Leave off when sharing space with other volumes.
	ReuseChunks bool

	dev      block.Device
	readOnly bool
	damaged  bool
	table    []byte
	second   [tableSectors / 64]uint64 // sectors whose second copy is newer

	home [homeBlocks / 64]uint64 // used blocks

	store     *Store
	handle    Handle
	blocks    []uint64 // used ones in the store
	nextChunk int
	// An unaligned 2 MiB replacement can free parts of three chunks.
	spare [3]int // first block of each empty mapping, or zero

	nextSlot int // preferred first slot for fresh continuation records
	seek     extentIndex
	crc      checksums.CRC32
	draft    draft
	pinned   *File // at most one long read on this mount
	changes  int

	// Hint for the next copy-on-write allocation. Any intervening
	// change to the volume invalidates the sequence.
	lastReplace struct {
		slot, revision int
		end            int // block after the last replacement
	}

	// The host can keep descriptors open across calls from several clients.
	// A slot number alone is not an identity after removal and reuse.
	ids *NodeIDs

	// Host mounts supply a wall clock in nanoseconds. Older nodes with no
	// timestamp use the time they became visible, without changing the disk.
	clock     func() uint64
	mountedAt uint64
}

// SetClock enables timestamps for writes through the management console
// and records a fallback time for the root and undated legacy entries.
func (v *Volume) SetClock(now func() uint64) {
	v.clock, v.mountedAt = now, now()
}

func (v *Volume) MountedAt() uint64 { return v.mountedAt }

// NodeIDs are optional, in-memory identities for a single mount. No metadata
// or format change is needed on disk. The caller chooses a fresh mount ID.
type NodeIDs struct {
	mount      uint64
	generation [MaxFiles]uint64
}

func (v *Volume) TrackNodes(ids *NodeIDs, mount uint64) {
	*ids = NodeIDs{mount: mount}
	v.ids = ids
}

// Identity is stable across writes and ordinary renames. The root has
// number zero. An unmounted filesystem never returns a live identity.
func (v *Volume) Identity(number int) (uint64, uint64) {
	if v.ids == nil || v.dev == nil || number < 0 || number > MaxFiles {
		return 0, 0
	}
	if number == 0 {
		return v.ids.mount, 0
	}
	return v.ids.mount, v.ids.generation[number-1]
}

func (v *Volume) invalidateNode(number int) {
	if v.ids != nil {
		v.ids.generation[number-1]++
	}
}

func (v *Volume) Mounted() bool  { return v.dev != nil }
func (v *Volume) ReadOnly() bool { return v.readOnly }

// Revision changes whenever the volume's file handles are invalidated.
// Compare it only on the same Volume, with the mount locked.
func (v *Volume) Revision() int { return v.changes }

// Damaged tells whether entries are missing because the disk lost them. The
// volume is then read-only.
func (v *Volume) Damaged() bool { return v.damaged }

func (v *Volume) begin() {
	if v.Guard != nil {
		v.Guard.Lock()
	}
}

func (v *Volume) end() {
	v.changes++
	if v.Guard != nil {
		v.Guard.Unlock()
	}
}

// writable checks an edit of slot, or a new entry if slot is negative.
func (v *Volume) writable(slot int) Result {
	switch {
	case !v.Mounted():
		return NoVolume
	case v.readOnly:
		return ReadOnly
	case v.draft.active:
		return Busy
	}
	// Keep a pinned file and its ancestors in place, leaving unrelated
	// files available to guests and other sessions.
	if slot >= 0 && v.pinned != nil {
		for n := v.pinned.slot + 1; n != 0; n = v.node(n - 1).parent() {
			if n == slot+1 {
				return Busy
			}
		}
	}
	return OK
}

func (v *Volume) child(dir int, name []byte) int {
	for i := range v.slots() {
		if n := v.node(i); n.named() && n.parent() == dir && same(n.name(), name) {
			return i
		}
	}
	return -1
}

// locate returns the directory of a path and the slot of what it names, or a
// negative one if there is nothing. A directory is its slot plus one, and the
// root is zero.
func (v *Volume) locate(path []byte) (dir int, name []byte, slot int, err Result) {
	if !v.Mounted() {
		return 0, nil, -1, NoVolume
	}
	if len(path) > 1 && path[0] == '/' {
		path = path[1:]
	}
	for {
		cut := 0
		for cut < len(path) && path[cut] != '/' {
			cut++
		}
		if name = path[:cut]; !v.validFileName(name) {
			return 0, nil, -1, BadName
		}
		slot = v.child(dir, name)
		// Keep a mounted disk's block-volume namespace distinct from
		// ordinary files. Existing directories on older media can still
		// be read and moved out of the way.
		if !v.UnixNames && dir == 0 && slot < 0 && string(name) == VolumeDir {
			return 0, nil, -1, BadName
		}
		if cut == len(path) {
			return dir, name, slot, OK
		}
		if slot < 0 {
			return 0, nil, -1, NotFound
		}
		if v.node(slot)[0] != dirNode {
			return 0, nil, -1, NotDirectory
		}
		dir, path = slot+1, path[cut+1:]
	}
}

func (v *Volume) existing(path []byte) (int, Result) {
	_, _, slot, err := v.locate(path)
	if err == OK && slot < 0 {
		err = NotFound
	}
	return slot, err
}

func (v *Volume) file(path []byte) (int, Result) {
	slot, err := v.existing(path)
	if err == OK && v.node(slot)[0] == dirNode {
		err = IsDirectory
	}
	return slot, err
}

// Directory returns the number of a directory for Next. The root is zero.
func (v *Volume) Directory(path []byte) (int, Result) {
	if !v.Mounted() {
		return 0, NoVolume
	}
	if n := len(path); n > 0 && path[n-1] == '/' {
		path = path[:n-1]
	}
	if len(path) == 0 {
		return 0, OK
	}
	slot, err := v.existing(path)
	if err == OK && v.node(slot)[0] != dirNode {
		err = NotDirectory
	}
	return slot + 1, err
}

// Info is one entry of a directory. Its name is borrowed until a change.
type Info struct {
	Name      []byte
	Size      uint64
	Directory bool
	Number    int // for Next, if it is a directory
}

func (v *Volume) info(slot int) Info {
	n := v.node(slot)
	return Info{Name: n.name(), Size: n.size(), Directory: n[0] == dirNode, Number: slot + 1}
}

// Stat describes a file or directory other than the root.
func (v *Volume) Stat(path []byte) (Info, Result) {
	slot, err := v.existing(path)
	if err != OK {
		return Info{}, err
	}
	return v.info(slot), OK
}

func less(a, b []byte) bool {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return len(a) < len(b)
}

// Next returns the entry of a directory whose name follows another. The first
// one follows nil.
func (v *Volume) Next(dir int, after []byte) (Info, bool) {
	best := -1
	for i := range v.slots() {
		n := v.node(i)
		if n.named() && n.parent() == dir && less(after, n.name()) && (best < 0 || less(n.name(), v.node(best).name())) {
			best = i
		}
	}
	if best < 0 {
		return Info{}, false
	}
	return v.info(best), true
}

// Usage counts the files and directories, how many more could be there and
// the bytes in files.
func (v *Volume) Usage() (count, limit int, bytes uint64) {
	for i := range v.slots() {
		if n := v.node(i); n.named() {
			count++
			bytes += n.size()
		}
	}
	return count, v.slots(), bytes
}

// File ends with the next change of any file, unless pinned.
type File struct {
	Size    uint64
	slot    int
	changes int
	at      cursor
}

func (v *Volume) Open(path []byte) (File, Result) {
	slot, err := v.file(path)
	if err != OK {
		return File{}, err
	}
	return File{Size: v.node(slot).size(), slot: slot, changes: v.changes}, OK
}

// Pin opens one stable file for a multi-step read. Unpin it when done.
// A remount also releases it and invalidates further reads.
func (v *Volume) Pin(path []byte, f *File) Result {
	if v.pinned != nil || v.draft.active {
		return Busy
	}
	file, err := v.Open(path)
	if err != OK {
		return err
	}
	*f, v.pinned = file, f
	return OK
}

func (v *Volume) Unpin(f *File) {
	if v.pinned == f {
		v.pinned = nil
	}
}

// ReadAt fills a buffer of whole sectors from an offset at one on, and
// returns how many of the bytes are the file's.
func (v *Volume) ReadAt(f *File, offset uint64, b []byte) (int, Result) {
	if f != v.pinned && f.changes != v.changes || (offset|uint64(len(b)))%block.SectorSize != 0 {
		return 0, IOError
	}
	if offset >= f.Size {
		return 0, OK
	}
	size := int(min(uint64(len(b)), f.Size-offset))
	return size, v.load(v.node(f.slot), &f.at, offset, b[:round(size)])
}

func round(n int) int { return (n + block.SectorSize - 1) &^ (block.SectorSize - 1) }

func (v *Volume) load(n node, c *cursor, offset uint64, b []byte) Result {
	limit := MaxSize
	if v.BatchIO {
		limit = block.MaxBatch
	}
	for len(b) > 0 {
		start, count := v.find(n, c, int(offset/BlockSize))
		inside := offset % BlockSize
		part := min(len(b), limit)
		if count <= limit/BlockSize {
			part = min(part, count*BlockSize-int(inside))
		}
		if err := v.transfer(start, inside, b[:part], false); err != OK {
			return err
		}
		offset += uint64(part)
		b = b[part:]
	}
	return OK
}

// Read returns the contents of a file up to MaxSize, and with TooLarge the
// start of a larger one. The data is borrowed until the next Read. It can be
// passed directly to Write, including an append to another file.
func (v *Volume) Read(path []byte) ([]byte, Result) {
	f, err := v.Open(path)
	if err != OK {
		return nil, err
	}
	n, err := v.ReadAt(&f, 0, v.data[:])
	switch {
	case err != OK:
		return nil, err
	case f.Size > MaxSize:
		return v.data[:n], TooLarge
	case v.crc.Update(0, v.data[:n]) != v.node(f.slot).sum():
		return nil, BadData
	}
	return v.data[:n], OK
}

// Verify reads a whole file and compares its checksum.
func (v *Volume) Verify(path []byte) Result {
	f, err := v.Open(path)
	if err != OK {
		return err
	}
	sum := uint32(0)
	for at := uint64(0); at < f.Size; at += MaxSize {
		n, err := v.ReadAt(&f, at, v.data[:])
		if err != OK {
			return err
		}
		sum = v.crc.Update(sum, v.data[:n])
	}
	if sum != v.node(f.slot).sum() {
		return BadData
	}
	return OK
}

func (v *Volume) freeSlot() int { return v.freeSlotFrom(0) }

func (v *Volume) freeSlotFrom(first int) int {
	for i := first; i < v.slots(); i++ {
		if v.node(i)[0] == freeNode && !(v.draft.active && i == v.draft.slot) {
			return i
		}
	}
	return -1
}

// commit makes one changed node durable, or takes the change back.
func (v *Volume) commit(slot int, old *[nodeSize]byte) Result {
	err := v.writeNode(slot)
	if err == OK {
		err = v.flush()
	}
	if err != OK {
		copy(v.node(slot), old[:])
	} else if v.node(slot)[0] == freeNode && node(old[:]).named() {
		v.invalidateNode(slot + 1)
	}
	return err
}

func (v *Volume) MakeDirectory(path []byte) Result {
	if v.clock == nil {
		return v.createDirectory(path, 0755, 0, false)
	}
	return v.CreateDirectory(path, 0755, v.clock())
}

// CreateDirectory commits the mode and timestamp with the new directory.
func (v *Volume) CreateDirectory(path []byte, mode, now uint64) Result {
	return v.createDirectory(path, mode, now, true)
}

func (v *Volume) createDirectory(path []byte, mode, now uint64, attributes bool) Result {
	if err := v.writable(-1); err != OK {
		return err
	}
	dir, name, slot, err := v.locate(path)
	if err != OK {
		return err
	}
	if slot >= 0 {
		return Exists
	}
	if v.depth(dir) == MaxDepth {
		return TooDeep
	}
	if slot = v.freeSlot(); slot < 0 {
		return Full
	}
	v.begin()
	n := v.node(slot)
	old := [nodeSize]byte(n)
	clear(n)
	n[0] = dirNode
	if v.UnixNames {
		n[1] = unixRecord
	}
	n.setName(dir, name)
	if attributes {
		n.attributes(mode, now)
	}
	err = v.commit(slot, &old)
	v.end()
	return err
}

// depth counts the directories above, or returns more than MaxDepth if they
// lead nowhere.
func (v *Volume) depth(dir int) int {
	for i := 0; i <= MaxDepth; i++ {
		if dir == 0 {
			return i
		}
		if dir > v.slots() || v.node(dir - 1)[0] != dirNode {
			break
		}
		dir = v.node(dir - 1).parent()
	}
	return MaxDepth + 1
}

// Remove deletes a file or an empty directory.
func (v *Volume) Remove(path []byte) Result {
	slot, err := v.existing(path)
	if err != OK {
		return err
	}
	if err := v.writable(slot); err != OK {
		return err
	}
	n := v.node(slot)
	if n[0] == dirNode {
		if _, some := v.Next(slot+1, nil); some {
			return NotEmpty
		}
	}
	v.begin()
	old := [nodeSize]byte(n)
	n[0] = freeNode
	if err = v.commit(slot, &old); err == OK && old[0] == fileNode {
		v.drop(old[:], 0, node(old[:]).blocks(), 0)
	}
	v.end()
	return err
}

// Rename gives a file or directory another name, and possibly another
// directory. It replaces nothing.
func (v *Volume) Rename(from, to []byte) Result {
	return v.rename(from, to, false)
}

func (v *Volume) rename(from, to []byte, unlinked bool) Result {
	slot, err := v.existing(from)
	if err != OK {
		return err
	}
	if err := v.writable(slot); err != OK {
		return err
	}
	dir, name, other, err := v.locate(to)
	if err != OK {
		return err
	}
	if other >= 0 {
		return Exists
	}
	n := v.node(slot)
	if unlinked && n[0] == dirNode {
		if _, some := v.Next(slot+1, nil); some {
			return NotEmpty
		}
	}
	old := [nodeSize]byte(n)
	if len(name) > MaxName && !n.extend() {
		return NoSpace
	}
	n.setName(dir, name)
	if unlinked {
		put32(n[4:], u32(n[4:])|removedBit)
	}
	if n[0] == dirNode {
		// It may have moved into itself, or its own ones too deep.
		for i := range v.slots() {
			if v.node(i)[0] == dirNode && v.depth(i+1) > MaxDepth {
				copy(n, old[:])
				return TooDeep
			}
		}
	}
	v.begin()
	err = v.commit(slot, &old)
	v.end()
	return err
}

// Touch creates an empty file if there is nothing of this name.
func (v *Volume) Touch(path []byte) Result {
	_, _, slot, err := v.locate(path)
	if err != OK || slot >= 0 {
		return err
	}
	return v.Write(path, nil, false)
}

// Write creates or replaces a file, or extends its contents when appendTo is
// true. Either all of it happens or nothing.
func (v *Volume) Write(path, src []byte, appendTo bool) Result {
	if err := v.Create(path, appendTo); err != OK {
		return err
	}
	if err := v.Append(src); err != OK {
		v.Abort()
		return err
	}
	return v.Commit()
}
