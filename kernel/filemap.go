//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

// Each MAP_PRIVATE mapping holds an immutable source. Its user pages
// fault in just like ELF segments, independently of the original file
// descriptor. A fork can share this source, never a writable page.
type fileMapping struct {
	start, end uint64
	data       []byte
	image      *guestImage
}

type fileMappings struct {
	maps  [32]fileMapping
	count int
}

func (m *fileMappings) source(va uint64) []byte {
	for i := 0; i < m.count; i++ {
		f := &m.maps[i]
		if va >= f.start && va < f.end {
			at := (va &^ pageMask) - f.start
			return f.data[at:min(at+pageSize, uint64(len(f.data)))]
		}
	}
	return nil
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
	for _, f := range m.maps[:m.count] {
		if f.image != nil {
			f.image.users++
		}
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
			m.count--
			m.maps[i] = m.maps[m.count]
			m.maps[m.count] = fileMapping{}
		case start <= f.start:
			f.data = f.data[end-f.start:]
			f.start = end
		case end >= f.end:
			f.end = start
			f.data = f.data[:start-f.start]
		default:
			if f.image != nil {
				f.image.users++
			}
			m.maps[m.count] = fileMapping{end, f.end, f.data[end-f.start:], f.image}
			m.count++
			f.end = start
			f.data = f.data[:start-f.start]
		}
	}
}

// snapshot copies from a file while its mount is locked. The same
// allocator backs private file mappings and executables read from disk.
func (p *process) snapshot(id int, offset, size uint64) (*guestImage, []byte, uint64) {
	blocks := int((size + blockMask) / blockSize)
	bytes := uint64(blocks) * blockSize
	if size == 0 || bytes+p.app.charged > p.limit {
		return nil, nil, noMemory
	}
	for i := range p.app.images {
		img := &p.app.images[i]
		if img.users != 0 {
			continue
		}
		addr := frames.Run(blocks)
		if addr == 0 {
			return nil, nil, noMemory
		}
		*img = guestImage{addr: addr, size: size, blocks: blocks, users: 1, account: p.app}
		p.app.charged += bytes
		data := physicalMemory(addr, size)
		n, why := p.app.disk.ReadBytes(id, offset, data)
		if why != fs.OK || n != len(data) {
			img.release()
			return nil, nil, inputOutput
		}
		return img, data, 0
	}
	return nil, nil, tooManyFiles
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
		if offset >= length || size > vm.Length(length-offset) {
			return nil, nil, invalid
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
		err := invalid
		if length := p.statData(f).size; offset < length && size <= vm.Length(length-offset) {
			img, data, err = p.snapshot(f.id, offset, min(length-offset, size))
		}
		d.unlock()
		p.dropFile(f)
		return img, data, err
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
	if flags&3 != 2 {
		return noOperation
	} // shared writeback is unsupported
	img, data, err := p.mapSource(f, offset, size)
	if err != 0 {
		return err
	}
	m := &p.fileMappings
	// A fixed mapping may also split one old interval.
	result := noMemory
	if m.count < len(m.maps) && (flags&0x10 == 0 || m.count+1 < len(m.maps)) {
		result = p.mmap(addr, size, prot, flags|0x20)
	}
	if int64(result) < 0 {
		if img != nil {
			img.release()
		}
		return result
	}
	m.maps[m.count] = fileMapping{result, result + size, data, img}
	m.count++
	return result
}
