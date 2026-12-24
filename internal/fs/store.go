package fs

import "github.com/adrianliechti/capybara/internal/block"

// A Store divides the disk behind the filesystem into volumes, which are the
// disks and images of virtual machines. A volume takes space in chunks of
// 1 MiB as it is written. What was never written reads as zeros.
//
// The disk has an owner for each physical chunk: the volume's unique number
// and the chunk's place in it. One atomic sector write assigns a chunk, after
// its data is durable. A number is never used again, so the chunks of a
// deleted volume are free without touching their owners.
const (
	ChunkSize    = 1 << 20
	chunkSectors = ChunkSize / block.SectorSize

	tableSector = 8 * chunkSectors // two snapshots of the volume table
	ownerSector = 9 * chunkSectors // 8 bytes for each chunk, up to 1 TiB
	dataSector  = 17 * chunkSectors
	MaxChunks   = (dataSector - ownerSector) * ownersPerSector

	ownersPerSector = block.SectorSize / 8
	storeMagic      = 0x31534f56 // "VOS1"
	MaxVolumes      = pageRecords
	MaxVolumeName   = 32

	// StoreSectors is the smallest disk with a volume store.
	StoreSectors = dataSector + chunkSectors
)

// The table is a page, with a CRC, a magic number
// and a generation, then the next unique number. A record is a name length,
// a kind, two reserved bytes, the unique number, the length in bytes as
// uint64, 16 reserved bytes and the name.
type VolumeKind uint8

const (
	DiskVolume  VolumeKind = 0
	ImageVolume VolumeKind = 1 // a program that starts a virtual machine
	FilesVolume VolumeKind = 2 // the shell's large files, see Volume.Extend
)

const filesName = ".files"

type Store struct {
	dev      block.Device
	tables   [2]page
	active   int
	owners   []byte // as on the disk
	dirty    [(dataSector - ownerSector + 63) / 64]uint64
	changed  bool // some owner is newer in memory
	free     int
	next     int // where to look for a free chunk
	readOnly bool
	// The chunk that was assigned last. Behind end the disk still has data
	// of an earlier owner, which reads as zeros. Data that arrives in order
	// then goes to the disk only once. Flush fills the rest.
	open struct {
		chunk uint32
		end   int
	}
	zeros   [block.MaxTransfer]byte
	scratch [block.SectorSize]byte
}

// Handle is an open volume. Only one can be writable at a time, which the
// caller ensures.
type Handle struct {
	index  int
	id     uint32
	size   uint64
	chunks []uint32 // one plus the physical chunk, or zero
}

func (h *Handle) Size() uint64 { return h.size }

// ID is the volume's unique number, until Clear.
func (h *Handle) ID() uint32 { return h.id }

// Mapped tells whether the disk has data for an offset.
func (s *Store) Mapped(h *Handle, offset uint64) bool { return h.chunks[offset/ChunkSize] != 0 }

// Settled tells whether a write at an offset changes nothing but the data.
// Such writes, and all reads, may run at the same time.
func (s *Store) Settled(h *Handle, offset uint64) bool {
	c := h.chunks[offset/ChunkSize]
	return c != 0 && c != s.open.chunk
}

func u64(p []byte) uint64       { return uint64(u32(p)) | uint64(u32(p[4:]))<<32 }
func put64(p []byte, n uint64)  { put32(p, uint32(n)); put32(p[4:], uint32(n>>32)) }
func (r record) id() uint32     { return u32(r[4:]) }
func (r record) length() uint64 { return u64(r[8:]) }
func (r record) title() []byte  { return r[32 : 32+int(r[0])] }

// StoreChunks is the number of chunks that a disk of this size has.
func StoreChunks(sectors uint64) int {
	if sectors < StoreSectors {
		return 0
	}
	return int(min((sectors-dataSector)/chunkSectors, MaxChunks))
}

// Format writes an empty table. The unique numbers of an earlier store
// could come back, so it also clears all owners.
func (s *Store) Format(d block.Device) Result {
	s.dev = nil
	n := StoreChunks(d.Sectors())
	if n == 0 {
		return TooSmall
	}
	if d.ReadOnly() {
		return ReadOnly
	}
	for i := 0; i < n; i += block.MaxTransfer / 8 {
		if !d.Write(ownerSector+uint64(i/ownersPerSector), s.zeros[:]) {
			return IOError
		}
	}
	p := &s.tables[0]
	clear(p[:])
	put32(p[16:], 1)
	for i := range 2 {
		s.seal(p, uint64(i))
		if !d.Write(tableSector+uint64(i*pageSectors), p[:]) || !d.Flush() {
			return IOError
		}
	}
	return OK
}

// Blank says whether a disk has room for volumes and nothing in the place of
// their table.
func (s *Store) Blank(d block.Device) bool {
	if s.dev != nil || StoreChunks(d.Sectors()) == 0 {
		return false
	}
	for i := range s.tables {
		if !d.Read(tableSector+uint64(i*pageSectors), s.tables[i][:]) {
			return false
		}
		for _, b := range s.tables[i] {
			if b != 0 {
				return false
			}
		}
	}
	return true
}

func (s *Store) seal(p *page, generation uint64) {
	put32(p[4:], storeMagic)
	put64(p[8:], generation)
	put32(p[:], checksum(p[4:]))
}

func validTable(p *page) bool {
	if u32(p[4:]) != storeMagic || u32(p[:]) != checksum(p[4:]) {
		return false
	}
	for i := range MaxVolumes {
		r := p.entry(i)
		if r[0] == 0 {
			continue
		}
		if r[0] > MaxVolumeName || !validName(r.title()) || r.length() == 0 || r.length() > MaxChunks*ChunkSize ||
			r.id() == 0 || r.id() >= u32(p[16:]) {
			return false
		}
		for j := range i {
			if o := p.entry(j); o[0] != 0 && (o.id() == r.id() || same(o.title(), r.title())) {
				return false
			}
		}
	}
	return true
}

// Mount reads the table and the owners into the caller's memory, which needs
// 8 bytes for each chunk of the disk, rounded up to block.MaxTransfer.
func (s *Store) Mount(d block.Device, memory []byte) Result {
	s.dev = nil
	n := StoreChunks(d.Sectors())
	if n == 0 {
		return TooSmall
	}
	for i := range s.tables {
		if !d.Read(tableSector+uint64(i*pageSectors), s.tables[i][:]) {
			return IOError
		}
	}
	a, b := &s.tables[0], &s.tables[1]
	goodA, goodB := validTable(a), validTable(b)
	if !goodA && !goodB {
		return Corrupt
	}
	s.active = 0
	if !goodA || goodB && int64(b.generation()-a.generation()) > 0 {
		s.active = 1
	}
	size := (n*8 + block.MaxTransfer - 1) &^ (block.MaxTransfer - 1)
	if len(memory) < size {
		return TooLarge
	}
	for at := 0; at < size; at += block.MaxTransfer {
		if !d.Read(ownerSector+uint64(at/block.SectorSize), memory[at:at+block.MaxTransfer]) {
			return IOError
		}
	}
	s.dev, s.readOnly, s.owners = d, d.ReadOnly(), memory[:n*8]
	clear(s.dirty[:])
	s.changed, s.next, s.free, s.open.chunk = false, 0, 0, 0
	for i := range n {
		if o := s.owner(i); o == 0 || s.index(uint32(o>>32)) < 0 {
			// Left over from a deleted volume, or never used.
			put64(s.owners[i*8:], 0)
			s.free++
		}
	}
	return OK
}

func (s *Store) Mounted() bool  { return s.dev != nil }
func (s *Store) ReadOnly() bool { return s.readOnly }

// Free returns the bytes that no volume uses yet.
func (s *Store) Free() uint64  { return uint64(s.free) * ChunkSize }
func (s *Store) Total() uint64 { return uint64(len(s.owners)/8) * ChunkSize }

func (s *Store) table() *page       { return &s.tables[s.active] }
func (s *Store) owner(i int) uint64 { return u64(s.owners[i*8:]) }

func (s *Store) index(id uint32) int {
	for i := range MaxVolumes {
		if r := s.table().entry(i); r[0] != 0 && r.id() == id {
			return i
		}
	}
	return -1
}

func (s *Store) setOwner(i int, owner uint64) {
	if owner == 0 && s.open.chunk == uint32(i)+1 {
		s.open.chunk = 0
	}
	put64(s.owners[i*8:], owner)
	sector := i / ownersPerSector
	s.dirty[sector/64] |= 1 << uint(sector%64)
	s.changed = true
}

// Volume describes a slot of the table. An unused one has no name.
func (s *Store) Volume(i int) (name []byte, kind VolumeKind, size, used uint64) {
	if !s.Mounted() || i < 0 || i >= MaxVolumes {
		return
	}
	r := s.table().entry(i)
	if r[0] == 0 {
		return
	}
	for c := range len(s.owners) / 8 {
		if uint32(s.owner(c)>>32) == r.id() {
			used += ChunkSize
		}
	}
	return r.title(), VolumeKind(r[1]), r.length(), used
}

// Find returns the slot of a volume, but not of the one for files.
func (s *Store) Find(name []byte) (int, Result) {
	if !s.Mounted() {
		return -1, NoVolume
	}
	for i := range MaxVolumes {
		if r := s.table().entry(i); r[0] != 0 && VolumeKind(r[1]) != FilesVolume && same(r.title(), name) {
			return i, OK
		}
	}
	return -1, NotFound
}

func (s *Store) edit() *page {
	next := &s.tables[1-s.active]
	*next = *s.table()
	return next
}

func (s *Store) commitTable() Result {
	next := 1 - s.active
	p := &s.tables[next]
	s.seal(p, s.table().generation()+1)
	if !s.dev.Write(tableSector+uint64(next*pageSectors), p[:]) || !s.dev.Flush() {
		s.readOnly = true // see Volume.commit
		return IOError
	}
	s.active = next
	return OK
}

func takeID(p *page) uint32 {
	id := u32(p[16:])
	put32(p[16:], id+1)
	return id
}

// openFiles opens the volume for files, which is as large as the disk.
func (s *Store) openFiles(h *Handle, chunks []uint32) Result {
	index := -1
	for i := range MaxVolumes {
		if r := s.table().entry(i); r[0] != 0 && VolumeKind(r[1]) == FilesVolume {
			index = i
		}
	}
	if index < 0 {
		if err := s.add([]byte(filesName), FilesVolume, s.Total()); err != OK {
			return err
		}
		return s.openFiles(h, chunks)
	}
	if s.table().entry(index).length() < s.Total() && !s.readOnly {
		put64(s.edit().entry(index)[8:], s.Total())
		if err := s.commitTable(); err != OK {
			return err
		}
	}
	return s.Open(h, index, chunks)
}

// Create adds a volume that reads as zeros.
func (s *Store) Create(name []byte, kind VolumeKind, size uint64) Result {
	if i, err := s.Find(name); err == NoVolume {
		return err
	} else if i >= 0 {
		return Exists
	}
	if string(name) == filesName || kind == FilesVolume {
		return BadName
	}
	return s.add(name, kind, size)
}

func (s *Store) add(name []byte, kind VolumeKind, size uint64) Result {
	if s.readOnly {
		return ReadOnly
	}
	if !validName(name) || len(name) > MaxVolumeName {
		return BadName
	}
	if size == 0 || size > MaxChunks*ChunkSize {
		return TooLarge
	}
	for i := range MaxVolumes {
		if s.table().entry(i)[0] != 0 {
			continue
		}
		p := s.edit()
		if u32(p[16:]) == ^uint32(0) {
			return Full
		}
		r := p.entry(i)
		clear(r)
		r[0], r[1] = byte(len(name)), byte(kind)
		put32(r[4:], takeID(p))
		put64(r[8:], size)
		copy(r[32:], name)
		return s.commitTable()
	}
	return Full
}

// drop frees the chunks of a volume whose number is no longer in the table.
func (s *Store) drop(id uint32) {
	for i := range len(s.owners) / 8 {
		if uint32(s.owner(i)>>32) == id {
			s.setOwner(i, 0)
			s.free++
		}
	}
}

// Remove deletes a volume that is not open.
func (s *Store) Remove(name []byte) Result {
	i, err := s.Find(name)
	if err != OK {
		return err
	}
	if s.readOnly {
		return ReadOnly
	}
	id := s.table().entry(i).id()
	clear(s.edit().entry(i))
	if err := s.commitTable(); err != OK {
		return err
	}
	s.drop(id)
	return OK
}

// TableSize is the memory that Open needs for a volume, in uint32.
func TableSize(size uint64) int { return int((size + ChunkSize - 1) / ChunkSize) }

// Open finds the chunks of a volume. The handle keeps the memory.
func (s *Store) Open(h *Handle, i int, memory []uint32) Result {
	if !s.Mounted() {
		return NoVolume
	}
	r := s.table().entry(i)
	if r[0] == 0 {
		return NotFound
	}
	n := TableSize(r.length())
	if len(memory) < n {
		return TooLarge
	}
	*h = Handle{index: i, id: r.id(), size: r.length(), chunks: memory[:n]}
	clear(h.chunks)
	for c := range len(s.owners) / 8 {
		if o := s.owner(c); uint32(o>>32) == h.id && int(uint32(o)) < n {
			h.chunks[uint32(o)] = uint32(c) + 1
		}
	}
	return OK
}

// Clear makes the whole volume read as zeros again.
func (s *Store) Clear(h *Handle) Result {
	if s.readOnly {
		return ReadOnly
	}
	p := s.edit()
	if u32(p[16:]) == ^uint32(0) {
		return Full
	}
	id := takeID(p)
	put32(p.entry(h.index)[4:], id)
	if err := s.commitTable(); err != OK {
		return err
	}
	s.drop(h.id)
	h.id = id
	clear(h.chunks)
	return OK
}

// Valid checks a transfer of whole sectors.
func (h *Handle) Valid(offset uint64, size int) bool {
	end := (h.size + block.SectorSize - 1) &^ (block.SectorSize - 1)
	return (offset|uint64(size))%block.SectorSize == 0 && offset <= end && uint64(size) <= end-offset
}

// part is the length of the transfer that one request and chunk can do.
func part(offset uint64, size int) int {
	return min(size, block.MaxTransfer, int(ChunkSize-offset%ChunkSize))
}

func (s *Store) Read(h *Handle, offset uint64, b []byte) Result {
	if !h.Valid(offset, len(b)) {
		return IOError
	}
	for len(b) > 0 {
		n := part(offset, len(b))
		c := h.chunks[offset/ChunkSize]
		have := n
		if c == 0 {
			have = 0
		} else if c == s.open.chunk {
			have = min(max(s.open.end-int(offset%ChunkSize), 0), n)
		}
		if have != 0 && !s.dev.Read(chunkSector(c, offset), b[:have]) {
			return IOError
		}
		clear(b[have:n])
		offset += uint64(n)
		b = b[n:]
	}
	return OK
}

func chunkSector(c uint32, offset uint64) uint64 {
	return dataSector + uint64(c-1)*chunkSectors + offset%ChunkSize/block.SectorSize
}

func (s *Store) Write(h *Handle, offset uint64, b []byte) Result {
	if s.readOnly {
		return ReadOnly
	}
	if !h.Valid(offset, len(b)) {
		return IOError
	}
	for len(b) > 0 {
		n := part(offset, len(b))
		c := h.chunks[offset/ChunkSize]
		if c == 0 {
			var err Result
			if c, err = s.assign(h, offset); err != OK {
				return err
			}
		}
		from := int(offset % ChunkSize)
		if c == s.open.chunk && !s.fill(from) || !s.dev.Write(chunkSector(c, offset), b[:n]) {
			return IOError
		}
		if c == s.open.chunk {
			if s.open.end = max(s.open.end, from+n); s.open.end == ChunkSize {
				s.open.chunk = 0
			}
		}
		offset += uint64(n)
		b = b[n:]
	}
	return OK
}

// assign gives a volume a chunk, which becomes the open one.
func (s *Store) assign(h *Handle, offset uint64) (uint32, Result) {
	if s.free == 0 {
		return 0, Full
	}
	if !s.finish() {
		return 0, IOError
	}
	count := len(s.owners) / 8
	for s.owner(s.next) != 0 {
		s.next = (s.next + 1) % count
	}
	c := uint32(s.next) + 1
	s.setOwner(s.next, uint64(h.id)<<32|offset/ChunkSize)
	h.chunks[offset/ChunkSize] = c
	s.free--
	s.open.chunk, s.open.end = c, 0
	return c, OK
}

// fill writes zeros to the open chunk, up to the place of the next data.
func (s *Store) fill(end int) bool {
	for s.open.end < end {
		n := min(block.MaxTransfer, end-s.open.end)
		if !s.dev.Write(chunkSector(s.open.chunk, uint64(s.open.end)), s.zeros[:n]) {
			return false
		}
		s.open.end += n
	}
	return true
}

// finish fills the rest of the open chunk.
func (s *Store) finish() bool {
	if s.open.chunk != 0 && !s.fill(ChunkSize) {
		return false
	}
	s.open.chunk = 0
	return true
}

// Discard frees the whole chunks in a range.
func (s *Store) Discard(h *Handle, offset, size uint64) Result {
	if s.readOnly {
		return ReadOnly
	}
	if offset > h.size || size > h.size-offset {
		return IOError
	}
	freed := false
	for i := (offset + ChunkSize - 1) / ChunkSize; (i+1)*ChunkSize <= offset+size; i++ {
		if c := h.chunks[i]; c != 0 {
			s.setOwner(int(c-1), 0)
			h.chunks[i] = 0
			s.free++
			freed = true
		}
	}
	if freed {
		// Another volume may get the chunk next. The disk must not say any
		// more that it is this one's.
		return s.Flush()
	}
	return OK
}

// Flush makes all volumes durable: the data first, then the owners.
func (s *Store) Flush() Result {
	if s.readOnly {
		return ReadOnly
	}
	if !s.finish() || !s.dev.Flush() {
		return IOError
	}
	if !s.changed {
		return OK
	}
	for i := range s.dirty {
		for bit := uint(0); s.dirty[i] != 0; bit++ {
			if s.dirty[i]&(1<<bit) == 0 {
				continue
			}
			sector := i*64 + int(bit)
			at := sector * block.SectorSize
			clear(s.scratch[:])
			copy(s.scratch[:], s.owners[at:])
			if !s.dev.Write(ownerSector+uint64(sector), s.scratch[:]) {
				return IOError
			}
			s.dirty[i] &^= 1 << bit
		}
	}
	if !s.dev.Flush() {
		s.readOnly = true
		return IOError
	}
	s.changed = false
	return OK
}
