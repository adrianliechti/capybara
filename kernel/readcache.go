//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/buffer"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

type readCache struct {
	cached   bool // may own clean pages in readRegions
	prevID   int
	nextRead uint64
}

// Each entry holds complete pages from a 2 MiB range in one file.
// The process family has exclusive use of its filesystem. A regular
// write updates or invalidates pages under the mount lock. Any other
// disk change, including a possible reuse of a file number, drops them.
type readRegion struct {
	owner      *readCache
	id         int
	base, rank uint64
	valid      [vm.BlockPages / 64]uint64
}

type readCacheIndex [vm.SpareBlocks]readRegion

var readRegions *readCacheIndex
var readClock uint64

// A hint saves a full search on repeated hits. Check the complete
// identity and the current loan even when a file number is reused.
var readHints [vm.SpareBlocks]uint16

// The last private mount may leave its clean pages for the next opener.
// An index identifies a volume only within one mount of an unchanged
// disk. Even an unrelated write, a failed write or a reset ends reuse.
// The only eligible device is the main VirtIO disk.
var savedReads struct {
	readCache
	index                 int
	size, mount, revision uint64
}

// Transfer ownership without keeping a pointer into a freed appDisk.
// Replacing an old cache also retires any entries it still had.
func (dst *readCache) take(src *readCache) {
	*dst = readCache{}
	for i := range readRegions {
		r := &readRegions[i]
		switch r.owner {
		case dst:
			r.owner = nil
		case src:
			r.owner = nil
			if frames.Spare(i) != 0 {
				r.owner = dst
				dst.cached = true
			}
		}
	}
	*src = readCache{}
}

// Batch support alone does not identify a device. Only this disk
// tracks changes to raw sectors as well as ordinary filesystem writes.
func (d *appDisk) canSaveReads() bool {
	return d.Volume.BatchIO && d.backing.store == store && store.disk == &drives &&
		drives.Device == &virtioBlock && d.backing.index != 0 && !d.Volume.ReadOnly() && !store.ReadOnly()
}

// Device requests run under the disk lock, sometimes without the
// kernel lock. Read the revision under the same lock as the driver.
func diskRevision() uint64 {
	drives.begin()
	revision := virtioBlock.revision
	drives.end()
	return revision
}

// The last owner has settled every request and still holds the volume.
func (d *appDisk) saveReads() {
	if !d.cached {
		return
	}
	if !d.canSaveReads() || store.busy || d.writeErr != 0 || d.Volume.Damaged() {
		d.forgetReads()
		return
	}
	revision := diskRevision()
	savedReads.take(&d.readCache)
	savedReads.index, savedReads.size = d.backing.index, d.backing.Size()
	savedReads.mount, savedReads.revision = nextMountID, revision
}

// Called after a successful mount, still under the store lock.
func (d *appDisk) restoreReads() {
	if !savedReads.cached || !d.canSaveReads() {
		return
	}
	revision := diskRevision()
	if savedReads.mount != nextMountID || savedReads.revision != revision {
		savedReads.forgetReads()
		return
	}
	if savedReads.index == d.backing.index && savedReads.size == d.backing.Size() {
		d.take(&savedReads.readCache)
	}
}

func (d *readCache) forgetReads() {
	d.prevID = 0
	if !d.cached {
		return
	}
	for i := range readRegions {
		if readRegions[i].owner == d {
			readRegions[i].owner = nil
		}
	}
	d.cached = false
}

func (d *appDisk) region(id int, base uint64, save bool) int {
	hint := &readHints[(uint64(id)*31+base/blockSize)%vm.SpareBlocks]
	if r := &readRegions[*hint]; r.owner == &d.readCache && r.id == id && r.base == base && frames.Spare(int(*hint)) != 0 {
		return int(*hint)
	}

	for i := range readRegions {
		r := &readRegions[i]
		if r.owner == &d.readCache && r.id == id && r.base == base && frames.Spare(i) != 0 {
			*hint = uint16(i)
			return i
		}
	}
	if !save {
		return -1
	}
	i := readSlot()
	if i >= 0 {
		readRegions[i] = readRegion{owner: &d.readCache, id: id, base: base}
		*hint = uint16(i)
		d.cached = true
	}
	return i
}

// Prefer an unused loan to taking another block. When all free blocks
// are lent, replace the lowest-ranked region even if the index has room.
func readSlot() int {
	empty, inactive, oldest := -1, -1, -1
	for i := range readRegions {
		if frames.Spare(i) == 0 {
			empty = i
			continue
		}
		r := &readRegions[i]
		if r.owner == nil {
			return i
		}
		if r.owner == &savedReads.readCache {
			inactive = i
		}
		if oldest < 0 || r.rank < readRegions[oldest].rank {
			oldest = i
		}
	}
	if empty >= 0 && frames.Lend(empty) != 0 {
		return empty
	}
	if inactive >= 0 {
		return inactive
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
	readClock += (n + pageMask) / pageSize
	// A miss for one page can evict 2 MiB. Favor proven hits over
	// new fills, but let a different working set take over. Count
	// pages touched, so many small misses cannot displace hot data
	// as fast as a full scan. Age the bonus out after half of
	// the current capacity has passed through the cache.
	regions := min(vm.SpareBlocks, frames.Free()/blockSize)
	r.rank = readClock + regions*vm.BlockPages/2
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
	readClock += n / pageSize
	r.rank = max(r.rank, readClock)
	buffer.Copy(physicalMemory(frames.Spare(i)+start, n), b[skip:skip+n])
	for page, end := start/pageSize, (start+n)/pageSize; page < end; page++ {
		r.valid[page/64] |= 1 << (page % 64)
	}
}

// The disk lock serializes the filesystem and its transfer buffer.
// Spare frames have a shorter lifetime. Only copy from them with the
// kernel lock held and with the entire destination already writable.
func (p *process) readFileData(id int, addr, offset, count, size uint64, direct bool) uint64 {
	d := p.app.disk
	start, want := offset, count
	if !direct && d.backing.store != nil && size >= pageSize {
		// A scan of page-sized records can skip a short header
		// between records. Keep random and backward reads exact.
		sequential := d.prevID == id && (d.nextRead == offset ||
			count >= pageSize && offset > d.nextRead && offset-d.nextRead < block.SectorSize)
		d.prevID, d.nextRead = id, offset+count
		if d.cached {
			// A destination page fault can reclaim the loan. Resolve
			// every page first, then look up the cached bytes. A miss
			// rechecks the destination below after the disk wait.
			dst := p.user(addr, count, vm.Write)
			if dst == nil {
				return badAddress
			}
			if b := d.lookupRead(id, offset, count); b != nil {
				buffer.Copy(dst, b)
				return count
			}
		}
		// Fetch one aligned transfer on a sequential miss. Only
		// speculate when complete pages can serve subsequent reads.
		window := uint64(fs.MaxSize)
		if d.Volume.BatchIO && len(d.buffer) >= block.MaxBatch {
			window = block.MaxBatch
		}
		if sequential && offset%window+count <= window && offset+count <= size&^pageMask {
			start = offset &^ (window - 1)
			want = min(window, (size&^pageMask)-start)
		}
	}
	n, why := d.ReadBuffer(id, start, d.buffer[:want])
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
	if !direct {
		d.rememberRead(id, start, d.buffer[:n])
	}
	return count
}

// A regular write affects one file. Preserve other cached pages,
// including those of a database while its journal is being written.
// The mount lock excludes readers. Frames can be reclaimed during
// the device wait, so look them up again after the commit.
func (d *appDisk) writeFileData(id int, offset uint64, src []byte, size, now uint64, direct bool) fs.Result {
	n := uint64(len(src))
	end := max(size, offset+n)
	start := offset & blockMask
	if d.backing.store == nil || offset > size || start+n > blockSize {
		return d.Rewrite(id, offset, src, end, now)
	}
	full := (offset|n)&pageMask == 0
	var old []byte
	if !direct && full {
		old = d.lookupRead(id, offset, n)
	}
	d.writing = true
	if d.prevID == id {
		d.prevID = 0
	}
	result := d.RewriteCached(id, offset, src, end, now, old)
	d.writing = false
	if result != fs.OK {
		d.forgetReads()
		return result
	}
	// A partial page cannot be repopulated from src. O_DIRECT
	// bypasses both the read cache and deferred writes.
	if d.cached && (direct || !full) {
		if i := d.region(id, offset-start, false); i >= 0 {
			r := &readRegions[i]
			for page, last := start/pageSize, (start+n+pageMask)/pageSize; page < last; page++ {
				r.valid[page/64] &^= 1 << (page % 64)
			}
		}
	}
	if !direct {
		d.rememberRead(id, offset, src)
	}
	return fs.OK
}
