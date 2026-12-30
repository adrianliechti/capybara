package vm

// Physical memory comes in blocks of 2 MiB. A block backs one large mapping
// or is cut into pages. It is whole again once its last page is released.
const (
	BlockPages = 512
	BlockSize  = BlockPages * Page
)

// Block is the state of 2 MiB. The caller supplies the storage for all of
// them, because their number depends on the machine.
type Block struct {
	used       [BlockPages / 64]uint64 // one bit for each page
	next, prev int32                   // one plus the neighbor's index in a list
	count      uint16                  // used pages
	present    bool
	spare      uint16
}

// Frames hands out the physical memory of the whole machine. It never
// touches that memory, and refuses to release what is not in use.
type Frames struct {
	spares [SpareBlocks]uint64

	base           uint64
	blocks         []Block
	empty, partial int32 // lists of blocks, one plus the first index
	last           int32 // tail of empty, where the read cache borrows memory
	total, free    uint64
}

// Init describes len(blocks) blocks from base on, none of them usable yet.
func (f *Frames) Init(base uint64, blocks []Block) {
	clear(blocks)
	*f = Frames{base: base, blocks: blocks}
}

// Add makes the whole blocks between start and end available.
func (f *Frames) Add(start, end uint64) {
	start = max((start+BlockSize-1)&^(BlockSize-1), f.base)
	end = min(end, f.base+uint64(len(f.blocks))*BlockSize)
	// Lists are last in, first out. Add backwards to begin at the start.
	for at := end &^ (BlockSize - 1); at > start; {
		at -= BlockSize
		if i := int32((at - f.base) / BlockSize); !f.blocks[i].present {
			f.blocks[i].present = true
			f.push(&f.empty, i)
			f.total += BlockPages
			f.free += BlockPages
		}
	}
}

func (f *Frames) Total() uint64 { return f.total * Page }
func (f *Frames) Free() uint64  { return f.free * Page }

func (f *Frames) push(list *int32, i int32) {
	b := &f.blocks[i]
	b.prev, b.next = 0, *list
	if b.next != 0 {
		f.blocks[b.next-1].prev = i + 1
	} else if list == &f.empty {
		f.last = i + 1
	}
	*list = i + 1
}

func (f *Frames) remove(list *int32, i int32) {
	b := &f.blocks[i]
	if b.spare != 0 {
		f.spares[b.spare-1] = 0
		b.spare = 0
	}
	if b.prev != 0 {
		f.blocks[b.prev-1].next = b.next
	} else {
		*list = b.next
	}
	if b.next != 0 {
		f.blocks[b.next-1].prev = b.prev
	} else if list == &f.empty {
		f.last = b.prev
	}
	b.next, b.prev = 0, 0
}

func (f *Frames) address(i int32) uint64 { return f.base + uint64(i)*BlockSize }

// Contains reports whether an address belongs to memory that Frames manages.
func (f *Frames) Contains(addr uint64) bool {
	i := (addr - f.base) / BlockSize
	return addr >= f.base && i < uint64(len(f.blocks)) && f.blocks[i].present
}

// Block returns the address of 2 MiB, or zero.
func (f *Frames) Block() uint64 {
	if f.empty == 0 {
		return 0
	}
	i := f.empty - 1
	f.take(i)
	return f.address(i)
}

func (f *Frames) take(i int32) {
	b := &f.blocks[i]
	f.remove(&f.empty, i)
	for w := range b.used {
		b.used[w] = ^uint64(0)
	}
	b.count = BlockPages
	f.free -= BlockPages
}

// Run returns n adjacent blocks, or zero. It searches all of memory.
func (f *Frames) Run(n int) uint64 {
	found := 0
	for i := range f.blocks {
		if b := &f.blocks[i]; !b.present || b.count != 0 {
			found = 0
			continue
		}
		if found++; found == n {
			first := int32(i - n + 1)
			for j := first; j <= int32(i); j++ {
				f.take(j)
			}
			return f.address(first)
		}
	}
	return 0
}

// Page returns the address of one page, or zero.
func (f *Frames) Page() uint64 {
	addr, _ := f.PageBatch(1)
	return addr
}

// PageBatch starts at the first available page and takes up to limit
// consecutive pages in the same bitmap word. A short run is enough.
// Each page is returned separately with ReleasePage.
func (f *Frames) PageBatch(limit int) (uint64, int) {
	if limit < 1 {
		return 0, 0
	}
	if f.partial == 0 {
		if f.empty == 0 {
			return 0, 0
		}
		i := f.empty - 1
		f.remove(&f.empty, i)
		f.push(&f.partial, i)
	}
	i := f.partial - 1
	b := &f.blocks[i]
	for w := range b.used {
		if b.used[w] == ^uint64(0) {
			continue
		}
		bit := lowestZero(b.used[w])
		n := min(uint(limit), 64-bit)
		if occupied := b.used[w] >> bit; n > 1 && occupied != 0 {
			n = min(n, lowestZero(^occupied))
		}
		b.used[w] |= (uint64(1)<<n - 1) << bit
		b.count += uint16(n)
		if b.count == BlockPages {
			f.remove(&f.partial, i)
		}
		f.free -= uint64(n)
		return f.address(i) + uint64(w*64+int(bit))*Page, int(n)
	}
	return 0, 0
}

// PageRun reserves n consecutive pages in one block. File snapshots must
// be contiguous for the disk driver, but most shared library segments are
// much smaller than a block. Release each page with ReleasePage.
func (f *Frames) PageRun(n int) uint64 {
	if n < 1 || n > BlockPages {
		return 0
	}
	if n == 1 {
		return f.Page()
	}
	if n == BlockPages {
		return f.Block()
	}
	for link := f.partial; link != 0; {
		i := link - 1
		b := &f.blocks[i]
		link = b.next
		if int(b.count)+n > BlockPages {
			continue
		}
		first := 0
		for j := 0; j < BlockPages; j++ {
			if b.used[j/64]&(1<<(uint(j)%64)) != 0 {
				first = j + 1
			} else if j+1-first == n {
				return f.takePages(i, first, n)
			}
		}
	}
	if f.empty == 0 {
		return 0
	}
	i := f.empty - 1
	f.remove(&f.empty, i)
	f.push(&f.partial, i)
	return f.takePages(i, 0, n)
}

func (f *Frames) takePages(i int32, first, n int) uint64 {
	b := &f.blocks[i]
	for j := first; j < first+n; j++ {
		b.used[j/64] |= 1 << (uint(j) % 64)
	}
	b.count += uint16(n)
	if b.count == BlockPages {
		f.remove(&f.partial, i)
	}
	f.free -= uint64(n)
	return f.address(i) + uint64(first)*Page
}

// The kernel links no math/bits.
func lowestZero(w uint64) uint {
	n := uint(0)
	for step := uint(32); step != 0; step /= 2 {
		if low := uint64(1)<<step - 1; w&low == low {
			w >>= step
			n += step
		}
	}
	return n
}

// ReleasePage takes back a page, also one of a block that was split. It
// returns false for an address that is not in use.
func (f *Frames) ReleasePage(addr uint64) bool {
	if !f.Contains(addr) || addr%Page != 0 {
		return false
	}
	i := int32((addr - f.base) / BlockSize)
	b := &f.blocks[i]
	page := (addr - f.base) / Page % BlockPages
	mask := uint64(1) << (page % 64)
	if b.used[page/64]&mask == 0 {
		return false
	}
	b.used[page/64] &^= mask
	if b.count == BlockPages {
		f.push(&f.partial, i)
	}
	if b.count--; b.count == 0 {
		f.remove(&f.partial, i)
		f.push(&f.empty, i)
	}
	f.free++
	return true
}

// ReleaseBlock takes back a whole block.
func (f *Frames) ReleaseBlock(addr uint64) bool {
	if !f.Contains(addr) || addr%BlockSize != 0 {
		return false
	}
	i := int32((addr - f.base) / BlockSize)
	b := &f.blocks[i]
	if b.count != BlockPages {
		return false
	}
	clear(b.used[:])
	b.count = 0
	f.push(&f.empty, i)
	f.free += BlockPages
	return true
}

// Free blocks can temporarily hold discardable data. A slot loses its
// address as soon as an allocation takes any part of that block.
// Bound the index, leaving the data on the free list. Each entry
// describes at most 2 MiB and Block.spare stores one plus the index.
const SpareBlocks = 1024
const _ uint16 = SpareBlocks

func (f *Frames) Spare(slot int) uint64 { return f.spares[slot] }

// Lend leaves the block on the free list. The caller must check Spare
// after any allocation or release of the allocator lock.
func (f *Frames) Lend(slot int) uint64 {
	if f.spares[slot] != 0 {
		return f.spares[slot]
	}
	// Borrow from the opposite end to Block and Page. An unrelated
	// allocation should only evict useful data under pressure.
	for link := f.last; link != 0; {
		i := link - 1
		b := &f.blocks[i]
		if b.spare == 0 {
			f.spares[slot] = f.address(i)
			b.spare = uint16(slot + 1)
			return f.spares[slot]
		}
		link = b.prev
	}
	return 0
}
