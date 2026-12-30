package fs

// keepRange appends already-owned blocks from the old file.
// No live record or data block is modified.
func (v *Volume) keepRange(old node, c *cursor, end int) Result {
	w := &v.draft
	n := node(w.node[:])
	for w.blocks < end {
		// The first record may be split, merge with the preceding
		// extent, or need a new continuation slot.
		start, count := v.find(old, c, w.blocks)
		// Once past the edit, matching node boundaries allow the rest
		// of the chain to stay in place. Leave w.blocks and w.end at
		// the boundary: neither version may free the shared records.
		if w.blocks >= w.replaceEnd && c.first == w.blocks && c.opens(old) && w.end.opens(n) {
			v.linkMore(n, c.more)
			return OK
		}
		if err := v.addExtent(start, min(count, end-w.blocks)); err != OK {
			return err
		}
		if w.blocks == end {
			break
		}
		v.advance(old, c, w.blocks-c.first)
		if w.end.opens(n) {
			continue
		}

		// Copy whole interior records in one go. Stop at either node
		// boundary, or before a final record that needs to be split.
		src, dst := v.extent(old, c), v.extent(n, &w.end)
		limit := min(len(src), len(dst))
		used, first := 0, w.blocks
		for used < limit && w.blocks < end {
			length := int(u32(src[used+4:]))
			if length > end-w.blocks {
				break
			}
			w.last = cursor{w.end.index + used/8, w.blocks, w.end.more}
			w.blocks += length
			used += 8
		}
		if used != 0 {
			copy(dst, src[:used])
			w.end = w.last
			v.advance(n, &w.end, w.blocks-w.last.first)
			c.index += used/8 - 1
			v.advance(old, c, w.blocks-first)
		}
	}
	return OK
}

// Either optimization can apply independently. Even on a cache miss,
// a complete aligned range may need only one data write.
type replacement struct {
	batch  []byte // stable source for a single logical transfer
	cached bool   // diff covers the entire overwrite
	diff   uint32
}

// replaceBlocks uses fresh blocks for every touched page, including both
// partial edges. The old version stays readable until the root sector
// commits. On error discard releases only the new blocks.
func (v *Volume) replaceBlocks(offset uint64, data []byte, size uint64, edit replacement) Result {
	w := &v.draft
	old := node(w.old[:])
	end := offset + uint64(len(data))
	w.kept = int(offset / BlockSize)
	w.replaceEnd = int((end + BlockSize - 1) / BlockSize)
	var at cursor
	if err := v.keepRange(old, &at, w.kept); err != OK {
		return err
	}
	w.at = w.last
	limit := min(size, uint64(w.replaceEnd)*BlockSize)
	for pos := uint64(w.kept) * BlockSize; pos < limit; pos += MaxSize {
		stop := min(pos+MaxSize, limit)
		from, to := max(pos, offset), min(end, stop)
		if !edit.cached && pos < old.size() {
			before := min(stop, old.size())
			if err := v.load(old, &at, pos, v.staging[:round(int(before-pos))]); err != OK {
				return err
			}
			both := min(to, before)
			edit.diff = v.crc.Difference(edit.diff, v.staging[from-pos:both-pos], data[from-offset:both-offset])
		}
		if edit.batch == nil {
			copy(v.staging[from-pos:to-pos], data[from-offset:to-offset])
			w.base, w.n = pos, int(stop-pos)
			if err := v.writeStaging(); err != OK {
				return err
			}
		}
	}
	if edit.batch != nil {
		// We now have the checksum delta even on a cache miss.
		// Submit complete blocks from the mount's stable buffer.
		w.base, w.n = offset, len(edit.batch)
		if err := v.writeData(edit.batch); err != OK {
			return err
		}
	}
	w.base, w.n = size, 0
	w.sum = old.sum() ^ v.crc.Advance(edit.diff, old.size()-min(end, old.size()))
	if end > old.size() {
		w.sum = v.crc.Update(w.sum, data[old.size()-offset:])
	}
	return v.keepRange(old, &at, old.blocks())
}

// A shorter size hides the old tail. Flush the new size and checksum
// together before reclaiming any blocks or continuation entries. Mount
// also clips the final extent to the published size.
func (v *Volume) shorten(slot int, size, modified uint64) Result {
	n := v.node(slot)
	old := [nodeSize]byte(n)
	sum := n.sum()
	if size < n.size() {
		var at cursor
		sum = 0
		for off := uint64(0); off < size; off += MaxSize {
			length := int(min(size-off, MaxSize))
			if err := v.load(n, &at, off, v.staging[:round(length)]); err != OK {
				return err
			}
			sum = v.crc.Update(sum, v.staging[:length])
		}
	}
	mode, _ := v.Attributes(slot + 1)
	accessed, _, _ := v.Times(slot + 1)
	v.begin()
	n.attributes(mode, modified)
	if n.extended() {
		put64(n[unixTimes:], accessed)
	}
	put64(n[8:], size)
	put32(n[16:], sum)
	err := v.commit(slot, &old)
	if err == OK && n.blocks() < node(old[:]).blocks() {
		var c, last cursor
		for c.first < n.blocks() {
			last = c
			v.advance(n, &c, int(u32(v.extent(n, &c)[4:])))
		}
		v.drop(old[:], n.blocks(), node(old[:]).blocks(), c.index)
		if c.first > n.blocks() {
			put32(v.extent(n, &last)[4:], uint32(n.blocks()-last.first))
		}
	}
	v.end()
	return err
}
