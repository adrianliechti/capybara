package fs

import "github.com/adrianliechti/capybara/internal/block"

// A draft is a file that is being written. Others see it after Commit.
type draft struct {
	active   bool
	appendTo bool
	outside  bool // some data is in the store
	slot     int
	node     [nodeSize]byte
	old      [nodeSize]byte // what is in the slot

	blocks int    // that have a place
	end    cursor // behind the last extent
	last   cursor // the last extent, if there are blocks
	at     cursor // where the data goes

	kept      int // blocks and extents of the contents that stay
	keptIndex int
	keptCount uint32 // length of the last of these extents

	base uint64 // place of the staging buffer in the file
	n    int    // bytes in it
	sum  uint32
}

// Create starts to write a file, or to add to the end of one. Append and then
// Commit or Abort follow. Meanwhile nothing else can change.
func (v *Volume) Create(path []byte, appendTo bool) Result {
	dir, name, slot, err := v.locate(path)
	if err != OK {
		return err
	}
	if err := v.writable(slot); err != OK {
		return err
	}
	w := &v.draft
	*w = draft{slot: slot}
	n := node(w.node[:])
	switch {
	case slot < 0:
		if w.slot = v.freeSlot(); w.slot < 0 {
			return Full
		}
	case v.node(slot)[0] == dirNode:
		return IsDirectory
	default:
		w.appendTo = appendTo
	}
	copy(w.old[:], v.node(w.slot))
	if w.appendTo {
		copy(n, w.old[:])
		w.blocks, w.sum = n.blocks(), n.sum()
		for w.end.first < w.blocks {
			w.last = w.end
			w.keptCount = u32(v.extent(n, &w.end)[4:])
			v.advance(n, &w.end, int(w.keptCount))
		}
		w.kept, w.keptIndex = w.blocks, w.end.index
		// The last sector is written again, with the same start.
		w.n = int(n.size() % block.SectorSize)
		w.base = n.size() - uint64(w.n)
		if w.n != 0 {
			if err := v.load(n, &w.at, w.base, v.staging[:block.SectorSize]); err != OK {
				return err
			}
		}
	} else {
		n[0] = fileNode
		if v.UnixNames {
			n[1] = unixRecord
		}
		n.setName(dir, name)
	}
	w.active = true
	return OK
}

// Append adds data to the file that Create started.
func (v *Volume) Append(src []byte) Result {
	w := &v.draft
	if !w.active {
		return NotFound
	}
	w.sum = update(w.sum, src)
	for len(src) > 0 {
		size := MaxSize - int(w.base%MaxSize) // so that requests get aligned
		n := copy(v.staging[w.n:size], src)
		w.n += n
		src = src[n:]
		if w.n == size {
			v.begin()
			err := v.writeStaging()
			v.end()
			if err != OK {
				return err
			}
			w.base += uint64(size)
			w.n = 0
		}
	}
	return OK
}

// writeStaging writes the staging buffer.
func (v *Volume) writeStaging() Result {
	w := &v.draft
	n := node(w.node[:])
	size := round(w.n)
	clear(v.staging[w.n:size])
	offset := w.base
	for b := v.staging[:size]; len(b) > 0; {
		inside := int(offset % BlockSize)
		at := int(offset / BlockSize)
		if at == w.blocks {
			if err := v.grow((inside + len(b) + BlockSize - 1) / BlockSize); err != OK {
				return err
			}
		}
		start, count := v.find(n, &w.at, at)
		part := min(len(b), min(count, MaxSize/BlockSize+1)*BlockSize-inside)
		if err := v.transfer(start, uint64(inside), b[:part], true); err != OK {
			return err
		}
		w.outside = w.outside || start >= homeBlocks
		offset += uint64(part)
		b = b[part:]
	}
	return OK
}

// grow gives the draft up to a number of blocks more.
func (v *Volume) grow(want int) Result {
	w := &v.draft
	n := node(w.node[:])
	after := 0
	var last []byte
	if w.blocks != 0 {
		last = v.extent(n, &w.last)
		after = int(u32(last) + u32(last[4:]))
	}
	start, count := v.allocate(after, want, w.blocks+want > MaxSize/BlockSize)
	if count == 0 {
		return NoSpace
	}
	if start == after {
		v.mark(start, count, true)
		put32(last[4:], u32(last[4:])+uint32(count))
		w.blocks += count
		w.end.first += count
		return OK
	}
	if w.end.opens(n) {
		slot := v.freeSlot()
		if slot < 0 {
			return Full
		}
		m := v.node(slot)
		clear(m)
		m[0] = moreNode
		if w.end.index == n.inlineCount() {
			put16(n[20:], slot+1)
		} else {
			put16(v.node(w.last.more)[20:], slot+1)
		}
		w.end.more = slot
	}
	v.mark(start, count, true)
	e := v.extent(n, &w.end)
	put32(e, uint32(start))
	put32(e[4:], uint32(count))
	w.last = w.end
	w.blocks += count
	v.advance(n, &w.end, count)
	return OK
}

// Commit makes the file durable, and then visible.
func (v *Volume) Commit() Result {
	w := &v.draft
	if !w.active {
		return NotFound
	}
	v.begin()
	err := v.publish()
	if err != OK {
		v.discard()
	}
	w.active = false
	v.end()
	return err
}

func (v *Volume) publish() Result {
	w := &v.draft
	n := node(w.node[:])
	if v.readOnly {
		return ReadOnly
	}
	put64(n[8:], w.base+uint64(w.n))
	put32(n[16:], w.sum)
	if w.n != 0 {
		if err := v.writeStaging(); err != OK {
			return err
		}
	}
	if w.outside {
		if err := v.store.Flush(); err != OK {
			return v.broken()
		}
	} else if w.blocks != 0 {
		if err := v.flush(); err != OK {
			return err
		}
	}
	// The old size hides what is new in the slots with more extents. Each
	// write needs its flush, because two of them may be in one sector, and
	// one of its copies has to be good at any time.
	c := cursor{index: n.inlineCount(), more: n.next()}
	for ; c.index < w.end.index; c.index += chained {
		if c.index+chained >= w.keptIndex {
			if err := v.writeNode(c.more); err != OK {
				return err
			}
			if err := v.flush(); err != OK {
				return err
			}
		}
		c.more = v.node(c.more).next()
	}
	copy(v.node(w.slot), n)
	if err := v.commit(w.slot, &w.old); err != OK {
		return err
	}
	if old := node(w.old[:]); !w.appendTo && old[0] == fileNode {
		v.drop(old, 0, old.blocks(), 0)
	}
	return OK
}

// Abort leaves everything as it was before Create.
func (v *Volume) Abort() {
	if v.draft.active {
		v.begin()
		v.discard()
		v.draft.active = false
		v.end()
	}
}

func (v *Volume) discard() {
	w := &v.draft
	n := node(w.node[:])
	v.drop(n, w.kept, w.blocks, w.keptIndex)
	if w.keptIndex > n.inlineCount() {
		// The last extent of the old contents may have become longer.
		var c cursor
		for c.index < w.keptIndex-1 {
			v.advance(n, &c, 0)
		}
		put32(v.extent(n, &c)[4:], w.keptCount)
	}
}
