//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

// Applications never walk the shell's filesystem. A private WFS2 disk is
// either sparse RAM, or a single disk volume named in the configuration.
// The process family shares the mount until the last child has left.
const (
	temporarySize = 64 << 20

	// What a volume with grow=on leaves for others, such as an update.
	growReserve = 512 << 20
)

var appDirectories = [...]string{
	"/tmp", "/bin", "/usr", "/usr/bin", "/etc", "/etc/ssl", "/etc/ssl/certs",
	"/dev", "/proc", "/proc/self", "/proc/self/fd",
	"/etc/terminfo", "/etc/terminfo/c",
}

// Leave the terminal database to the application on a non-console mount.
func (p *process) appDirs() []string {
	if p.config.Console {
		return appDirectories[:]
	}
	return appDirectories[:len(appDirectories)-2]
}

type appDisk struct {
	fs.Volume
	large  fs.Store
	table  [fs.Memory]byte
	maps   []byte
	used   []uint64
	chunks []uint32
	outer  []uint32
	blocks int
	buffer []byte

	writeback bool   // opt in to sequential overwrites on a private volume
	writeErr  uint64 // first deferred error, reported until unmount
	writing   bool   // regular write holds the mount lock and updates clean pages on return
	readCache

	pages   [temporarySize / pageSize]uintptr
	backing volumeFile
	orphan  [fs.MaxFiles + 1]bool
}

// Allocate the disk and its maps together. A small filesystem, including
// the temporary one, still takes just one block.
func newAppDisk(size uint64, writeback bool) *appDisk {
	const header = int(unsafe.Sizeof(appDisk{}))
	n := fs.TableSize(size)
	words := fs.ExtendWords * n
	bytes := header + 8*words + 2*4*n + fs.StoreMemory(n)
	// Give each disk at least one device buffer. Use padding in the
	// final frame for larger system calls without allocating more RAM.
	blocks := (bytes + block.MaxTransfer + blockMask) / blockSize
	room := min(transferMax, blocks*blockSize-bytes) / block.MaxTransfer * block.MaxTransfer
	if writeback && blocks*blockSize-bytes >= 2*block.MaxBatch {
		room = 2 * block.MaxBatch
	}
	at := frames.Run(blocks)
	if at == 0 {
		return nil
	}
	b := physicalMemory(at, uint64(bytes+room))
	clear(b)
	d := (*appDisk)(unsafe.Pointer(&b[0]))
	d.blocks = blocks
	d.buffer = b[header : header+room : header+room]
	b = b[header+room:]
	d.used = unsafe.Slice((*uint64)(unsafe.Pointer(&b[0])), words)
	b = b[8*words:]
	d.chunks = unsafe.Slice((*uint32)(unsafe.Pointer(&b[0])), n)
	d.outer = unsafe.Slice((*uint32)(unsafe.Pointer(&b[4*n])), n)
	d.maps = b[8*n:]
	return d
}

func (p *process) mountFiles() bool {
	if p.hostShell() {
		return false
	}
	if p.app.disk != nil {
		return true
	}
	name := p.config.Files
	if name != nil {
		store.Lock()
	}
	d, target := openAppDisk(name, p.config.Grow, p.config.Writeback)
	ok := d != nil && d.mount(name, target, p.appDirs())
	if ok {
		d.writeback = p.config.Writeback && d.Volume.BatchIO && len(d.buffer) >= block.MaxBatch
		p.app.disk = d
	}
	if name != nil {
		store.Unlock()
	}
	if !ok && d != nil {
		d.release()
	}
	return ok
}

// Allocate the maps for the intended size, but leave the disk unchanged
// until we have mounted its filesystem.
func openAppDisk(name []byte, grow, writeback bool) (*appDisk, uint64) {
	if name == nil {
		return newAppDisk(temporarySize, false), 0
	}
	id, err := store.Find(name)
	if err != fs.OK || openFile(store, id) != nil {
		return nil, 0
	}
	_, kind, size, used := store.Volume(id)
	if kind != fs.DiskVolume || size < fs.Sectors*block.SectorSize || size > fs.MaxNativeSize {
		return nil, 0
	}
	target := size
	if grow && !store.ReadOnly() && store.Free() > growReserve {
		// A write to a chunk shared with a clone also needs a free chunk.
		target = min(used-store.Common(id)+store.Free()-growReserve, fs.MaxNativeSize)
	}
	d := newAppDisk(max(size, target), writeback && store.BatchIO)
	if d == nil {
		return nil, 0
	}
	f := &d.backing
	f.index, f.store = id+1, store
	if store.Open(&f.Handle, id, d.outer) != fs.OK {
		d.release()
		return nil, 0
	}
	return d, target
}

func (d *appDisk) mount(name []byte, target uint64, dirs []string) bool {
	d.Volume.UnixNames = true
	// Format only a new RAM disk or a completely unallocated volume.
	// An unrecognized image with even one allocated chunk is left alone.
	n := len(d.outer)
	for n > 0 && d.outer[n-1] == 0 {
		n--
	}
	if n == 0 && d.Volume.Format(d) != fs.OK {
		return false
	}
	if d.Volume.Mount(d, d.table[:]) != fs.OK || d.Volume.Damaged() {
		return false
	}
	// An imported 9 or 10 MiB image can have allocated padding after
	// the 8 MiB home, without enough space for a store. Check the padding
	// even after a restart between growing and formatting the disk.
	end := uint64(n) * (fs.ChunkSize / block.SectorSize)
	emptyStore := end <= fs.Sectors || end < fs.StoreSectors && block.BlankRange(d, d.buffer, fs.Sectors, end)
	if f := &d.backing; f.store != nil && target > f.Size() {
		// Check an existing store at its original size. Enlarging the
		// disk could otherwise hide a bad map or resize an invalid image.
		if !emptyStore && !d.mountStore() {
			return false
		}
		if store.Grow(name, target) != fs.OK || store.Open(&f.Handle, f.index-1, d.outer) != fs.OK {
			return false
		}
	}
	if d.Sectors() >= fs.StoreSectors {
		if emptyStore && d.large.Format(d) != fs.OK {
			return false
		}
		if !d.mountStore() {
			return false
		}
	}
	for i := 1; i <= fs.MaxFiles; i++ {
		if d.Unlinked(i) {
			d.orphan[i] = true
			d.discard(i)
			if d.orphan[i] {
				return false
			}
		}
	}
	// Virtual files are overlaid at lookup. Their directories are real,
	// so that chdir and openat work the same there.
	for _, dir := range dirs {
		name := unsafe.Slice(unsafe.StringData(dir), len(dir))
		if _, err := d.Volume.Directory(name); err == fs.OK {
			continue
		} else if err != fs.NotFound || d.Volume.MakeDirectory(name) != fs.OK {
			return false
		}
	}
	// Follow the ordinary symlink path so openat, lstat and readdir agree.
	fd := []byte("/dev/fd")
	if _, err := d.Volume.Stat(fd); err == fs.NotFound {
		if d.Volume.Symlink(fd, []byte(procFD), fileTime()) != fs.OK {
			return false
		}
	}
	if d.backing.store != nil && d.backing.store.BatchIO {
		d.Volume.BatchIO = true
		// Only this filesystem uses the inner store.
		d.Volume.ReuseChunks = true
		d.large.BatchIO = true
		d.restoreReads()
	}
	return true
}

func (d *appDisk) mountStore() bool {
	if d.large.Mount(d, d.maps) != fs.OK || d.large.ReadOnly() && !d.ReadOnly() {
		return false
	}
	return d.Volume.Extend(&d.large, d.used, d.chunks) == fs.OK && !d.Volume.Damaged()
}

func (d *appDisk) release() {
	// A shell volume clone can be using the open handle across a yield.
	if d.backing.store != nil {
		d.syncWrites()
		d.backing.settle()
		d.saveReads()
		d.backing.index = 0
	}
	for _, at := range d.pages {
		if at != 0 && !frames.ReleasePage(uint64(at)) {
			panicText("app disk page is not in use")
		}
	}
	releaseRun(uint64(uintptr(unsafe.Pointer(d))-directMap), d.blocks)
}

// One filesystem operation owns the table, its buffers and the backing
// volume. A clone waits for this same lock. The volatile disk never drops
// the kernel lock. A disk transfer may, so no user pointer crosses one.
func (d *appDisk) lock() {
	if d.backing.store != nil {
		store.Lock()
	}
}

func (d *appDisk) unlock() {
	if d.backing.store != nil {
		store.Unlock()
	}
}

func (d *appDisk) Sectors() uint64 {
	if d.backing.store != nil {
		return d.backing.Size() / block.SectorSize
	}
	return temporarySize / block.SectorSize
}

func (d *appDisk) ReadOnly() bool {
	return d.backing.store != nil && store.ReadOnly()
}

// Like a guest disk request, a transfer uses kernel buffers and holds
// the store's lock. Let the other CPUs run while the device works. An
// exec on a worker can read an entire executable from an SD card, long
// enough to keep CPU 0 from feeding the watchdog otherwise.
func (d *appDisk) Read(sector uint64, b []byte) bool {
	if d.writeErr != 0 || !block.ValidBatch(d.Sectors(), sector, len(b)) ||
		len(b) > block.MaxTransfer && !d.Volume.BatchIO {
		return false
	}
	if d.backing.store != nil {
		c := thisCPU()
		c.away = true
		err := store.Read(&d.backing.Handle, sector*block.SectorSize, b)
		c.away = false
		return err == fs.OK
	}
	return d.transfer(sector*block.SectorSize, b, false)
}

func (d *appDisk) Write(sector uint64, b []byte) bool {
	// Only a locked regular write can supply more than one device
	// buffer. The entire transfer must fit before we touch the store.
	if len(b) > block.MaxTransfer && (!d.writing || !d.Volume.BatchIO) {
		return false
	}
	if d.writeErr != 0 || !block.ValidBatch(d.Sectors(), sector, len(b)) {
		return false
	}
	if d.backing.store != nil {
		c := thisCPU()
		c.away = true
		// A regular write to complete pages refreshes them under
		// the mount lock. Any other write can change file identities.
		if !d.writing {
			d.forgetReads()
		}
		err := store.Write(&d.backing.Handle, sector*block.SectorSize, b)
		c.away = false
		return err == fs.OK
	}
	return d.transfer(sector*block.SectorSize, b, true)
}

func (d *appDisk) Flush() bool {
	if d.backing.store == nil {
		return true
	}
	c := thisCPU()
	c.away = true
	err := store.Flush()
	c.away = false
	return err == fs.OK
}

func (d *appDisk) transfer(offset uint64, b []byte, write bool) bool {
	for len(b) > 0 {
		slot := &d.pages[offset/pageSize]
		begin := offset % pageSize
		n := min(uint64(len(b)), pageSize-begin)
		if write && *slot == 0 {
			for _, ch := range b[:n] {
				if ch != 0 {
					*slot = uintptr(frames.Page())
					if *slot == 0 {
						return false
					}
					zeroPage(direct(*slot))
					break
				}
			}
		}
		if *slot != 0 {
			page := physicalMemory(uint64(*slot)+begin, n)
			if write {
				copy(page, b[:n])
			} else {
				copy(b[:n], page)
			}
		} else if !write {
			clear(b[:n])
		}
		offset, b = offset+n, b[n:]
	}
	return true
}
