package fs

import "github.com/adrianliechti/capybara/internal/block"

// A Store divides the disk behind the filesystem into volumes, which are the
// disks and images of virtual machines. A volume takes space in chunks of
// 1 MiB as it is written. What was never written reads as zeros.
//
// Every volume has a map of its chunks. A clone starts with a copy of the map
// and so shares all chunks. A volume that writes to a shared chunk gets a copy
// of it first.
//
// A chunk enters a map with the write of one sector, after its data is
// durable. A volume comes and goes with a write of the table. The disk has no
// list of free chunks. Mount counts how many maps have each of them.
const (
	ChunkSize    = 1 << 20
	chunkSectors = ChunkSize / block.SectorSize

	tableSector = 8 * chunkSectors // two snapshots of the volume table
	dataSector  = 9 * chunkSectors
	MaxChunks   = 1 << 20 // 1 TiB
	// MaxNativeSize limits the memory for the maps of a private filesystem.
	// Both the host's image builder and the kernel use this limit.
	MaxNativeSize = 256 << 30

	// A map has 4 bytes for each MiB of its volume: one plus the physical
	// chunk, or zero. It takes whole chunks, so 1 MiB for up to 256 GiB.
	mapPlaces    = ChunkSize / 4
	piecePlaces  = block.MaxTransfer / 4
	sectorPlaces = block.SectorSize / 4

	storeMagic    = 0x32534f56 // "VOS2"
	MaxVolumes    = pageRecords
	MaxVolumeName = 32

	// StoreSectors is the smallest disk with a volume store. The shell's
	// files need a map and a chunk.
	StoreSectors = dataSector + 2*chunkSectors
)

// The table is a page, with a CRC, a magic number
// and a generation, then the next unique number. A record is a name length,
// a kind, two reserved bytes, the unique number, the length in bytes as
// uint64, the chunks of the map as four uint32 like those in it, and the name.
type VolumeKind uint8

const (
	DiskVolume  VolumeKind = 0
	ImageVolume VolumeKind = 1 // a program that starts a virtual machine
	FilesVolume VolumeKind = 2 // the shell's large files, see Volume.Extend
)

const filesName = ".files"

type Store struct {
	// This store can live on a different device from the filesystem.
	// Set after Mount if the device accepts transfers up to block.MaxBatch.
	BatchIO bool

	dev      block.Device
	tables   [2]page
	active   int
	chunks   int              // that the disk has
	users    []byte           // two for each chunk, see hold
	buffer   []byte           // for one transfer
	used     [MaxVolumes]int  // chunks with data
	copying  [MaxVolumes]byte // private transfer slots, see Stage
	free     int
	next     int // where to look for a free chunk
	readOnly bool
	changes  [256]change // that the maps on the disk do not have yet
	changed  int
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

// A change gives a place of a volume another chunk. The disk says until the
// next flush that the volume has the old one, which therefore stays in use.
// Nobody writes to it, and no other volume gets it.
type change struct{ volume, place, chunk, old uint32 }

// nearby tells whether two changes are in the same sector of a map.
func (c change) nearby(o change) bool {
	return c.volume == o.volume && c.place/sectorPlaces == o.place/sectorPlaces
}

// Handle is an open volume. Only one can be writable at a time, which the
// caller ensures.
type Handle struct {
	index  int
	id     uint32
	size   uint64
	chunks []uint32 // like the map
}

func (h *Handle) Size() uint64 { return h.size }

// ID is the volume's unique number.
func (h *Handle) ID() uint32 { return h.id }

// Mapped tells whether the disk has data for an offset.
func (s *Store) Mapped(h *Handle, offset uint64) bool { return h.chunks[offset/ChunkSize] != 0 }

// Shared tells whether another volume has the same chunk for an offset, or
// had it until a change that is not durable yet.
func (s *Store) Shared(h *Handle, offset uint64) bool {
	c := h.chunks[offset/ChunkSize]
	return c != 0 && s.count(c) > 1
}

// Settled tells whether a write at an offset changes nothing but the data.
// Such writes, and all reads, may run at the same time.
func (s *Store) Settled(h *Handle, offset uint64) bool {
	c := h.chunks[offset/ChunkSize]
	return c != 0 && c != s.open.chunk && s.count(c) == 1
}

func u64(p []byte) uint64       { return uint64(u32(p)) | uint64(u32(p[4:]))<<32 }
func put64(p []byte, n uint64)  { put32(p, uint32(n)); put32(p[4:], uint32(n>>32)) }
func (r record) id() uint32     { return u32(r[4:]) }
func (r record) length() uint64 { return u64(r[8:]) }
func (r record) title() []byte  { return r[32 : 32+int(r[0])] }

// mapped returns the part of a record with the chunk that has a place's map.
func (r record) mapped(place int) []byte { return r[16+place/mapPlaces*4:][:4] }

// sector is where the map has a place.
func (r record) sector(place int) uint64 {
	return chunkSector(u32(r.mapped(place)), uint64(place)*4)
}

// StoreChunks is the number of chunks that a disk of this size has.
func StoreChunks(sectors uint64) int {
	if sectors < StoreSectors {
		return 0
	}
	return int(min((sectors-dataSector)/chunkSectors, MaxChunks))
}

// StoreMemory is what Mount needs for a number of chunks.
func StoreMemory(chunks int) int { return block.MaxTransfer + 2*chunks }

// Format writes an empty table.
func (s *Store) Format(d block.Device) Result {
	s.dev, s.BatchIO = nil, false
	if StoreChunks(d.Sectors()) == 0 {
		return TooSmall
	}
	if d.ReadOnly() {
		return ReadOnly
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
		for at := 0; at < TableSize(r.length()); at += mapPlaces {
			if u32(r.mapped(at)) == 0 {
				return false
			}
		}
		for j := range i {
			if o := p.entry(j); o[0] != 0 && (o.id() == r.id() || same(o.title(), r.title())) {
				return false
			}
		}
	}
	return true
}

// Mount reads the table and all maps. It keeps the caller's memory, see
// StoreMemory.
func (s *Store) Mount(d block.Device, memory []byte) Result {
	s.dev, s.BatchIO = nil, false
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
	if len(memory) < StoreMemory(n) {
		return TooLarge
	}
	s.buffer, s.users = memory[:block.MaxTransfer], memory[block.MaxTransfer:StoreMemory(n)]
	clear(s.users)
	clear(s.copying[:])
	s.chunks, s.free, s.next = n, n, 0
	s.readOnly, s.changed, s.open.chunk = d.ReadOnly(), 0, 0
	for i := range MaxVolumes {
		r := s.table().entry(i)
		if r[0] == 0 {
			continue
		}
		for at := 0; at < TableSize(r.length()); at += mapPlaces {
			s.hold(u32(r.mapped(at)), mapUser)
		}
		if !s.tally(d, r, i, true) {
			return IOError
		}
	}
	s.dev = d
	return OK
}

func (s *Store) Mounted() bool  { return s.dev != nil }
func (s *Store) ReadOnly() bool { return s.readOnly }

// Free returns the bytes that no volume uses yet.
func (s *Store) Free() uint64  { return uint64(s.free) * ChunkSize }
func (s *Store) Total() uint64 { return uint64(s.chunks) * ChunkSize }

func (s *Store) table() *page { return &s.tables[s.active] }

// mapUser stands for the volume that has a chunk with a map.
const mapUser = MaxVolumes

// count returns how many volumes have a chunk. The disk may be too small for
// what a damaged map says.
func (s *Store) count(c uint32) int {
	if int(c) > s.chunks {
		return 0
	}
	return int(s.users[(c-1)*2])
}

// hold adds a volume to those that have a chunk. Next to their number is the
// XOR of their slots, which for a single one tells who it is.
func (s *Store) hold(c uint32, volume int) {
	if int(c) > s.chunks || s.count(c) == MaxVolumes {
		s.readOnly = true // the map is damaged
		return
	}
	u := s.users[(c-1)*2:]
	if u[0] == 0 {
		s.free--
	}
	u[0]++
	u[1] ^= byte(volume)
}

func (s *Store) release(c uint32, volume int) {
	u := s.users[(c-1)*2:]
	u[0]--
	u[1] ^= byte(volume)
	if u[0] == 0 {
		s.free++
	}
}

// tally reads a volume's map to hold or release all its chunks.
func (s *Store) tally(d block.Device, r record, volume int, hold bool) bool {
	s.used[volume] = 0
	n := TableSize(r.length())
	for at := 0; at < n; at += piecePlaces {
		if !d.Read(r.sector(at), s.buffer) {
			return false
		}
		for i := range min(n-at, piecePlaces) {
			if c := u32(s.buffer[i*4:]); c == 0 {
				continue
			} else if hold {
				s.hold(c, volume)
				s.used[volume]++
			} else {
				s.release(c, volume)
			}
		}
	}
	return true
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
	return r.title(), VolumeKind(r[1]), r.length(), uint64(s.used[i]) * ChunkSize
}

// Common returns how much of what a volume uses others have as well.
func (s *Store) Common(i int) uint64 {
	n := s.used[i]
	for c := uint32(1); int(c) <= s.chunks; c++ {
		if s.count(c) == 1 && int(s.users[(c-1)*2+1]) == i {
			n--
		}
	}
	return uint64(max(n, 0)) * ChunkSize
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

// commitTable makes the table of edit the one that counts, after all that it
// needs is durable.
func (s *Store) commitTable() Result {
	next := 1 - s.active
	p := &s.tables[next]
	s.seal(p, s.table().generation()+1)
	if !s.dev.Flush() || !s.dev.Write(tableSector+uint64(next*pageSectors), p[:]) || !s.dev.Flush() {
		return s.broken()
	}
	s.active = next
	return OK
}

// broken ends all changes until the next mount, see Volume.broken.
func (s *Store) broken() Result {
	s.readOnly = true
	return IOError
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
		if err := s.add([]byte(filesName), FilesVolume, s.Total(), nil, nil); err != OK {
			return err
		}
		return s.openFiles(h, chunks)
	}
	if !s.readOnly {
		if err := s.grow(index, s.Total()); err != OK {
			return err
		}
	}
	return s.Open(h, index, chunks)
}

// Grow enlarges a closed disk volume. The new space reads as zeros and
// costs only the additional map chunks. A smaller size changes nothing.
func (s *Store) Grow(name []byte, size uint64) Result {
	i, err := s.Find(name)
	if err != OK {
		return err
	}
	if VolumeKind(s.table().entry(i)[1]) != DiskVolume {
		return BadName
	}
	return s.grow(i, size)
}

func (s *Store) grow(i int, size uint64) Result {
	if size > MaxChunks*ChunkSize {
		return TooLarge
	}
	if size <= s.table().entry(i).length() {
		return OK
	}
	if err := s.Flush(); err != OK {
		return err
	}
	r := s.edit().entry(i)
	put64(r[8:], size)
	if err := s.reserve(r); err != OK {
		return err
	}
	return s.commitTable()
}

// CanCreate checks the table and map space needed for a batch of empty
// volumes. Like Create, it does not reserve chunks for future data writes.
func (s *Store) CanCreate(count int, size uint64) Result {
	if !s.Mounted() {
		return NoVolume
	}
	if s.readOnly {
		return ReadOnly
	}
	if size == 0 || size > MaxChunks*ChunkSize {
		return TooLarge
	}
	if count < 1 || count > MaxVolumes || uint32(count) > ^uint32(0)-u32(s.table()[16:]) {
		return Full
	}
	if s.free < count*((TableSize(size)+mapPlaces-1)/mapPlaces) {
		return NoSpace
	}
	for i := range MaxVolumes {
		if s.table().entry(i)[0] == 0 && s.copying[i] == 0 {
			count--
			if count == 0 {
				return OK
			}
		}
	}
	return Full
}

// Create adds a volume that reads as zeros.
func (s *Store) Create(name []byte, kind VolumeKind, size uint64) Result {
	if !s.Mounted() {
		return NoVolume
	}
	if kind == FilesVolume {
		return BadName
	}
	return s.add(name, kind, size, nil, nil)
}

// Clone adds a volume with the contents of another, also of one that is open.
// Nobody may write to that one meanwhile. All that was written is durable
// then.
func (s *Store) Clone(source, name []byte) Result {
	i, err := s.Find(source)
	if err != OK {
		return err
	}
	r := s.table().entry(i)
	return s.add(name, VolumeKind(r[1]), r.length(), r, nil)
}

// Stage reserves an unpublished volume for an incoming transfer. The name
// length stays zero on disk, even when another operation commits the table.
// A power loss thus frees the draft and all its chunks on the next mount,
// with no new disk format or cleanup of temporary names.
func (s *Store) Stage(name []byte, kind VolumeKind, size uint64) (int, Result) {
	if !s.Mounted() {
		return -1, NoVolume
	}
	if kind != DiskVolume && kind != ImageVolume {
		return -1, BadName
	}
	i := -1
	err := s.add(name, kind, size, nil, &i)
	return i, err
}

const snapshot = 255 // no name to publish

// Snapshot takes a private copy-on-write clone. The source is quiescent
// for this call, as with Clone. The returned slot is released by AbortCopy.
func (s *Store) Snapshot(name []byte) (int, Result) {
	i, err := s.Find(name)
	if err != OK {
		return -1, err
	}
	r := s.table().entry(i)
	slot := -1
	err = s.add(name, VolumeKind(r[1]), r.length(), r, &slot)
	return slot, err
}

func (s *Store) add(name []byte, kind VolumeKind, size uint64, source record, draft *int) Result {
	if draft == nil || source == nil {
		if _, err := s.Find(name); err == OK {
			return Exists
		}
		for i, n := range s.copying {
			if n != 0 && n != snapshot && same(s.table().entry(i)[32:32+int(n)], name) {
				return Exists
			}
		}
	}
	if !validName(name) || len(name) > MaxVolumeName || kind != FilesVolume && string(name) == filesName {
		return BadName
	}
	if size == 0 || size > MaxChunks*ChunkSize {
		return TooLarge
	}
	if err := s.Flush(); err != OK {
		return err
	}
	for i := range MaxVolumes {
		if s.table().entry(i)[0] != 0 || s.copying[i] != 0 {
			continue
		}
		p := s.edit()
		if u32(p[16:]) == ^uint32(0) {
			return Full
		}
		r := p.entry(i)
		clear(r)
		r[0], r[1] = byte(len(name)), byte(kind)
		put32(r[4:], u32(p[16:]))
		put32(p[16:], u32(p[16:])+1)
		put64(r[8:], size)
		copy(r[32:], name)
		if err := s.reserve(r); err != OK {
			return err
		}
		s.used[i] = 0
		if source != nil && !s.copyMap(r, source, i) {
			return IOError
		}
		if draft != nil {
			s.copying[i], r[0] = r[0], 0
			if source != nil {
				s.copying[i] = snapshot
			}
			*s.table() = *p
			*draft = i
			return OK
		}
		return s.commitTable()
	}
	return Full
}

// Publish makes all bytes and maps durable before exposing a single name.
func (s *Store) Publish(i int) Result {
	if !s.Mounted() || i < 0 || i >= MaxVolumes || s.copying[i] == 0 || s.copying[i] == snapshot {
		return NotFound
	}
	if err := s.Flush(); err != OK {
		return err
	}
	s.edit().entry(i)[0] = s.copying[i]
	if err := s.commitTable(); err != OK {
		return err
	}
	s.copying[i] = 0
	return OK
}

// AbortCopy releases an unpublished import or an export snapshot. A slot
// that has been published already can never be removed by this operation.
func (s *Store) AbortCopy(i int) Result {
	if !s.Mounted() || i < 0 || i >= MaxVolumes || s.copying[i] == 0 {
		return NotFound
	}
	if err := s.Flush(); err != OK {
		return err
	}
	r := s.table().entry(i)
	s.releaseMap(i, r)
	clear(r)
	s.copying[i] = 0
	return OK
}

// reserve gives a volume what is missing of its map, with zeros. What an
// error leaves behind is free again after the next mount.
func (s *Store) reserve(r record) Result {
	n := TableSize(r.length())
	missing := 0
	for at := 0; at < n; at += mapPlaces {
		if u32(r.mapped(at)) == 0 {
			missing++
		}
	}
	if s.free < missing {
		return NoSpace
	}
	for at := 0; at < n; at += mapPlaces {
		if u32(r.mapped(at)) != 0 {
			continue
		}
		c := s.take(mapUser)
		put32(r.mapped(at), c)
		for offset := uint64(0); offset < ChunkSize; offset += block.MaxTransfer {
			if !s.dev.Write(chunkSector(c, offset), s.zeros[:]) {
				return IOError
			}
		}
	}
	return OK
}

// copyMap has a new volume hold the chunks of another one, whose map on the
// disk is complete.
func (s *Store) copyMap(r, source record, volume int) bool {
	if !s.tally(s.dev, source, volume, true) {
		return false
	}
	for at := 0; at < TableSize(r.length()); at += piecePlaces {
		if !s.dev.Read(source.sector(at), s.buffer) || !s.dev.Write(r.sector(at), s.buffer) {
			return false
		}
	}
	return true
}

// Remove deletes a volume that is not open.
func (s *Store) Remove(name []byte) Result {
	i, err := s.Find(name)
	if err != OK {
		return err
	}
	if err := s.Flush(); err != OK {
		return err
	}
	clear(s.edit().entry(i))
	if err := s.commitTable(); err != OK {
		return err
	}
	// The older table still has the volume. If its map cannot be read, the
	// next mount frees the chunks.
	s.releaseMap(i, s.tables[1-s.active].entry(i))
	return OK
}

func (s *Store) releaseMap(i int, r record) {
	s.tally(s.dev, r, i, false)
	for at := 0; at < TableSize(r.length()); at += mapPlaces {
		s.release(u32(r.mapped(at)), mapUser)
	}
}

// TableSize is the memory that Open needs for a volume, in uint32.
func TableSize(size uint64) int { return int((size + ChunkSize - 1) / ChunkSize) }

// Open reads the map of a volume. The handle keeps the memory.
func (s *Store) Open(h *Handle, i int, memory []uint32) Result {
	if !s.Mounted() {
		return NoVolume
	}
	r := s.table().entry(i)
	if r[0] == 0 && s.copying[i] == 0 {
		return NotFound
	}
	n := TableSize(r.length())
	if len(memory) < n {
		return TooLarge
	}
	*h = Handle{index: i, id: r.id(), size: r.length(), chunks: memory[:n]}
	for at := 0; at < n; at += piecePlaces {
		if !s.dev.Read(r.sector(at), s.buffer) {
			return IOError
		}
		for j := range min(n-at, piecePlaces) {
			h.chunks[at+j] = u32(s.buffer[j*4:])
		}
	}
	for _, c := range s.changes[:s.changed] {
		if int(c.volume) == i {
			h.chunks[c.place] = c.chunk
		}
	}
	return OK
}

// Valid checks a transfer of whole sectors.
func (h *Handle) Valid(offset uint64, size int) bool {
	end := (h.size + block.SectorSize - 1) &^ (block.SectorSize - 1)
	return (offset|uint64(size))%block.SectorSize == 0 && offset <= end && uint64(size) <= end-offset
}

// part is the length of the transfer that one request and chunk can do.
func part(offset uint64, size, limit int) int {
	return min(size, limit, int(ChunkSize-offset%ChunkSize))
}

func (s *Store) Read(h *Handle, offset uint64, b []byte) Result {
	if !h.Valid(offset, len(b)) {
		return IOError
	}
	limit := block.MaxTransfer
	if s.BatchIO {
		limit = block.MaxBatch
	}
	for len(b) > 0 {
		n := part(offset, len(b), limit)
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
	limit := block.MaxTransfer
	if s.BatchIO {
		limit = block.MaxBatch
	}
	for len(b) > 0 {
		n := part(offset, len(b), limit)
		c := h.chunks[offset/ChunkSize]
		if c == 0 || s.count(c) != 1 {
			if err := s.Claim(h, offset); err != OK {
				return err
			}
			c = h.chunks[offset/ChunkSize]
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

// Claim gives a volume a chunk of its own for an offset: a copy of a shared
// one, or an empty one, which becomes the open one. Reads of the volume have to
// end before it leaves a shared chunk, which others may change from then on.
func (s *Store) Claim(h *Handle, offset uint64) Result {
	if s.changed == len(s.changes) || s.free == 0 && s.changed != 0 {
		// Make room for a change, and free the chunks that were replaced.
		if err := s.Flush(); err != OK {
			return err
		}
	}
	place := offset / ChunkSize
	old := h.chunks[place]
	switch {
	case s.readOnly:
		return ReadOnly
	case old != 0 && s.count(old) == 1:
		return OK
	case s.free == 0:
		return NoSpace
	case old == 0 && !s.finish():
		return IOError
	}
	c := s.take(h.index)
	if old == 0 {
		s.open.chunk, s.open.end = c, 0
		s.used[h.index]++
	} else if !s.copyChunk(c, old) {
		s.release(c, h.index)
		return IOError
	}
	s.changes[s.changed] = change{uint32(h.index), uint32(place), c, old}
	s.changed++
	h.chunks[place] = c
	return OK
}

// take returns one of the free chunks.
func (s *Store) take(volume int) uint32 {
	for s.count(uint32(s.next)+1) != 0 {
		s.next = (s.next + 1) % s.chunks
	}
	c := uint32(s.next) + 1
	s.hold(c, volume)
	return c
}

func (s *Store) copyChunk(to, from uint32) bool {
	for at := uint64(0); at < ChunkSize; at += block.MaxTransfer {
		if !s.dev.Read(chunkSector(from, at), s.buffer) || !s.dev.Write(chunkSector(to, at), s.buffer) {
			return false
		}
	}
	return true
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
	if offset > h.size || size > h.size-offset {
		return IOError
	}
	return s.drop(h, int((offset+ChunkSize-1)/ChunkSize), int((offset+size)/ChunkSize))
}

// Clear makes the whole volume read as zeros again.
func (s *Store) Clear(h *Handle) Result { return s.drop(h, 0, len(h.chunks)) }

// drop takes chunks out of a volume's map. They are free, unless others have
// them, once the disk does not say any more that they are the volume's.
func (s *Store) drop(h *Handle, first, last int) Result {
	if s.readOnly {
		return ReadOnly
	}
	for first < last && h.chunks[first] == 0 {
		first++
	}
	for first < last && h.chunks[last-1] == 0 {
		last--
	}
	if first >= last {
		return OK
	}
	if s.changed != 0 {
		// After this, the handle has what the map on the disk has.
		if err := s.Flush(); err != OK {
			return err
		}
	}
	r := s.table().entry(h.index)
	for at := first &^ (sectorPlaces - 1); at < last; {
		n := min((last-at+sectorPlaces-1)&^(sectorPlaces-1), piecePlaces-at%piecePlaces)
		b := s.buffer[:n*4]
		clear(b)
		for i := range n {
			if place := at + i; place < first || place >= last && place < len(h.chunks) {
				put32(b[i*4:], h.chunks[place])
			}
		}
		if !s.dev.Write(r.sector(at), b) {
			return s.broken()
		}
		at += n
	}
	if !s.dev.Flush() {
		return s.broken()
	}
	for i, c := range h.chunks[first:last] {
		if c != 0 {
			s.release(c, h.index)
			h.chunks[first+i] = 0
			s.used[h.index]--
		}
	}
	return OK
}

// Flush makes all volumes durable: the data first, then the maps.
func (s *Store) Flush() Result {
	if s.readOnly {
		return ReadOnly
	}
	if !s.finish() {
		return IOError
	}
	if !s.dev.Flush() {
		return s.broken()
	}
	if s.changed == 0 {
		return OK
	}
	changes := s.changes[:s.changed]
	for i, c := range changes {
		done := false
		for _, o := range changes[:i] {
			done = done || o.nearby(c)
		}
		if done {
			continue
		}
		at := s.table().entry(int(c.volume)).sector(int(c.place))
		if !s.dev.Read(at, s.scratch[:]) {
			return IOError
		}
		for _, o := range changes[i:] {
			if o.nearby(c) {
				put32(s.scratch[o.place%sectorPlaces*4:], o.chunk)
			}
		}
		if !s.dev.Write(at, s.scratch[:]) {
			return IOError
		}
	}
	if !s.dev.Flush() {
		return s.broken()
	}
	for _, c := range changes {
		if c.old != 0 {
			s.release(c.old, int(c.volume))
		}
	}
	s.changed = 0
	return OK
}
