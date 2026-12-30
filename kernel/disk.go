//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

// An SD card can take a tenth of a second for a write, and the others must
// not wait for that. A guest's request therefore lets go of the kernel's lock
// while the disk works. Its data goes through a buffer of the CPU, because
// the memory of the process may change meanwhile. The process itself stays,
// see evacuate.
//
// Reads, and writes to space that a volume has for itself, run at the same
// time. Who closes a volume, takes chunks away from it or clones it waits for
// them first. All that changes a store, and all that the shell does with it,
// has the store's lock.
//
// A USB or SATA disk can take many seconds, and may be gone. Everybody lets go of the
// kernel for it, and CPU 0 serves its devices while it waits. The files of such
// a disk are safe because only CPU 0 has to do with files.
type sharedDisk struct {
	block.Device
	turn struct{ next, serving uint32 }
	slow bool // a USB or SATA disk
	busy bool // which one CPU uses at a time, instead of turn

	errors int    // requests that failed
	bad    uint64 // sector of the last one
}

var (
	drives          sharedDisk // the main disk
	diskBuffers     uintptr
	zeros, download []byte
)

// Reserve a separate transfer buffer for the VirtIO device. It must
// remain dedicated to the queue even if a request times out.
const diskDMA = (maxCPUs+1)*block.MaxTransfer + fs.MaxSize

// The I/O frame also has room for the main filesystem and the VirtIO
// network payloads. Give each its own range outside the boot loader's
// fixed kernel image window.
const diskScratch = diskDMA + block.MaxBatch

type ioScratch struct {
	packets netPackets
	regions readCacheIndex
	files   fs.Volume
	store   volumeStore
	vectors [maxCPUs][2 * 1024]uint64 // snapshot of the caller's iovecs
}

var _ [blockSize - diskScratch - unsafe.Sizeof(ioScratch{})]byte

func initDiskBuffers() {
	page := frames.Block()
	if page == 0 {
		panicText("no memory")
	}
	diskBuffers = direct(uintptr(page))
	// The entire block is reserved. After the per-CPU buffers come the
	// zero sector range, the shell's network output and the DMA buffer.
	const start = maxCPUs * block.MaxTransfer
	zeros = bytesOf(diskBuffers+start, block.MaxTransfer)
	clear(zeros)
	download = bytesOf(diskBuffers+start+block.MaxTransfer, fs.MaxSize)
	virtioBlock.dma = page + diskDMA
	b := bytesOf(diskBuffers+diskScratch, unsafe.Sizeof(ioScratch{}))
	clear(b)
	io := (*ioScratch)(unsafe.Pointer(&b[0]))
	readRegions = &io.regions
	volume, store, nic.packets = &io.files, &io.store, &io.packets
}

// diskBuffer is for one transfer of this CPU.
func diskBuffer() []byte {
	return bytesOf(diskBuffers+uintptr(thisCPU().index)*block.MaxTransfer, block.MaxTransfer)
}

func (d *sharedDisk) begin() {
	if d.slow {
		for d.busy {
			breathe()
		}
		d.busy = true
		letGo()
		return
	}
	if thisCPU().away {
		unlock()
	}
	c := thisCPU()
	c.waits = true
	acquire(&d.turn)
	c.waits = false
}

func (d *sharedDisk) end() {
	working()
	if d.slow {
		takeBack()
		d.busy = false
		return
	}
	releaseLock(&d.turn)
	if thisCPU().away {
		lock()
	}
}

// note counts a request that failed.
func (d *sharedDisk) note(ok bool, sector uint64) {
	if !ok {
		d.errors++
		d.bad = sector
	}
}

func (d *sharedDisk) Read(sector uint64, dst []byte) bool {
	d.begin()
	ok := d.Device.Read(sector, dst)
	d.note(ok, sector)
	d.end()
	return ok
}

func (d *sharedDisk) Write(sector uint64, src []byte) bool {
	d.begin()
	ok := d.Device.Write(sector, src)
	d.note(ok, sector)
	d.end()
	return ok
}

func (d *sharedDisk) Flush() bool {
	d.begin()
	ok := d.Device.Flush()
	d.note(ok, d.bad)
	d.end()
	return ok
}

// breathe lets another CPU have the kernel, which this one waits for.
func breathe() {
	letGo()
	serve()
	takeBack()
}

// patient is true while CPU 0 waits and does not have the kernel.
var (
	patient bool
	served  uint64
)

func letGo() {
	if thisCPU().index == 0 {
		patient = true
	}
	unlock()
}

func takeBack() {
	lock()
	if thisCPU().index == 0 {
		patient = false
	}
}

// serve is what a CPU does while it waits. Nothing else would look after the
// console and the network, which CPU 0 has.
func serve() {
	working() // each wait here ends by itself
	c, now := thisCPU(), counter()
	if c.index != 0 || !patient || dying != 0 || now-served < frequency()/1000 {
		pause()
		return
	}
	patient, served = false, now
	lock()
	c.irqs |= irqSerial | irqNetwork // nobody takes interrupts here
	serviceConsole()
	serviceNetwork()
	unlock()
	pollWaiting()
	patient = true
}

// settle waits for the requests on a volume and holds off new ones.
func (f *volumeFile) settle() {
	for f.held {
		breathe()
	}
	f.held = true
	for f.requests != 0 {
		breathe()
	}
}

// settled returns the open file of a volume, if a process has one, after it has
// settled. The caller has the store's lock, and has it again afterwards. Nobody
// can open the volume then. A file that is held stays, since its process waits
// before it closes it or ends.
func (s *volumeStore) settled(index int) *volumeFile {
	for {
		f := openFile(s, index)
		if f == nil {
			return nil
		}
		s.Unlock() // which requests may wait for
		if !f.held {
			f.settle()
			s.Lock()
			return f
		}
		breathe()
		s.Lock()
	}
}

// claim gives a volume a chunk of its own instead of one that clones have as
// well.
func (f *volumeFile) claim(offset uint64) fs.Result {
	store := f.store
	f.settle()
	store.Lock()
	c := thisCPU()
	c.away = true
	err := fs.OK
	// Another thread may have closed it, and even opened something else.
	if f.index != 0 && f.store == store && f.Valid(offset, block.SectorSize) && store.Shared(&f.Handle, offset) {
		err = store.Claim(&f.Handle, offset)
	}
	c.away = false
	store.Unlock()
	f.held = false
	return err
}

// diskCopy walks a private copy of the iovecs. Recheck the user mappings
// after each device operation, which may have released the kernel lock.
func (p *process) diskCopy(vec []uint64, data []byte, write bool) ([]uint64, bool) {
	access := uint64(vm.Write)
	if write {
		access = vm.Read
	}
	for len(data) != 0 {
		if vec[1] == 0 {
			vec = vec[2:]
			continue
		}
		n := min(vec[1], uint64(len(data)))
		b := p.user(vec[0], n, access)
		if b == nil {
			return nil, false
		}
		if write {
			copy(data[:n], b)
		} else {
			copy(b, data[:n])
		}
		vec[0] += n
		vec[1] -= n
		data = data[n:]
	}
	return vec, true
}

// transfer copies whole sectors, and possibly fewer than wanted. A sector
// can span several buffers, e.g. an NVMe request split at a page boundary.
func (p *process) transfer(f *volumeFile, vec []uint64, size, offset uint64, write bool) uint64 {
	if size == 0 {
		return 0
	}
	if f.index == 0 {
		return badFD
	}
	if !write && offset >= f.Size() {
		return 0 // the end of the file
	}
	size = min(size, transferMax)
	if !f.Valid(offset, int(size)) {
		return invalid
	}
	c, buffer := thisCPU(), diskBuffer()
	for done := uint64(0); done < size; {
		for f.held {
			breathe()
		}
		n := min(size-done, block.MaxTransfer, fs.ChunkSize-(offset+done)%fs.ChunkSize)
		if f.index == 0 || !f.Valid(offset+done, int(n)) {
			return badFD // closed by another thread, and maybe opened again
		}
		if f.lost() {
			return inputOutput
		}
		store := f.store
		if write && !f.whole() && store.Shared(&f.Handle, offset+done) {
			if err := f.claim(offset + done); err != fs.OK {
				return storeError(err)
			}
			continue
		}
		var ok bool
		if write {
			if vec, ok = p.diskCopy(vec, buffer[:n], true); !ok {
				return badAddress
			}
		}
		var err fs.Result
		f.requests++
		if f.whole() {
			err = f.unit.transfer(offset+done, buffer[:n], write)
		} else if write {
			alone := !store.Settled(&f.Handle, offset+done)
			if alone {
				store.Lock()
			}
			c.away = true
			err = store.Write(&f.Handle, offset+done, buffer[:n])
			c.away = false
			if alone {
				store.Unlock()
			}
		} else {
			c.away = true
			err = store.Read(&f.Handle, offset+done, buffer[:n])
			c.away = false
		}
		f.requests--
		if err != fs.OK {
			return storeError(err)
		}
		if !write {
			if vec, ok = p.diskCopy(vec, buffer[:n], false); !ok {
				return badAddress
			}
		}
		done += n
	}
	return size
}

// sync makes what the volumes of a disk got durable.
func (f *volumeFile) sync() uint64 {
	if f.lost() {
		return inputOutput
	}
	f.requests++ // the disk is not forgotten before this ends
	err := fs.OK
	if f.whole() {
		if !f.unit.Flush() {
			err = fs.IOError
		}
	} else {
		c, store := thisCPU(), f.store
		store.Lock()
		c.away = true
		err = store.Flush()
		c.away = false
		store.Unlock()
	}
	f.requests--
	return storeError(err)
}

func bytesOf(addr, size uintptr) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(addr)), size)
}
