package fs

import "github.com/adrianliechti/capybara/internal/block"

// Numbered entries allow an open descriptor to follow a rename. The caller
// keeps an open entry from being removed and its slot reused.
const MaxPath = (MaxName + 1) * (MaxDepth + 1)

const (
	attributesBit = 1 << 31
	symlinkBit    = 1 << 30
	removedBit    = 1 << 29
)

func (v *Volume) validFileName(name []byte) bool {
	if !v.UnixNames {
		return validName(name)
	}
	if len(name) == 0 || len(name) > MaxName || string(name) == "." || string(name) == ".." {
		return false
	}
	for _, b := range name {
		if b == 0 || b == '/' {
			return false
		}
	}
	return true
}

// Symlink commits the type and the target together. WFS2 itself never
// traverses a link. The caller resolves it inside the application's root.
func (v *Volume) Symlink(path, target []byte, modified uint64) Result {
	if len(target) == 0 || len(target) > MaxPath {
		return BadName
	}
	_, _, slot, err := v.locate(path)
	if err != OK {
		return err
	}
	if slot >= 0 {
		return Exists
	}
	if err = v.Create(path, false); err != OK {
		return err
	}
	n := node(v.draft.node[:])
	n.attributes(0777, modified)
	put32(n[4:], u32(n[4:])|symlinkBit)
	if err = v.Append(target); err != OK {
		v.Abort()
		return err
	}
	return v.Commit()
}

func (v *Volume) SymlinkAt(number int) bool {
	return number > 0 && number <= v.slots() && v.node(number - 1)[0] == fileNode && u32(v.node(number - 1)[4:])&symlinkBit != 0
}

// UnlinkOpen keeps the bytes reachable by their slot until the last
// descriptor closes. After a crash the next mount can reclaim the slot.
func (v *Volume) UnlinkOpen(path, hidden []byte) Result {
	return v.rename(path, hidden, true)
}

func (v *Volume) Unlinked(number int) bool {
	return number > 0 && number <= v.slots() && v.node(number - 1)[0] == fileNode && u32(v.node(number - 1)[4:])&removedBit != 0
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
		return 0755, 0
	}
	return 0644, 0
}

func (n node) attributes(mode, modified uint64) {
	put32(n[4:], u32(n[4:])&(symlinkBit|removedBit)|attributesBit|uint32(mode&0777))
	put64(n[24:], modified)
}

func (v *Volume) SetAttributes(number int, mode, modified uint64) Result {
	if _, ok := v.Entry(number); !ok {
		return NotFound
	}
	if err := v.writable(); err != OK {
		return err
	}
	n := v.node(number - 1)
	old := [nodeSize]byte(n)
	v.begin()
	n.attributes(mode, modified)
	err := v.commit(number-1, &old)
	v.end()
	return err
}

// ReadBytes allows a short or unaligned transfer. Only the caller's bytes,
// never sector padding or data from the next file, leave the volume.
func (v *Volume) ReadBytes(number int, offset uint64, dst []byte) (int, Result) {
	e, ok := v.Entry(number)
	if !ok {
		return 0, NotFound
	}
	if e.Directory {
		return 0, IsDirectory
	}
	n := v.node(number - 1)
	var at cursor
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
// range keep their contents, or are zero beyond the old end. Use the same
// draft and one-sector commit as Write, including its fast append path.
func (v *Volume) Rewrite(number int, offset uint64, src []byte, size, modified uint64) Result {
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
	var buf [MaxPath]byte
	path, err := v.Path(number, buf[:])
	if err != OK {
		return err
	}
	mode, _ := v.Attributes(number)
	appendTo := offset == e.Size && size == offset+uint64(len(src))
	if err = v.Create(path, appendTo); err != OK {
		return err
	}
	draft := node(v.draft.node[:])
	put32(draft[4:], u32(v.node(number - 1)[4:])&(removedBit|symlinkBit))
	draft.attributes(mode, modified)
	if appendTo {
		err = v.Append(src)
	} else {
		old := v.node(number - 1)
		var c cursor
		for pos := uint64(0); pos < size; pos += MaxSize {
			end := min(pos+MaxSize, size)
			b := v.data[:end-pos]
			from, to := max(offset, pos), min(offset+uint64(len(src)), end)
			if pos < e.Size && (from > pos || to < min(end, e.Size)) {
				n := min(end, e.Size) - pos
				if err = v.load(old, &c, pos, v.data[:round(int(n))]); err != OK {
					break
				}
				clear(b[n:])
			} else {
				clear(b)
			}
			if from < to {
				copy(b[from-pos:to-pos], src[from-offset:to-offset])
			}
			if err = v.Append(b); err != OK {
				break
			}
		}
	}
	if err != OK {
		v.Abort()
		return err
	}
	return v.Commit()
}
