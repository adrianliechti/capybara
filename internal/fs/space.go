package fs

import (
	"github.com/adrianliechti/capybara/internal/block"
	checksums "github.com/adrianliechti/capybara/internal/checksum"
)

// span returns the part of the map of used blocks that has one of them.
func (v *Volume) span(b int) ([]uint64, int) {
	if b < homeBlocks {
		return v.home[:], b
	}
	return v.blocks, b - homeBlocks
}

// exists tells whether the disk has these blocks.
func (v *Volume) exists(start, count int) bool {
	if count <= 0 || start < 0 {
		return false
	}
	if start < homeBlocks {
		return start+count <= homeBlocks
	}
	return start+count-homeBlocks <= len(v.blocks)*64
}

// mark changes the state of blocks that exist. It returns false if one of
// them had that state before.
func (v *Volume) mark(start, count int, used bool) bool {
	words, at := v.span(start)
	changed := true
	for count > 0 {
		n := min(count, 64-at%64)
		mask := ^uint64(0) >> uint(64-n) << uint(at%64)
		word := &words[at/64]
		if used {
			changed = changed && *word&mask == 0
			*word |= mask
		} else {
			changed = changed && *word&mask == mask
			*word &^= mask
		}
		at += n
		count -= n
	}
	return changed
}

func (v *Volume) emptyChunk(c int) bool {
	return v.blocks[c*4]|v.blocks[c*4+1]|v.blocks[c*4+2]|v.blocks[c*4+3] == 0
}

func (v *Volume) mapped(c int) bool { return v.handle.chunks[c] != 0 }

// run counts the free blocks from one on, up to a limit and inside its chunk.
func (v *Volume) run(start, limit int) int {
	if start < homeBlocks {
		limit = min(limit, homeBlocks-start)
	} else {
		at := start - homeBlocks
		if at >= len(v.blocks)*64 || !v.mapped(at/chunkBlocks) && v.store.Free() == 0 {
			return 0
		}
		limit = min(limit, chunkBlocks-at%chunkBlocks)
	}
	words, at := v.span(start)
	n := 0
	for n < limit && words[(at+n)/64]>>uint((at+n)%64)&1 == 0 {
		n++
	}
	return n
}

// allocate finds up to a number of blocks in one piece. A file goes on where
// it ends. A large one then gets a chunk of the store for itself, and a small
// one a place between the others. Prefer a longer hole for sequential
// replacement, but only reserve the blocks in the current request.
func (v *Volume) allocate(after, want, prefer int, large bool) (start, count int) {
	outside := len(v.blocks) != 0
	spare := v.reusable()
	if after != 0 && (after >= homeBlocks || !large || !outside) {
		// Continue an extent if that space is already mapped. Starting
		// a new store mapping would otherwise require a full chunk of
		// initialization and an additional durable map update.
		if n := v.run(after, want); n != 0 && (spare == 0 || after < homeBlocks || v.mapped((after-homeBlocks)/chunkBlocks)) {
			return after, n
		}
	}
	if spare != 0 {
		return spare, min(want, chunkBlocks)
	}
	if large && outside {
		if start = v.freshChunk(); start != 0 {
			return start, v.run(start, want)
		}
	}
	if start, count = v.gap(0, homeBlocks, prefer); count >= prefer {
		return start, want
	}
	if outside {
		// Once the request fits, look at most 32 chunks farther.
		left := 32
		for c := range len(v.blocks) / 4 {
			if count >= want {
				if left == 0 {
					return start, want
				}
				left--
			}
			if !v.mapped(c) || v.emptyChunk(c) {
				continue
			}
			first := homeBlocks + c*chunkBlocks
			if at, n := v.gap(first, first+chunkBlocks, prefer); n == prefer {
				return at, want
			} else if n > count {
				start, count = at, n
			}
		}
		if count >= want {
			return start, want
		}
		if at := v.freshChunk(); at != 0 {
			return at, v.run(at, want)
		}
	}
	return start, min(want, count)
}

// gap returns the first free place that is large enough, or the largest.
func (v *Volume) gap(from, to, want int) (start, count int) {
	words, base := v.span(from)
	base = from - base
	for b := from; b < to; {
		if (b-base)%64 == 0 && words[(b-base)/64] == ^uint64(0) {
			b += 64
			continue
		}
		n := v.run(b, want)
		if n > count {
			start, count = b, n
		}
		if count == want {
			break
		}
		b += n + 1
	}
	return start, count
}

// freshChunk returns the first block of a chunk that no file uses, or zero.
func (v *Volume) freshChunk() int {
	n := len(v.blocks) / 4
	for i := range n {
		c := (v.nextChunk + i) % n
		if v.emptyChunk(c) && (v.mapped(c) || v.store.Free() != 0) {
			v.nextChunk = c
			return homeBlocks + c*chunkBlocks
		}
	}
	return 0
}

// Entries are hints. Extending an adjacent extent can take some
// of the blocks, so check the live map before using the whole chunk.
func (v *Volume) available(first int) bool {
	if first == 0 {
		return false
	}
	c := (first - homeBlocks) / chunkBlocks
	return v.mapped(c) && v.emptyChunk(c)
}

func (v *Volume) reusable() int {
	if v.ReuseChunks && len(v.blocks) != 0 {
		for _, first := range v.spare {
			if v.available(first) {
				return first
			}
		}
	}
	return 0
}

// After a successful replacement, retain a mapping within the same
// private files volume. FreeBytes counts it as free space. Extend
// already discards unreachable mappings on remount.
func (v *Volume) retain(c int) bool {
	if !v.mapped(c) {
		return false
	}
	first := homeBlocks + c*chunkBlocks
	slot := -1
	for i, b := range v.spare {
		if b == first {
			return true
		}
		if !v.available(b) {
			slot = i
		}
	}
	if slot < 0 {
		return false
	}
	v.spare[slot] = first
	return true
}

// free gives back blocks, and chunks of the store that have no others.
func (v *Volume) free(start, count int, reuse bool) {
	if !v.exists(start, count) {
		return // in the store, which is not there
	}
	v.mark(start, count, false)
	// A failed publish may still have reached the disk. Do not send
	// another discard if either version could own the mapping.
	if start < homeBlocks || v.readOnly {
		return
	}
	first, last := (start-homeBlocks)/chunkBlocks, (start+count-1-homeBlocks)/chunkBlocks
	for c := first; c <= last; c++ {
		if reuse && v.emptyChunk(c) && v.retain(c) {
			continue
		}
		n := 0
		for c+n <= last && v.emptyChunk(c+n) {
			n++
		}
		if n != 0 {
			// If this fails, the next mount does it.
			v.store.Discard(&v.handle, uint64(c)*ChunkSize, uint64(n)*ChunkSize)
			c += n
		}
	}
}

// drop frees the blocks of a file from one on, and the slots of the extents
// from the one with the number kept on.
func (v *Volume) drop(n node, from, to, kept int) {
	v.dropRange(n, from, to, to, kept, false)
}

// Release only the data in [from, to), even if a retained prefix or
// suffix shares an extent with changed blocks. Walk the entire list to
// release its private continuation slots too.
func (v *Volume) dropRange(n node, from, to, blocks, kept int, reuse bool) {
	entries := n[nodeSize-n.inlineCount()*8:]
	next, index := n.next(), n.inlineCount()
	for first := 0; first < blocks; {
		if len(entries) == 0 {
			m := v.node(next)
			if index >= kept {
				m[0] = freeNode
			}
			entries, next, index = m[moreExtents:], m.next(), index+chained
		}
		count := min(int(u32(entries[4:])), blocks-first)
		if first < to && first+count > from {
			skip, end := max(from-first, 0), min(to-first, count)
			v.free(int(u32(entries))+skip, end-skip, reuse)
		}
		first += count
		entries = entries[8:]
	}
}

// FreeBytes is the space for more files, which volumes may also take.
func (v *Volume) FreeBytes() uint64 {
	var free uint64
	for _, word := range v.home {
		free += checksums.Ones64(^word)
	}
	if len(v.blocks) == 0 {
		return free * BlockSize
	}
	for c := range len(v.blocks) / 4 {
		if !v.mapped(c) {
			continue
		}
		for _, word := range v.blocks[c*4 : c*4+4] {
			free += checksums.Ones64(^word)
		}
	}
	return free*BlockSize + v.store.Free()
}

func (v *Volume) transfer(start int, offset uint64, b []byte, write bool) Result {
	sector := uint64(start)*blockSectors + offset/block.SectorSize
	if start >= homeBlocks {
		if len(v.blocks) == 0 {
			return IOError
		}
		at := (sector - homeSectors) * block.SectorSize
		if !write {
			return v.store.Read(&v.handle, at, b)
		}
		err := v.store.Write(&v.handle, at, b)
		if err != OK && err != NoSpace {
			v.broken()
		}
		return err
	}
	if write {
		if !v.dev.Write(sector, b) {
			return v.broken()
		}
	} else if !v.dev.Read(sector, b) {
		return IOError
	}
	return OK
}
