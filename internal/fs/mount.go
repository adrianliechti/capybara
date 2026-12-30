package fs

import (
	"github.com/adrianliechti/capybara/internal/block"
	checksums "github.com/adrianliechti/capybara/internal/checksum"
)

// ExtendWords is the number of uint64 that Extend needs for each chunk.
const ExtendWords = chunkBlocks / 64

// Format initializes a new image on the host.
func Format(d block.Device) Result { return new(Volume).Format(d) }

// Format initializes a device, using the volume's own scratch space. Mount
// the device before using it.
func (v *Volume) Format(d block.Device) Result {
	v.dev, v.BatchIO, v.ReuseChunks = nil, false, false
	if d.Sectors() < Sectors {
		return TooSmall
	}
	if d.ReadOnly() {
		return ReadOnly
	}
	// First the superblocks go, and they come back when the table is empty.
	clear(v.staging[:])
	if !d.Write(0, v.staging[:2*BlockSize]) || !d.Flush() {
		return IOError
	}
	for at := 0; at < 2*tableSectors; at += MaxSize / block.SectorSize {
		if !d.Write(nodeSector(0, at), v.staging[:]) {
			return IOError
		}
	}
	if !d.Flush() || !v.writeSuper(d, 0) || !v.writeSuper(d, 1) {
		return IOError
	}
	return OK
}

// The first two blocks of the disk each start with a superblock, which tells
// that this is WFS2. It has a CRC-32, a magic number and the mark Beside.
func (v *Volume) writeSuper(d block.Device, place int) bool {
	b := v.data[:block.SectorSize]
	clear(b)
	put32(b[4:], superMagic)
	if v.Beside {
		b[8] = 1
	}
	copy(b[16:52], v.UUID[:])
	copy(b[52:84], v.label[:])
	put32(b, checksum(b[4:]))
	return d.Write(uint64(place*blockSectors), b) && d.Flush()
}

func validSuper(b []byte) bool {
	return u32(b[4:]) == superMagic && u32(b) == checksum(b[4:block.SectorSize])
}

// Found tells whether a device has a volume. It uses the scratch space of one
// that is not mounted yet.
func (v *Volume) Found(d block.Device) bool {
	if v.dev != nil || d.Sectors() < Sectors || !d.Read(0, v.staging[:2*BlockSize]) || !Signed(v.staging[:]) {
		return false
	}
	v.readMark()
	return true
}

// readMark takes the mark from a good superblock of the two.
func (v *Volume) readMark() {
	b := v.staging[:]
	if !validSuper(b) {
		b = b[BlockSize:]
	}
	v.Beside = b[8]&1 != 0
	copy(v.UUID[:], b[16:52])
	if !v.UUID.Valid() {
		v.UUID = UUID{}
	}
	copy(v.label[:], b[52:84])
	if !ValidLabel(v.Label()) {
		clear(v.label[:])
	}
}

// Signed tells the same about the first two blocks of a device.
func Signed(b []byte) bool { return validSuper(b) || validSuper(b[BlockSize:]) }

// Mount reads the table into the caller's memory. Files in the store are only
// there after Extend.
func (v *Volume) Mount(d block.Device, memory []byte) Result {
	v.ids = nil
	v.clock, v.mountedAt = nil, 0
	v.dev, v.BatchIO, v.ReuseChunks = nil, false, false
	v.readOnly, v.damaged = d.ReadOnly(), false
	v.store, v.blocks, v.nextChunk = nil, nil, 0
	v.draft.active, v.pinned, v.nextSlot = false, nil, 0
	v.changes++
	if d.Sectors() < Sectors {
		return TooSmall
	}
	if len(memory) < Memory {
		return TooLarge
	}
	v.crc.Init(checksums.IEEE)
	v.table = memory[:Memory]
	clear(v.table)
	clear(v.second[:])
	clear(v.home[:])
	if !d.Read(0, v.staging[:2*BlockSize]) {
		return IOError
	}
	first, second := validSuper(v.staging[:]), validSuper(v.staging[BlockSize:])
	if !first && !second {
		return Corrupt
	}
	mismatch := !same(v.staging[16:84], v.staging[BlockSize+16:BlockSize+84])
	v.readMark()
	if !v.readTable(d) {
		return IOError
	}
	v.mark(0, 2, true)
	v.mark(tableFirst, 2*tableBlocks, true)
	v.dev = d
	v.check()
	if !v.readOnly && (first != second || mismatch) {
		place := 0
		if first {
			place = 1
		}
		if !v.writeSuper(d, place) {
			v.broken()
		}
	}
	return OK
}

// readTable takes the newer copy of each sector. Allocation never skips
// a full transfer of free slots, and a sector that was written never
// becomes zero again. Stop after an unused transfer.
func (v *Volume) readTable(d block.Device) bool {
	const step = MaxSize / block.SectorSize
	for at := 0; at < tableSectors; at += step {
		first, second := v.table[at*block.SectorSize:][:MaxSize], v.staging[:]
		if !d.Read(nodeSector(0, at), first) || !d.Read(nodeSector(1, at), second) {
			return false
		}
		if zero(first) && zero(second) {
			break
		}
		for i := 0; i < MaxSize; i += block.SectorSize {
			a, b := first[i:][:block.SectorSize], second[i:][:block.SectorSize]
			index := at + i/block.SectorSize
			newA, goodA := v.tableState(a, index)
			newB, goodB := v.tableState(b, index)
			if goodB && (!goodA || newB > newA) {
				copy(a, b)
				v.second[index/64] |= 1 << uint(index%64)
			} else if !goodA {
				clear(a)
				v.damage()
			}
		}
	}
	return true
}

// Unmount lets go of a device, which may be gone already. A file that is being
// written is lost.
func (v *Volume) Unmount() {
	v.ids = nil
	v.clock, v.mountedAt = nil, 0
	v.dev, v.store, v.blocks, v.table = nil, nil, nil, nil
	v.BatchIO = false
	v.draft.active, v.pinned, v.nextSlot = false, nil, 0
	v.changes++
}

// Unmount lets go of a device. The caller has closed all volumes.
func (s *Store) Unmount() { s.dev, s.BatchIO = nil, false }

func (v *Volume) damage() { v.damaged, v.readOnly = true, true }

// check drops nodes that make no sense, which only a damaged disk has, and
// marks the blocks of the files.
func (v *Volume) check() {
	for again := true; again; {
		again = false
		for i := range v.slots() {
			n := v.node(i)
			switch n[0] {
			case freeNode, moreNode:
				continue
			case fileNode, dirNode:
				if (n[1] <= MaxName || n.extended()) && v.validFileName(n.name()) && n.size() <= maxLength && v.depth(n.parent()) <= MaxDepth-int(n[0]-fileNode) {
					continue
				}
			}
			n[0], again = freeNode, true
			v.damage()
		}
	}
	var reached [MaxFiles / 64]uint64
	v.claimAll(&reached, false)
	for i := range v.slots() {
		// These are left over from a change that did not happen.
		if n := v.node(i); n[0] == moreNode && reached[i/64]>>uint(i%64)&1 == 0 {
			n[0] = freeNode
		}
	}
}

func (v *Volume) claimAll(reached *[MaxFiles / 64]uint64, outside bool) {
	for i := range v.slots() {
		if n := v.node(i); n[0] == fileNode && !v.claim(n, reached, outside) {
			n[0] = freeNode
			v.damage()
		}
	}
}

// claim marks the blocks of a file, either at home or in the store. It
// returns false if they are not there or belong to another.
func (v *Volume) claim(n node, reached *[MaxFiles / 64]uint64, outside bool) bool {
	total := n.blocks()
	for c := (cursor{}); c.first < total; {
		if c.opens(n) {
			if c.more < 0 || c.more >= v.slots() || v.node(c.more)[0] != moreNode {
				return false
			}
			word, bit := &reached[c.more/64], uint64(1)<<uint(c.more%64)
			if *word&bit != 0 {
				return false
			}
			*word |= bit
		}
		e := v.extent(n, &c)
		start, count := int(u32(e)), min(int(u32(e[4:])), total-c.first)
		if count == 0 {
			return false
		}
		put32(e[4:], uint32(count)) // see node
		if start >= homeBlocks == outside {
			if !v.exists(start, count) || !v.mark(start, count, true) {
				return false
			}
		} else if !outside && start+count > homeBlocks+StoreChunks(v.dev.Sectors())*chunkBlocks {
			return false
		}
		v.advance(n, &c, count)
	}
	return true
}

// Extend adds the space of a mounted store, for larger files. It needs a
// uint32 and ExtendWords for each chunk of the disk. The caller has the store
// for itself.
func (v *Volume) Extend(s *Store, used []uint64, chunks []uint32) Result {
	if !v.Mounted() || !s.Mounted() {
		return NoVolume
	}
	if v.draft.active || v.pinned != nil {
		return Busy
	}
	if err := s.openFiles(&v.handle, chunks); err != OK {
		return err
	}
	n := len(v.handle.chunks) * ExtendWords
	if len(used) < n {
		return TooLarge
	}
	v.store, v.blocks = s, used[:n]
	clear(v.blocks)
	clear(v.spare[:])
	var reached [MaxFiles / 64]uint64
	v.claimAll(&reached, true)
	if v.readOnly {
		return OK
	}
	// These are from a file that was not finished.
	for c := 0; c < len(v.handle.chunks); c++ {
		first := c
		for c < len(v.handle.chunks) && v.mapped(c) && v.emptyChunk(c) {
			c++
		}
		if c != first {
			s.Discard(&v.handle, uint64(first)*ChunkSize, uint64(c-first)*ChunkSize)
		}
	}
	return OK
}
