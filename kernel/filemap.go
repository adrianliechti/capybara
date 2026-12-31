//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

// Private file mappings hold an immutable source. Shared anonymous
// mappings refer to a sparse object instead. Splitting a mapping keeps
// its original base, so all fragments index the same backing.
type fileMapping struct {
	start, end, base uint64
	data             []byte
	image            *guestImage
	shared           *sharedMemory
	readOnly         bool // a sealed file, whatever mprotect asks for
}

// A dynamic linker can install several separate mappings per library.
// Leave room for an interpreter with many extension modules.
const maxFileMappings = 256

type fileMappings struct {
	maps  [maxFileMappings]fileMapping
	count int
}

// Loaders reserve a library's entire virtual span before replacing parts
// with fixed mappings. The last partial page is zero-filled. A whole page
// beyond the snapshot must fault until the loader replaces it.
func (f *fileMapping) pastEOF(va uint64) bool {
	if f == nil {
		return false
	}
	size := uint64(len(f.data))
	if f.shared != nil {
		if !f.shared.file {
			return false
		}
		size = f.shared.size
	}
	return (va&^pageMask)-f.base >= size
}

// sealed reports a mapping in the range that must never become writable.
func (m *fileMappings) sealed(start, end uint64) bool {
	for i := range m.maps[:m.count] {
		if f := &m.maps[i]; f.readOnly && f.start < end && start < f.end {
			return true
		}
	}
	return false
}

func (m *fileMappings) mapping(va uint64) *fileMapping {
	for i := 0; i < m.count; i++ {
		f := &m.maps[i]
		if va >= f.start && va < f.end {
			return f
		}
	}
	return nil
}

func (f *fileMapping) retain() {
	if f.image != nil {
		f.image.users++
	}
	if f.shared != nil {
		f.shared.users++
	}
}

func (m *fileMappings) overlap(start, end uint64) bool {
	for _, f := range m.maps[:m.count] {
		if f.start < end && start < f.end {
			return true
		}
	}
	return false
}

func (m *fileMappings) inherit(from *fileMappings) {
	*m = *from
	for i := range m.maps[:m.count] {
		m.maps[i].retain()
	}
}

func (m *fileMappings) canRemove(start, end uint64) bool {
	if m.count < len(m.maps) {
		return true
	}
	for _, f := range m.maps[:m.count] {
		if f.start < start && end < f.end {
			return false
		}
	}
	return true
}

// Forget only an unmapped range. A hole in the middle splits a mapping
// into two references to the same source. madvise keeps the source.
func (m *fileMappings) forget(start, end uint64) {
	for i := m.count - 1; i >= 0; i-- {
		f := &m.maps[i]
		if end <= f.start || f.end <= start {
			continue
		}
		switch {
		case start <= f.start && f.end <= end:
			if f.image != nil {
				f.image.release()
			}
			if f.shared != nil {
				f.shared.release()
			}
			m.count--
			m.maps[i] = m.maps[m.count]
			m.maps[m.count] = fileMapping{}
		case start <= f.start:
			f.start = end
		case end >= f.end:
			f.end = start
		default:
			f.retain()
			m.maps[m.count] = *f
			m.maps[m.count].start = end
			m.count++
			f.end = start
		}
	}
}

// A dynamic linker often maps a whole file before remapping individual
// segments. Reuse an immutable snapshot within the same process family
// while the mount is unchanged. Old mappings survive a write or unlink.
type fileSnapshot struct {
	guestImage
	number, revision int
	offset           uint64
}

// Several children can exec at once. Leave room for all their mappings,
// both pairs of program and interpreter during exec, and open /proc/self/exe
// descriptions that keep an earlier image alive.
const (
	maxSnapshots     = maxProcesses*(maxFileMappings+4) + volumeBase
	snapshotsPerPage = 48
)

var _ [pageSize - snapshotsPerPage*unsafe.Sizeof(fileSnapshot{})]byte

type fileSnapshots struct {
	pages [(maxSnapshots + snapshotsPerPage - 1) / snapshotsPerPage]*[snapshotsPerPage]fileSnapshot
	used  int // only search the prefix that has ever been occupied
}

func (s *fileSnapshots) slot(i int) *fileSnapshot {
	return &s.pages[i/snapshotsPerPage][i%snapshotsPerPage]
}

func (s *fileSnapshots) close(a *application) {
	for _, page := range s.pages {
		if page == nil {
			break
		}
		a.dropTablePage(unsafe.Pointer(page))
	}
}

// The caller holds the mount lock through the lookup and the read.
func (p *process) snapshot(id int, offset, size uint64) (*guestImage, []byte, uint64) {
	d := p.app.disk
	revision := d.Revision()
	s := &p.app.sources
	var free *fileSnapshot
	for i := range s.used {
		old := s.slot(i)
		if old.users == 0 {
			free = old
			continue
		}
		if old.number != id || old.revision != revision || offset < old.offset {
			continue
		}
		if at := offset - old.offset; at < old.size && size <= old.size-at {
			old.users++
			return &old.guestImage, physicalMemory(old.addr+at, size), 0
		}
	}
	free, data, err := p.newSnapshot(free, size)
	if err != 0 {
		return nil, nil, err
	}
	free.number, free.revision, free.offset = id, revision, offset
	img := &free.guestImage
	n, why := d.ReadBytes(id, offset, data)
	if why != fs.OK || n != len(data) {
		img.release()
		return nil, nil, inputOutput
	}
	return img, data, 0
}

// newSnapshot takes a free slot, or finds one, and backs it with memory.
func (p *process) newSnapshot(free *fileSnapshot, size uint64) (*fileSnapshot, []byte, uint64) {
	s := &p.app.sources
	for i := 0; free == nil && i < s.used; i++ {
		if old := s.slot(i); old.users == 0 {
			free = old
		}
	}
	if free == nil {
		if s.used == maxSnapshots {
			return nil, nil, noMemory
		}
		if s.used%snapshotsPerPage == 0 {
			page := (*[snapshotsPerPage]fileSnapshot)(p.app.tablePage(p.limit))
			if page == nil {
				return nil, nil, noMemory
			}
			s.pages[s.used/snapshotsPerPage] = page
		}
		free = s.slot(s.used)
		s.used++
	}
	// Small library segments only need a few consecutive 4 KiB pages.
	bytes := vm.Length(size)
	if bytes >= blockSize {
		bytes = (bytes + blockMask) &^ blockMask
	}
	if bytes == 0 || bytes+p.app.charged > p.limit {
		return nil, nil, noMemory
	}
	var addr uint64
	if bytes < blockSize {
		addr = frames.PageRun(int(bytes / pageSize))
	} else {
		addr = frames.Run(int(bytes / blockSize))
	}
	if addr == 0 {
		return nil, nil, noMemory
	}
	free.guestImage = guestImage{addr: addr, size: size, allocated: bytes, users: 1, account: p.app}
	p.app.charged += bytes
	return free, physicalMemory(addr, size), 0
}

func (p *process) mapSource(f *description, offset, size uint64) (*guestImage, []byte, uint64) {
	if f.flags&pathOnly != 0 {
		return nil, nil, badFD
	}
	if f.flags&3 == 1 {
		return nil, nil, accessDenied
	}
	switch f.kind {
	case executableFile, bundleFile:
		length := uint64(len(f.program))
		if offset >= length {
			return nil, nil, 0
		}
		if f.image != nil {
			f.image.users++
		}
		return f.image, f.program[offset:min(length, offset+size)], 0
	case regularFile:
		f.refs++
		d := p.app.disk
		d.lock()
		var img *guestImage
		var data []byte
		var err uint64
		if length := p.statData(f).size; offset < length {
			img, data, err = p.snapshot(f.id, offset, min(length-offset, size))
		}
		d.unlock()
		p.dropFile(f)
		return img, data, err
	case memoryFile:
		return p.copyMemory(f, offset, size)
	}
	return nil, nil, ^uint64(18) // ENODEV
}

func (p *process) mapFile(addr, length, prot, flags, fd, offset uint64) uint64 {
	f := p.file(fd)
	if f == nil {
		return badFD
	}
	size := vm.Length(length)
	if length == 0 || prot > 7 || offset&pageMask != 0 {
		return invalid
	}
	if size == 0 {
		return noMemory
	}
	if f.kind == kvmCPUFile {
		return p.mapKVM(f, addr, size, prot, flags, offset)
	}
	if f.kind == cardFile {
		return p.mapCard(f, addr, size, prot, flags, offset)
	}
	if flags&3 != 2 {
		if f.kind == memoryFile && flags&3 != 0 {
			return p.mapMemory(f, addr, size, prot, flags, offset)
		}
		return noOperation
	} // shared writeback is unsupported
	img, data, err := p.mapSource(f, offset, size)
	if err != 0 {
		return err
	}
	result := p.mapBacked(addr, size, prot, flags, fileMapping{data: data, image: img})
	if int64(result) < 0 && img != nil {
		img.release()
	}
	return result
}

// The source's base holds the offset into it until its address is known.
func (p *process) mapBacked(addr, size, prot, flags uint64, source fileMapping) uint64 {
	m := &p.fileMappings
	// A fixed mapping may also split one old interval.
	result := noMemory
	if m.count < len(m.maps) && (flags&0x10 == 0 || m.count+1 < len(m.maps)) {
		result = p.mmap(addr, size, prot, flags&^3|0x22)
	}
	if int64(result) < 0 {
		return result
	}
	source.start, source.end, source.base = result, result+size, result-source.base
	m.maps[m.count] = source
	m.count++
	return result
}
