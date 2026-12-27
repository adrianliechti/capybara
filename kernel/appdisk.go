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
	maxFileDisk   = 4096 // MiB
)

var appDirectories = [...]string{
	"/tmp", "/bin", "/usr", "/usr/bin", "/etc", "/etc/ssl", "/etc/ssl/certs",
	"/dev", "/proc", "/proc/self", "/proc/self/fd",
}

type appDisk struct {
	fs.Volume
	large  fs.Store
	table  [fs.Memory]byte
	maps   [block.MaxTransfer + 2*maxFileDisk]byte
	used   [fs.ExtendWords * maxFileDisk]uint64
	chunks [maxFileDisk]uint32
	buffer [block.MaxTransfer]byte

	pages   [temporarySize / pageSize]uintptr
	backing volumeFile
	outer   [maxFileDisk]uint32
	orphan  [fs.MaxFiles + 1]bool
}

var _ [blockSize - unsafe.Sizeof(appDisk{})]byte

func (p *process) mountFiles() bool {
	if p.hostShell() {
		return false
	}
	if p.app.disk != nil {
		return true
	}
	memory := frames.Block()
	if memory == 0 {
		return false
	}
	b := physicalMemory(memory, uint64(unsafe.Sizeof(appDisk{})))
	clear(b)
	d := (*appDisk)(unsafe.Pointer(&b[0]))
	if name := p.config.Files; name != nil {
		store.Lock()
		if !d.open(name) {
			store.Unlock()
			releaseRun(memory, 1)
			return false
		}
	}
	ok := d.mount()
	if ok {
		p.app.disk = d
	}
	if d.backing.store != nil {
		store.Unlock()
	}
	if !ok {
		d.release()
	}
	return ok
}

func (d *appDisk) open(name []byte) bool {
	id, err := store.Find(name)
	if err != fs.OK || openFile(store, id) != nil {
		return false
	}
	_, kind, size, _ := store.Volume(id)
	f := &d.backing
	if kind != fs.DiskVolume || size < fs.Sectors*block.SectorSize ||
		size > maxFileDisk*fs.ChunkSize || store.Open(&f.Handle, id, d.outer[:]) != fs.OK {
		return false
	}
	f.index, f.store = id+1, store
	return true
}

func (d *appDisk) mount() bool {
	d.Volume.UnixNames = true
	// Format only a new RAM disk or a completely unallocated volume.
	// An unrecognized image with even one allocated chunk is left alone.
	empty := true
	for _, chunk := range d.outer {
		if chunk != 0 {
			empty = false
			break
		}
	}
	if empty && d.Volume.Format(d) != fs.OK {
		return false
	}
	if d.Volume.Mount(d, d.table[:]) != fs.OK || d.Volume.Damaged() {
		return false
	}
	if n := fs.StoreChunks(d.Sectors()); n > 0 {
		if empty && d.large.Format(d) != fs.OK {
			return false
		}
		if d.large.Mount(d, d.maps[:]) != fs.OK || d.Volume.Extend(&d.large, d.used[:], d.chunks[:]) != fs.OK {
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
	for _, dir := range appDirectories {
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
	return true
}

func (d *appDisk) release() {
	// A shell volume clone can be using the open handle across a yield.
	if d.backing.store != nil {
		d.backing.settle()
		d.backing.index = 0
	}
	for _, at := range d.pages {
		if at != 0 && !frames.ReleasePage(uint64(at)) {
			panicText("app disk page is not in use")
		}
	}
	releaseRun(uint64(uintptr(unsafe.Pointer(d))-directMap), 1)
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
	if !block.Valid(d.Sectors(), sector, len(b)) {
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
	if !block.Valid(d.Sectors(), sector, len(b)) {
		return false
	}
	if d.backing.store != nil {
		c := thisCPU()
		c.away = true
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
