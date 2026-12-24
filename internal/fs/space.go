package fs

import "github.com/adrianliechti/capybara/internal/block"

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
// one a place between the others.
func (v *Volume) allocate(after, want int, large bool) (start, count int) {
	outside := len(v.blocks) != 0
	if after != 0 && (after >= homeBlocks || !large || !outside) {
		if n := v.run(after, want); n != 0 {
			return after, n
		}
	}
	if large && outside {
		if start = v.freshChunk(); start != 0 {
			return start, v.run(start, want)
		}
	}
	if start, count = v.gap(0, homeBlocks, want); count == want {
		return start, count
	}
	if outside {
		for c := range len(v.blocks) / 4 {
			if !v.mapped(c) || v.emptyChunk(c) {
				continue
			}
			first := homeBlocks + c*chunkBlocks
			if at, n := v.gap(first, first+chunkBlocks, want); n == want {
				return at, n
			} else if n > count {
				start, count = at, n
			}
		}
		if at := v.freshChunk(); at != 0 {
			return at, v.run(at, want)
		}
	}
	return start, count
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

// free gives back blocks, and chunks of the store that have no others.
func (v *Volume) free(start, count int) {
	if !v.exists(start, count) {
		return // in the store, which is not there
	}
	v.mark(start, count, false)
	if start < homeBlocks {
		return
	}
	first, last := (start-homeBlocks)/chunkBlocks, (start+count-1-homeBlocks)/chunkBlocks
	for c := first; c <= last; c++ {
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
	var c cursor
	for c.first < to {
		e := v.extent(n, &c)
		if c.opens() && c.index >= kept {
			v.node(c.more)[0] = freeNode
		}
		start, count := int(u32(e)), min(int(u32(e[4:])), to-c.first)
		if skip := max(from-c.first, 0); skip < count {
			v.free(start+skip, count-skip)
		}
		v.advance(n, &c, count)
	}
}

// FreeBytes is the space for more files, which volumes may also take.
func (v *Volume) FreeBytes() uint64 {
	free := 0
	for b := range homeBlocks {
		if v.home[b/64]>>uint(b%64)&1 == 0 {
			free++
		}
	}
	if len(v.blocks) == 0 {
		return uint64(free) * BlockSize
	}
	for c := range len(v.blocks) / 4 {
		if !v.mapped(c) {
			continue
		}
		for _, word := range v.blocks[c*4 : c*4+4] {
			for ; word != ^uint64(0); word |= word + 1 {
				free++
			}
		}
	}
	return uint64(free)*BlockSize + v.store.Free()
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
		if err == Full {
			err = NoSpace
		} else if err != OK {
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
