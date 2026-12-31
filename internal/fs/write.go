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

	blocks int    // blocks described so far, excluding a shared tail
	end    cursor // behind the last extent
	last   cursor // the last extent, if there are blocks
	at     cursor // where the data goes

	kept      int // blocks and extents of the contents that stay
	keptIndex int
	keptCount uint32 // length of the last of these extents

	// A positioned overwrite has a fresh extent list. It retains
	// the old blocks on both sides of [kept, replaceEnd).
	replaceEnd int
	nextFree   int // next slot to try for a continuation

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
	if err = v.createSlot(dir, name, slot, appendTo); err != OK {
		return err
	}
	if v.clock != nil {
		mode := uint64(0644)
		if slot >= 0 {
			mode, _ = v.Attributes(slot + 1)
		}
		node(v.draft.node[:]).attributes(mode, v.clock())
	}
	return OK
}

func (v *Volume) createSlot(dir int, name []byte, slot int, appendTo bool) Result {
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
		w.nextFree = v.nextSlot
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
	w.sum = v.crc.Update(w.sum, src)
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

// appendBuffer adds a stable range larger than one staging buffer at
// EOF. Let Append merge any partial first and last sectors. The middle
// can go straight to the device in bounded, extent-aware transfers.
func (v *Volume) appendBuffer(src []byte) Result {
	w := &v.draft
	if w.n != 0 {
		first := MaxSize - int(w.base%MaxSize) - w.n
		if err := v.Append(src[:first]); err != OK {
			return err
		}
		src = src[first:]
	}
	n := len(src) / block.SectorSize * block.SectorSize
	if n != 0 {
		w.sum = v.crc.Update(w.sum, src[:n])
		v.begin()
		err := v.writeData(src[:n])
		v.end()
		if err != OK {
			return err
		}
		w.base += uint64(n)
	}
	return v.Append(src[n:])
}

// writeStaging writes the staging buffer.
func (v *Volume) writeStaging() Result {
	w := &v.draft
	size := round(w.n)
	clear(v.staging[w.n:size])
	return v.writeData(v.staging[:size])
}

// Write complete sectors at the current draft position. The caller
// keeps the source stable until the last device transfer finishes.
func (v *Volume) writeData(b []byte) Result {
	w := &v.draft
	n := node(w.node[:])
	offset := w.base
	for len(b) > 0 {
		inside := int(offset % BlockSize)
		at := int(offset / BlockSize)
		if at == w.blocks {
			if err := v.grow((inside + len(b) + BlockSize - 1) / BlockSize); err != OK {
				return err
			}
		}
		start, count := v.find(n, &w.at, at)
		part := min(len(b), block.MaxBatch, min(count, block.MaxBatch/BlockSize+1)*BlockSize-inside)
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
	if w.blocks != 0 {
		last := v.extent(n, &w.last)
		after = int(u32(last) + u32(last[4:]))
	}
	// A small replacement inside a large file should fill gaps instead
	// of claiming a new 1 MiB store chunk per write.
	prefer := want
	// When consecutive calls replace adjacent blocks, start in a
	// longer hole so later calls can extend this extent in place.
	prev := &v.lastReplace
	if w.replaceEnd != 0 && w.kept == w.blocks && w.n >= BlockSize && node(w.old[:]).size() >= ChunkSize &&
		prev.revision == v.changes && prev.slot == w.slot && prev.end == w.kept {
		prefer = max(prefer, chunkBlocks)
	}
	// A private file created or replaced in one draft can fit
	// in a gap, saving the initialization and map commit of a
	// fresh 1 MiB chunk. Keep the usual placement for streams
	// that are already extending a previous draft.
	threshold := MaxSize / BlockSize
	if v.ReuseChunks && w.kept == 0 {
		threshold = chunkBlocks
	}
	start, count := v.allocate(after, want, prefer, w.replaceEnd == 0 && w.blocks+want > threshold)
	if count == 0 {
		return NoSpace
	}
	if err := v.addExtent(start, count); err != OK {
		return err
	}
	v.mark(start, count, true)
	return OK
}

// addExtent links either newly reserved or retained blocks into a draft.
// Only grow takes ownership of new data blocks.
func (v *Volume) addExtent(start, count int) Result {
	w := &v.draft
	n := node(w.node[:])
	if w.blocks != 0 {
		last := v.extent(n, &w.last)
		if start == int(u32(last))+int(u32(last[4:])) {
			put32(last[4:], u32(last[4:])+uint32(count))
			w.blocks += count
			w.end.first += count
			return OK
		}
	}
	if w.end.opens(n) {
		slot := v.freeSlotFrom(w.nextFree)
		if slot < 0 && w.nextFree != 0 {
			slot = v.freeSlot()
		}
		if slot < 0 {
			return Full
		}
		w.nextFree = slot + 1
		m := v.node(slot)
		clear(m)
		m[0] = moreNode
		v.linkMore(n, slot)
	}
	e := v.extent(n, &w.end)
	put32(e, uint32(start))
	put32(e[4:], uint32(count))
	w.last = w.end
	w.blocks += count
	v.advance(n, &w.end, count)
	return OK
}

// Link a continuation to the draft's current last record.
func (v *Volume) linkMore(n node, slot int) {
	w := &v.draft
	if w.end.index == n.inlineCount() {
		put16(n[20:], slot+1)
	} else {
		put16(v.node(w.last.more)[20:], slot+1)
	}
	w.end.more = slot
}

// Commit makes the file durable, and then visible.
func (v *Volume) Commit() Result {
	w := &v.draft
	if !w.active {
		return NotFound
	}
	v.begin()
	return v.finishDraft(OK)
}

// Called under the volume guard, also after a failed range edit.
func (v *Volume) finishDraft(err Result) Result {
	w := &v.draft
	if err == OK {
		err = v.publish()
	}
	if err != OK {
		v.discard()
	}
	if w.replaceEnd != 0 && err == OK {
		prev := &v.lastReplace
		prev.slot, prev.end, prev.revision = w.slot, w.replaceEnd, v.changes+1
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
	// All fresh extents and continuation slots stay unreachable until
	// the final sector is published. Flush them alongside the new data.
	if !w.appendTo && w.end.index > n.inlineCount() {
		if err := v.writeFreshNodes(n, w.end.index); err != OK {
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
	if w.appendTo {
		// An append can extend existing nodes. The old size hides the
		// addition, but a repeated sector still needs a flush between
		// copies so one valid version survives an interrupted transfer.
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
	}
	copy(v.node(w.slot), n)
	if err := v.commit(w.slot, &w.old); err != OK {
		return err
	}
	if !w.appendTo && w.end.index > n.inlineCount() {
		// Start the next chain on a sector boundary beyond this one,
		// keeping fresh sectors together on the same table copy. Never
		// skip a full transfer, which marks the end for readTable.
		const firstSlots = 2 * MaxSize / block.SectorSize
		v.nextSlot = ((w.nextFree + 1) &^ 1) % firstSlots
	}
	if old := node(w.old[:]); !w.appendTo && old[0] == fileNode {
		if w.replaceEnd != 0 {
			// Any continuation after w.blocks belongs to both versions.
			v.dropRange(old, w.kept, w.replaceEnd, min(w.blocks, old.blocks()), 0, v.ReuseChunks)
		} else {
			v.drop(old, 0, old.blocks(), 0)
		}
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
	if w.replaceEnd != 0 {
		v.dropRange(n, w.kept, w.replaceEnd, w.blocks, 0, false)
		return
	}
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

// Fresh continuation slots are allocated in increasing order, possibly
// wrapping once at a sector boundary. Batch neighbouring table sectors
// only when their older copies are adjacent.
func (v *Volume) writeFreshNodes(n node, end int) Result {
	slot := n.next()
	first := slot / 2
	stop := first + 1
	for i := n.inlineCount() + chained; i < end; i += chained {
		slot = v.node(slot).next()
		index := slot / 2
		if index == stop-1 {
			continue
		}
		if index != stop || stop-first >= MaxSize/block.SectorSize || v.tablePlace(index) != v.tablePlace(first) {
			if err := v.writeTables(first, stop); err != OK {
				return err
			}
			first = index
		}
		stop = index + 1
	}
	return v.writeTables(first, stop)
}
