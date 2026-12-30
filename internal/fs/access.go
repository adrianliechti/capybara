package fs

import "github.com/adrianliechti/capybara/internal/block"

// Numbered entries allow an open descriptor to follow a rename. The caller
// keeps an open entry from being removed and its slot reused.
const MaxPath = (UnixMaxName + 1) * (MaxDepth + 1)

const (
	attributesBit = 1 << 31
	symlinkBit    = 1 << 30
	removedBit    = 1 << 29
	socketBit     = 1 << 28
)

func (v *Volume) validFileName(name []byte) bool {
	if !v.UnixNames {
		return validName(name)
	}
	if len(name) == 0 || len(name) > UnixMaxName || string(name) == "." || string(name) == ".." {
		return false
	}
	for _, b := range name {
		if b == 0 || b == '/' {
			return false
		}
	}
	return true
}

// CreateFile includes the mode and timestamps in the same commit as
// the contents. Append and Commit or Abort follow, as for Create.
func (v *Volume) CreateFile(path []byte, mode, now uint64, exclusive bool) Result {
	dir, name, slot, err := v.locate(path)
	if err != OK {
		return err
	}
	if exclusive && slot >= 0 {
		return Exists
	}
	if err := v.createSlot(dir, name, slot, false); err != OK {
		return err
	}
	node(v.draft.node[:]).attributes(mode, now)
	return OK
}

// Symlink commits the type and the target together. WFS2 itself never
// traverses a link. The caller resolves it inside the application's root.
func (v *Volume) Symlink(path, target []byte, modified uint64) Result {
	if len(target) == 0 || len(target) > MaxPath {
		return BadName
	}
	if err := v.CreateFile(path, 0777, modified, true); err != OK {
		return err
	}
	n := node(v.draft.node[:])
	put32(n[4:], u32(n[4:])|symlinkBit)
	if err := v.Append(target); err != OK {
		v.Abort()
		return err
	}
	return v.Commit()
}

func (v *Volume) SymlinkAt(number int) bool {
	return v.marked(number, symlinkBit)
}

// Socket reserves a pathname until unlink. Only the node persists, never
// the endpoint, which belongs to the application that called bind.
func (v *Volume) Socket(path []byte, mode, now uint64) (int, Result) {
	if err := v.CreateFile(path, mode, now, true); err != OK {
		return 0, err
	}
	n := node(v.draft.node[:])
	put32(n[4:], u32(n[4:])|socketBit)
	number := v.draft.slot + 1
	return number, v.Commit()
}

func (v *Volume) SocketAt(number int) bool {
	return v.marked(number, socketBit)
}

func (v *Volume) marked(number int, bit uint32) bool {
	if number < 1 || number > v.slots() {
		return false
	}
	n := v.node(number - 1)
	return n.named() && u32(n[4:])&bit != 0
}

// UnlinkOpen keeps the bytes reachable by their slot until the last
// descriptor closes. After a crash the next mount can reclaim the slot.
func (v *Volume) UnlinkOpen(path, hidden []byte) Result {
	return v.rename(path, hidden, true)
}

func (v *Volume) Unlinked(number int) bool {
	return v.marked(number, removedBit)
}

func (v *Volume) Entry(number int) (Info, bool) {
	if number < 1 || number > v.slots() || !v.node(number-1).named() {
		return Info{}, false
	}
	return v.info(number - 1), true
}

// FreeSlots excludes the continuation nodes of fragmented files.
func (v *Volume) FreeSlots() int {
	count := 0
	for i := range v.slots() {
		if v.node(i)[0] == freeNode && !(v.draft.active && i == v.draft.slot) {
			count++
		}
	}
	return count
}

// In returns the numbered entry if it belongs to dir. Directory cursors
// can walk the table in linear time, without sorting or retaining names.
func (v *Volume) In(dir, number int) (Info, bool) {
	e, ok := v.Entry(number)
	return e, ok && v.node(number-1).parent() == dir
}

// Path puts an absolute path in dst, including the leading slash.
func (v *Volume) Path(number int, dst []byte) ([]byte, Result) {
	i := len(dst)
	for number != 0 {
		e, ok := v.Entry(number)
		if !ok {
			return nil, NotFound
		}
		i -= 1 + len(e.Name)
		if i < 0 {
			return nil, TooDeep
		}
		dst[i] = '/'
		copy(dst[i+1:], e.Name)
		number = v.node(number - 1).parent()
	}
	if i == len(dst) {
		if i == 0 {
			return nil, TooDeep
		}
		i--
		dst[i] = '/'
	}
	return dst[i:], OK
}

// Files created by a user process can also have Unix permission bits and
// a modification time. Older entries have zero in both reserved fields.
func (v *Volume) Attributes(number int) (mode, modified uint64) {
	e, ok := v.Entry(number)
	if !ok {
		return 0, 0
	}
	n := v.node(number - 1)
	if bits := u32(n[4:]); bits&attributesBit != 0 {
		return uint64(bits & 0777), u64(n[24:])
	}
	if e.Directory {
		return 0755, v.mountedAt
	}
	return 0644, v.mountedAt
}

func (n node) attributes(mode, modified uint64) {
	put32(n[4:], u32(n[4:])&(symlinkBit|removedBit|socketBit)|attributesBit|uint32(mode&0777))
	put64(n[24:], modified)
	if n.extended() {
		put64(n[unixTimes:], modified)
		put64(n[unixTimes+8:], modified)
	}
}

// Times returns nanosecond timestamps. Legacy nodes have only mtime.
func (v *Volume) Times(number int) (accessed, modified, changed uint64) {
	_, modified = v.Attributes(number)
	if number > 0 && number <= v.slots() {
		if n := v.node(number - 1); n.named() && n.extended() && u32(n[4:])&attributesBit != 0 {
			return u64(n[unixTimes:]), modified, u64(n[unixTimes+8:])
		}
	}
	return modified, modified, modified
}

func (v *Volume) SetAttributes(number int, mode, modified uint64) Result {
	return v.SetMetadata(number, mode, modified, modified, modified)
}

// SetMetadata commits permission and time changes in one table sector.
func (v *Volume) SetMetadata(number int, mode, accessed, modified, changed uint64) Result {
	if _, ok := v.Entry(number); !ok {
		return NotFound
	}
	if err := v.writable(number - 1); err != OK {
		return err
	}
	n := v.node(number - 1)
	old := [nodeSize]byte(n)
	if (accessed != modified || changed != modified) && !n.extended() {
		if !v.UnixNames || !n.extend() {
			return NoSpace
		}
	}
	v.begin()
	n.attributes(mode, modified)
	if n.extended() {
		put64(n[unixTimes:], accessed)
		put64(n[unixTimes+8:], changed)
	}
	err := v.commit(number-1, &old)
	v.end()
	return err
}

// ReadBytes allows a short or unaligned transfer. Only the caller's bytes,
// never sector padding or data from the next file, leave the volume.
func (v *Volume) ReadBytes(number int, offset uint64, dst []byte) (int, Result) {
	return v.readBytes(number, offset, dst, nil)
}

// ReadBuffer is like ReadBytes for a mount's stable transfer buffer.
// Complete sectors within the file can go directly to the device.
// On I/O failure discard the buffer, including any partial transfer.
func (v *Volume) ReadBuffer(number int, offset uint64, dst []byte) (int, Result) {
	return v.readBytes(number, offset, dst, dst)
}

// As in rewrite, keep ordinary callers' stack buffers out of device interfaces.
func (v *Volume) readBytes(number int, offset uint64, dst, stable []byte) (int, Result) {
	e, ok := v.Entry(number)
	if !ok {
		return 0, NotFound
	}
	if e.Directory {
		return 0, IsDirectory
	}
	n := v.node(number - 1)
	var at cursor
	if len(dst) > 0 && offset < e.Size && offset >= BlockSize*uint64(n.inlineCount()) && n.next() >= 0 {
		at = v.seekBlock(n, number-1, int(offset/BlockSize))
	}
	if v.BatchIO && len(stable) > 0 && len(stable) <= block.MaxBatch &&
		(offset|uint64(len(stable)))%block.SectorSize == 0 &&
		offset < e.Size && uint64(len(stable)) <= e.Size-offset {
		if err := v.load(n, &at, offset, stable); err != OK {
			return 0, err
		}
		return len(stable), OK
	}
	done := 0
	for len(dst) != 0 && offset < e.Size {
		skip := int(offset % block.SectorSize)
		size := min(len(dst), MaxSize-skip, int(e.Size-offset))
		b := v.data[:round(skip+size)]
		if err := v.load(n, &at, offset-uint64(skip), b); err != OK {
			return done, err
		}
		copy(dst, b[skip:skip+size])
		dst, offset, done = dst[size:], offset+uint64(size), done+size
	}
	return done, OK
}

// Rewrite changes a byte range and sets the final size. Bytes outside the
// range keep their contents, or are zero beyond the old end. Keep the file
// number through renames, even for an unlinked private file.
func (v *Volume) Rewrite(number int, offset uint64, src []byte, size, modified uint64) Result {
	return v.rewrite(number, offset, src, size, modified, nil, nil)
}

// MaxOverwrite bounds a buffered draft. Each transfer still observes
// the extent boundaries and the device's batch limit.
const MaxOverwrite = 2 << 20

// RewriteCached accepts an optional exact copy of the committed bytes
// covered by src. The caller owns the mount lock and keeps src stable
// until the call returns. Only previous can be reclaimed during I/O.
func (v *Volume) RewriteCached(number int, offset uint64, src []byte, size, modified uint64, previous []byte) Result {
	return v.rewrite(number, offset, src, size, modified, previous, src)
}

// Keep a separate reference to the mount's buffer. Passing an
// arbitrary src to Device.Write would make stack buffers in ordinary
// Rewrite callers escape to a heap that the kernel does not have.
func (v *Volume) rewrite(number int, offset uint64, src []byte, size, modified uint64, previous, stable []byte) Result {
	if size > maxLength || offset > size || uint64(len(src)) > size-offset {
		return TooLarge
	}
	e, ok := v.Entry(number)
	if !ok {
		return NotFound
	}
	if e.Directory {
		return IsDirectory
	}
	slot := number - 1
	if err := v.writable(slot); err != OK {
		return err
	}
	if len(src) == 0 && size <= e.Size {
		return v.shorten(slot, size, modified)
	}
	if len(src) == 0 {
		offset = size
	}
	end := offset + uint64(len(src))
	if offset >= e.Size {
		if err := v.startRewrite(slot, true, modified); err != OK {
			return err
		}
		err := v.appendZeros(offset - e.Size)
		if err == OK {
			if offset == e.Size && v.BatchIO && len(stable) > MaxSize && len(stable) <= MaxOverwrite {
				err = v.appendBuffer(stable)
			} else {
				err = v.Append(src)
			}
		}
		if err == OK {
			err = v.appendZeros(size - end)
		}
		if err != OK {
			v.Abort()
			return err
		}
		return v.Commit()
	}

	// Only complete blocks need no old bytes at the edges. Check
	// equality byte for byte before omitting a data write.
	full := size == e.Size && offset%BlockSize == 0 && len(src)%BlockSize == 0
	cached := full && len(previous) == len(src)
	if cached && string(previous) == string(src) {
		mode, _ := v.Attributes(number)
		accessed, _, _ := v.Times(number)
		// A legacy record may lack room for the access time. The
		// normal rewrite can move its extents to continuation records.
		if err := v.SetMetadata(number, mode, accessed, modified, modified); err != NoSpace {
			return err
		}
	}

	// Copy on write only the intersecting blocks for a partial overwrite
	// or a write extending through EOF. A fragmented file can exhaust the
	// free continuation slots. A fresh contiguous copy may still fit.
	if (size == e.Size || end == size && size > e.Size) && (offset != 0 || end < e.Size) {
		// A borrowed page can disappear at the first device wait.
		// Compute the complete CRC delta while it is still available.
		edit := replacement{cached: cached}
		if cached {
			edit.diff = v.crc.Difference(0, previous, src)
		}
		if full && v.BatchIO && len(src) > MaxSize && len(src) <= MaxOverwrite {
			edit.batch = stable
		}
		if err := v.startRewrite(slot, false, modified); err != OK {
			return err
		}
		v.begin()
		if err := v.finishDraft(v.replaceBlocks(offset, src, size, edit)); err != Full {
			return err
		}
	}
	return v.rebuild(slot, offset, src, size, modified)
}

func (v *Volume) startRewrite(slot int, appendTo bool, modified uint64) Result {
	old := v.node(slot)
	mode, _ := v.Attributes(slot + 1)
	accessed, _, _ := v.Times(slot + 1)
	if err := v.createSlot(old.parent(), old.name(), slot, appendTo); err != OK {
		return err
	}
	draft := node(v.draft.node[:])
	put32(draft[4:], u32(old[4:])&(removedBit|symlinkBit|socketBit))
	draft.attributes(mode, modified)
	if draft.extended() {
		put64(draft[unixTimes:], accessed)
	}
	return OK
}

func (v *Volume) appendZeros(count uint64) Result {
	for count != 0 {
		w := &v.draft
		n := min(int(count), MaxSize-int(w.base%MaxSize)-w.n)
		b := v.staging[w.n : w.n+n]
		clear(b)
		if err := v.Append(b); err != OK {
			return err
		}
		count -= uint64(n)
	}
	return OK
}

// rebuild handles complete replacements, simultaneous edits and truncation,
// and compaction when an extra extent list will not fit.
func (v *Volume) rebuild(slot int, offset uint64, src []byte, size, modified uint64) Result {
	if err := v.startRewrite(slot, false, modified); err != OK {
		return err
	}
	old := v.node(slot)
	var c cursor
	for pos := uint64(0); pos < size; pos += MaxSize {
		end := min(pos+MaxSize, size)
		b := v.staging[:end-pos]
		from, to := max(offset, pos), min(offset+uint64(len(src)), end)
		if pos < old.size() && (from > pos || to < min(end, old.size())) {
			n := min(end, old.size()) - pos
			if err := v.load(old, &c, pos, v.staging[:round(int(n))]); err != OK {
				v.Abort()
				return err
			}
			clear(b[n:])
		} else {
			clear(b)
		}
		if from < to {
			copy(b[from-pos:to-pos], src[from-offset:to-offset])
		}
		if err := v.Append(b); err != OK {
			v.Abort()
			return err
		}
	}
	return v.Commit()
}
