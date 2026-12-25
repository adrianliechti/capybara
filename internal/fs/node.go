package fs

import (
	"github.com/adrianliechti/capybara/internal/block"
	checksums "github.com/adrianliechti/capybara/internal/checksum"
)

// WFS2 keeps files in blocks of 4 KiB. The first 8 MiB of a disk are its
// home. They have two copies of a superblock, two copies of the table and the
// data of small files. Larger files are in the volume store, see
// Volume.Extend. The blocks from homeBlocks on are the ones there.
//
// A sector of the table has two nodes. A change writes one sector, to the
// older of its two copies, and that is the commit. The rest of what a change
// needs is durable before, in places that no node points to.
//
// There is no list of free blocks on the disk. Mount finds out from the nodes.
const (
	BlockSize    = 4096
	blockSectors = BlockSize / block.SectorSize
	homeBlocks   = 2048
	homeSectors  = homeBlocks * blockSectors
	chunkBlocks  = ChunkSize / BlockSize

	superMagic = 0x32534657 // "WFS2"
	tableMagic = 0x4c425457 // "WTBL"

	tableSectors = 2048 // each copy, at the end of the home
	tableBlocks  = tableSectors / blockSectors
	tableFirst   = homeBlocks - 2*tableBlocks

	// Sectors is the smallest disk, which has no volumes.
	Sectors = homeSectors
	// Memory is what Mount needs for the table.
	Memory = tableSectors * block.SectorSize

	MaxFiles = tableSectors * 2 // with directories
	MaxName  = 48
	// UnixMaxName is the component limit on private application volumes.
	UnixMaxName = 127
	MaxSize     = block.MaxTransfer // of what Read and Write take at once

	nodeHead  = 32 // CRC32, magic, generation, number of the sector
	nodeSize  = (block.SectorSize - nodeHead) / 2
	MaxDepth  = 16      // directories in each other
	maxLength = 1 << 43 // bytes of a file
)

// A node is a file, a directory or more extents of a file.
//
//	0  kind, length of the name, directory (its slot plus one, or zero)
//	8  size in bytes      16 CRC-32 of the contents
//	20 slot with more extents, plus one      24 reserved for a time
//	32 name               80 extents: first block, number of blocks
//
// The size tells how many extents are valid. What follows is left over from a
// change that did not happen. More extents start at 24, up to the end.
type node []byte

const (
	freeNode = 0
	fileNode = 1
	dirNode  = 2
	moreNode = 3

	// Private mounts can read the original WFS2 records. New files on
	// those mounts trade twelve inline extents for longer names and
	// two timestamps. A length with the top bit set was never valid in
	// the original layout, so old readers will reject the new record.
	unixRecord  = 0x80
	unixTimes   = 160
	unixExtents = unixTimes + 16
	unixInline  = (nodeSize - unixExtents) / 8
	nodeExtents = 80
	moreExtents = 24
	inline      = (nodeSize - nodeExtents) / 8
	chained     = (nodeSize - moreExtents) / 8
)

func u16(p []byte) int        { return int(p[0]) | int(p[1])<<8 }
func put16(p []byte, n int)   { p[0], p[1] = byte(n), byte(n>>8) }
func (n node) parent() int    { return u16(n[2:]) }
func (n node) size() uint64   { return u64(n[8:]) }
func (n node) sum() uint32    { return u32(n[16:]) }
func (n node) next() int      { return u16(n[20:]) - 1 }
func (n node) name() []byte   { return n[32 : 32+int(n[1]&^unixRecord)] }
func (n node) blocks() int    { return int((n.size() + BlockSize - 1) / BlockSize) }
func (n node) named() bool    { return n[0] == fileNode || n[0] == dirNode }
func (n node) extended() bool { return n[1]&unixRecord != 0 }
func (n node) inlineCount() int {
	if n.extended() {
		return unixInline
	}
	return inline
}

// extend changes a legacy node in place, keeping all allocated blocks.
// A highly fragmented legacy file needs a rewrite before it can grow its
// metadata. Leave it untouched when its extents would not fit.
func (n node) extend() bool {
	if n.extended() {
		return true
	}
	left := n.blocks()
	for i := 0; left > 0 && i < unixInline; i++ {
		left -= int(u32(n[nodeExtents+i*8+4:]))
	}
	if left > 0 {
		return false
	}
	copy(n[unixExtents:], n[nodeExtents:nodeExtents+unixInline*8])
	clear(n[nodeExtents:unixExtents])
	n[1] |= unixRecord
	put64(n[unixTimes:], u64(n[24:]))
	put64(n[unixTimes+8:], u64(n[24:]))
	return true
}

func (n node) setName(dir int, name []byte) {
	n[1] = n[1]&unixRecord | byte(len(name))
	put16(n[2:], dir)
	end := nodeExtents
	if n.extended() {
		end = unixTimes
	}
	clear(n[32:end])
	copy(n[32:], name)
}

// slots is zero without a disk, when there is no table either.
func (v *Volume) slots() int {
	if !v.Mounted() {
		return 0
	}
	return MaxFiles
}

// nodeSector is where one copy of a sector of the table is.
func nodeSector(place, index int) uint64 {
	return uint64((tableFirst+place*tableBlocks)*blockSectors + index)
}

func (v *Volume) node(slot int) node {
	at := slot/2*block.SectorSize + nodeHead + slot%2*nodeSize
	return v.table[at : at+nodeSize]
}

// A cursor is at one extent of a file.
type cursor struct {
	index int
	first int // block of the file where the extent starts
	more  int // slot with the extent, unless it is in the file's own
}

func (c *cursor) opens(n node) bool {
	i := c.index - n.inlineCount()
	return i >= 0 && i%chained == 0
}

// extent returns the 8-byte record at c and the rest of its node.
// The file length limits how many of those records are in use.
func (v *Volume) extent(n node, c *cursor) []byte {
	i := c.index - n.inlineCount()
	if i < 0 {
		return n[nodeSize+i*8:]
	}
	return v.node(c.more)[moreExtents+i%chained*8:]
}

func (v *Volume) advance(n node, c *cursor, count int) {
	c.first += count
	c.index++
	if c.index == n.inlineCount() {
		c.more = n.next()
	} else if c.opens(n) {
		c.more = v.node(c.more).next()
	}
}

// find returns where a block of a file is, and how many follow from there.
// The file has to have the block.
func (v *Volume) find(n node, c *cursor, b int) (start, count int) {
	if b < c.first {
		*c = cursor{}
	}
	for {
		e := v.extent(n, c)
		start, count = int(u32(e)), int(u32(e[4:]))
		if b-c.first < count {
			return start + b - c.first, count - (b - c.first)
		}
		v.advance(n, c, count)
	}
}

// writeNode commits the sector of a slot. The caller has to flush it before
// the next write to the same sector.
func (v *Volume) writeNode(slot int) Result {
	return v.writeTables(slot/2, slot/2+1)
}

// tablePlace is the older copy of this table sector.
func (v *Volume) tablePlace(index int) int {
	return 1 - int(v.second[index/64]>>uint(index%64)&1)
}

// writeTables writes a run with the same destination copy, once per
// sector even if the draft used both of its slots.
func (v *Volume) writeTables(first, stop int) Result {
	place := v.tablePlace(first)
	for i := first; i < stop; i++ {
		b := v.table[i*block.SectorSize:][:block.SectorSize]
		put32(b[4:], tableMagic)
		put64(b[8:], u64(b[8:])+1)
		put32(b[16:], uint32(i))
		put32(b, v.crc.Update(0, b[4:]))
	}
	if !v.dev.Write(nodeSector(place, first), v.table[first*block.SectorSize:stop*block.SectorSize]) {
		return v.broken()
	}
	for i := first; i < stop; i++ {
		v.second[i/64] ^= 1 << uint(i%64)
	}
	return OK
}

// broken ends all changes. It is not known what the disk has now, and nothing
// may be used again until a mount finds out.
func (v *Volume) broken() Result {
	v.readOnly = true
	return IOError
}

func (v *Volume) flush() Result {
	if !v.dev.Flush() {
		return v.broken()
	}
	return OK
}

// tableState returns the generation of a sector, and false if it is damaged.
// An empty one that was never written is zero.
func (v *Volume) tableState(b []byte, index int) (uint64, bool) {
	if u32(b[4:]) == tableMagic {
		return u64(b[8:]), u32(b[16:]) == uint32(index) && u32(b) == v.crc.Update(0, b[4:])
	}
	return 0, zero(b)
}

func zero(b []byte) bool { return checksums.Zero(b) }

// Keep one seek point per continuation node of the last file read.
// A file revision change makes every point stale at once. Long chains
// beyond this bounded index are still handled by the normal cursor.
type extentIndex struct {
	slot, revision, n int
	next              cursor
	points            [256]struct {
		first uint32
		more  uint16
	}
}

func (v *Volume) seekBlock(n node, slot, block int) cursor {
	x := &v.seek
	if x.slot != slot || x.revision != v.changes {
		x.slot, x.revision, x.n, x.next = slot, v.changes, 0, cursor{}
	}
	// Only index as far as the requested block. This also bounds work
	// for a small read at the front of a very fragmented file.
	for x.next.first <= block && x.n < len(x.points) {
		if x.next.opens(n) {
			p := &x.points[x.n]
			p.first, p.more = uint32(x.next.first), uint16(x.next.more)
			x.n++
		}
		count := int(u32(v.extent(n, &x.next)[4:]))
		v.advance(n, &x.next, count)
	}
	if x.next.first <= block {
		return x.next
	}
	lo, hi := 0, x.n
	for lo < hi {
		mid := (lo + hi) / 2
		if int(x.points[mid].first) <= block {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == 0 {
		return cursor{}
	}
	p := x.points[lo-1]
	return cursor{n.inlineCount() + (lo-1)*chained, int(p.first), int(p.more)}
}
