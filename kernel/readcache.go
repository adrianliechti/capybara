//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/buffer"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

// Each entry holds complete pages from a 2 MiB range in one file.
// The process family has exclusive use of its filesystem. A regular,
// aligned write updates these pages under the mount lock. Any other
// disk change, including a possible reuse of a file number, drops them.
type readRegion struct {
	disk       *appDisk
	id         int
	base, last uint64
	valid      [vm.BlockPages / 64]uint64
}

var readRegions [vm.SpareBlocks]readRegion
var readClock uint64

// A hint saves a full search on repeated hits. Check the complete
// identity and the current loan even when a file number is reused.
var readHints [vm.SpareBlocks]uint8

func (d *appDisk) forgetReads() {
	d.prevID = 0
	if !d.cached {
		return
	}
	for i := range readRegions {
		if readRegions[i].disk == d {
			readRegions[i].disk = nil
		}
	}
	d.cached = false
}

func (d *appDisk) region(id int, base uint64, save bool) int {
	hint := &readHints[(uint64(id)*31+base/blockSize)%vm.SpareBlocks]
	if r := &readRegions[*hint]; r.disk == d && r.id == id && r.base == base && frames.Spare(int(*hint)) != 0 {
		return int(*hint)
	}

	for i := range readRegions {
		r := &readRegions[i]
		if r.disk == d && r.id == id && r.base == base && frames.Spare(i) != 0 {
			*hint = uint8(i)
			return i
		}
	}
	if !save {
		return -1
	}
	i := readSlot()
	if i >= 0 {
		readRegions[i] = readRegion{disk: d, id: id, base: base}
		*hint = uint8(i)
		d.cached = true
	}
	return i
}

// Prefer an unused loan to taking another block. When all free
// blocks are lent, reuse the least recently used one even if the
// index still has room.
func readSlot() int {
	empty, oldest := -1, -1
	for i := range readRegions {
		if frames.Spare(i) == 0 {
			empty = i
			continue
		}
		r := &readRegions[i]
		if r.disk == nil {
			return i
		}
		if oldest < 0 || r.last < readRegions[oldest].last {
			oldest = i
		}
	}
	if empty >= 0 && frames.Lend(empty) != 0 {
		return empty
	}
	return oldest
}

// Never keep these bytes across an allocation or a drop of the kernel lock.
func (d *appDisk) lookupRead(id int, offset, n uint64) []byte {
	if !d.cached {
		return nil
	}
	start := offset & blockMask
	if start+n > blockSize {
		return nil
	}
	i := d.region(id, offset-start, false)
	if i < 0 {
		return nil
	}
	r := &readRegions[i]
	for page, end := start/pageSize, (start+n+pageMask)/pageSize; page < end; page++ {
		if r.valid[page/64]&(1<<(page%64)) == 0 {
			return nil
		}
	}
	readClock++
	r.last = readClock
	return physicalMemory(frames.Spare(i)+start, n)
}

func (d *appDisk) rememberRead(id int, offset uint64, b []byte) {
	if d.backing.store == nil {
		return
	}
	skip := -offset & pageMask
	if uint64(len(b)) < skip+pageSize {
		return
	}
	offset += skip
	n := (uint64(len(b)) - skip) &^ pageMask
	start := offset & blockMask
	if start+n > blockSize {
		return
	}
	i := d.region(id, offset-start, true)
	if i < 0 {
		return
	}
	r := &readRegions[i]
	readClock++
	r.last = readClock
	buffer.Copy(physicalMemory(frames.Spare(i)+start, n), b[skip:skip+n])
	for page, end := start/pageSize, (start+n)/pageSize; page < end; page++ {
		r.valid[page/64] |= 1 << (page % 64)
	}
}

// The disk lock serializes the filesystem and its transfer buffer.
// Spare frames have a shorter lifetime. Only copy from them with the
// kernel lock held and with the entire destination already writable.
func (p *process) readFileData(id int, addr, offset, count, size uint64) uint64 {
	d := p.app.disk
	start, want := offset, count
	if d.backing.store != nil && size >= pageSize {
		sequential := d.prevID == id && d.nextRead == offset
		d.prevID, d.nextRead = id, offset+count
		if b := d.lookupRead(id, offset, count); b != nil && p.resident(addr, count, true) {
			buffer.Copy(raw(addr, count), b)
			return count
		}
		// Fetch one aligned transfer on a sequential miss. Only
		// speculate when complete pages can serve subsequent reads.
		if sequential && offset%fs.MaxSize+count <= fs.MaxSize && offset+count <= size&^pageMask {
			start, want = offset&^uint64(fs.MaxSize-1), fs.MaxSize
		}
	}
	n, why := d.ReadBytes(id, start, d.buffer[:want])
	if why != fs.OK && want > count {
		// Unrequested data must never turn a valid read into an error.
		start = offset
		n, why = d.ReadBytes(id, start, d.buffer[:count])
	}
	if why != fs.OK {
		return fileError(why)
	}
	skip := offset - start
	if uint64(n) < skip {
		return inputOutput
	}
	count = min(count, uint64(n)-skip)
	dst := p.user(addr, count, vm.Write)
	if dst == nil {
		return badAddress
	}
	buffer.Copy(dst, d.buffer[skip:skip+count])
	d.rememberRead(id, start, d.buffer[:n])
	return count
}

// Keep clean pages across an aligned write within one region. The
// mount lock excludes file operations while the device is working.
// Frames can be reclaimed meanwhile. Look them up again after commit.
func (d *appDisk) writeFileData(id int, offset uint64, src []byte, size, now uint64) fs.Result {
	n := uint64(len(src))
	end := max(size, offset+n)
	if d.backing.store == nil || offset > size || (offset|n)&pageMask != 0 || (offset&blockMask)+n > blockSize {
		return d.Rewrite(id, offset, src, end, now)
	}
	old := d.lookupRead(id, offset, n)
	d.writing = true
	d.prevID = 0
	result := d.RewriteCached(id, offset, src, end, now, old)
	d.writing = false
	if result == fs.OK {
		d.rememberRead(id, offset, src)
	} else {
		d.forgetReads()
	}
	return result
}
