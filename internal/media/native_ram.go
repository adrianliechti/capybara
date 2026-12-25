package media

import (
	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

// NativeRAMTest uses a new WFS2 filesystem with a private volume store.
// No handle to a mounted device is needed or accepted.
type NativeRAMTest struct {
	table  [fs.Memory]byte
	test   fileTest
	store  fs.Store
	files  fs.Volume
	disk   memoryDisk
	memory [block.MaxTransfer + 2*ramChunks]byte
	used   [ramChunks * fs.ExtendWords]uint64
	chunks [ramChunks]uint32
}

const ramChunks = TestSlabs * TestSlabSize / fs.ChunkSize

type memoryDisk [TestSlabs][]byte

func (*memoryDisk) Sectors() uint64                  { return TestSlabs * TestSlabSize / sector }
func (*memoryDisk) ReadOnly() bool                   { return false }
func (*memoryDisk) Flush() bool                      { return true }
func (d *memoryDisk) Read(at uint64, b []byte) bool  { return d.transfer(at, b, false) }
func (d *memoryDisk) Write(at uint64, b []byte) bool { return d.transfer(at, b, true) }

func (d *memoryDisk) transfer(at uint64, b []byte, write bool) bool {
	if !block.Valid(d.Sectors(), at, len(b)) {
		return false
	}
	off := at * sector
	for len(b) > 0 {
		s := d[off/TestSlabSize][off%TestSlabSize : TestSlabSize]
		n := min(len(b), len(s))
		if write {
			copy(s, b[:n])
		} else {
			copy(b, s[:n])
		}
		b, off = b[n:], off+uint64(n)
	}
	return true
}

func (ram *NativeRAMTest) Measure(slabs [TestSlabs][]byte, mib, now uint64, clock func() uint64, report func(Sample)) fs.Result {
	if mib == 0 || mib > 4 {
		return fs.TooLarge
	}
	for _, b := range slabs {
		if len(b) < TestSlabSize {
			return fs.NoSpace
		}
	}
	ram.disk = slabs
	d := &ram.disk
	if r := ram.files.Format(d); r != fs.OK {
		return r
	}
	if r := ram.store.Format(d); r != fs.OK {
		return r
	}
	if r := ram.files.Mount(d, ram.table[:]); r != fs.OK {
		return r
	}
	if r := ram.store.Mount(d, ram.memory[:]); r != fs.OK {
		return r
	}
	if r := ram.files.Extend(&ram.store, ram.used[:], ram.chunks[:]); r != fs.OK {
		return r
	}
	r, _ := ram.test.measure(nil, &ram.files, mib, now, clock, report)
	return r
}
