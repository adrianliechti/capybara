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
// them first. All that changes the store, and all that the shell does with it,
// has storeBusy.
type sharedDisk struct {
	block.Device
	turn struct{ next, serving uint32 }
}

var (
	drives      sharedDisk
	storeBusy   bool
	diskBuffers uintptr
)

func initDisk(d block.Device) block.Device {
	block := frames.Block()
	if block == 0 {
		panicText("no memory")
	}
	drives.Device, diskBuffers = d, direct(uintptr(block))
	return &drives
}

func (d *sharedDisk) begin() {
	if thisCPU().away {
		unlock()
	}
	acquire(&d.turn)
}

func (d *sharedDisk) end() {
	releaseLock(&d.turn)
	if thisCPU().away {
		lock()
	}
}

func (d *sharedDisk) Read(sector uint64, dst []byte) bool {
	d.begin()
	ok := d.Device.Read(sector, dst)
	d.end()
	return ok
}

func (d *sharedDisk) Write(sector uint64, src []byte) bool {
	d.begin()
	ok := d.Device.Write(sector, src)
	d.end()
	return ok
}

func (d *sharedDisk) Flush() bool {
	d.begin()
	ok := d.Device.Flush()
	d.end()
	return ok
}

// breathe lets another CPU have the kernel, which this one waits for.
func breathe() {
	unlock()
	pause()
	lock()
}

func lockStore() {
	for storeBusy {
		breathe()
	}
	storeBusy = true
}

func unlockStore() { storeBusy = false }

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

// holdVolume settles the volume of a process, if one has it open. The caller has
// storeBusy, and has it again afterwards. Nobody can open the volume then. A
// file that is held stays, since its process waits before it closes it or ends.
func holdVolume(index int) *volumeFile {
	for {
		f := openFile(index)
		if f == nil {
			return nil
		}
		unlockStore() // which requests may wait for
		if !f.held {
			f.settle()
			lockStore()
			return f
		}
		breathe()
		lockStore()
	}
}

// claim gives a volume a chunk of its own instead of one that clones have as
// well.
func (f *volumeFile) claim(offset uint64) fs.Result {
	f.settle()
	lockStore()
	c := thisCPU()
	c.away = true
	err := fs.OK
	if f.index != 0 && f.Valid(offset, block.SectorSize) && store.Shared(&f.Handle, offset) {
		err = store.Claim(&f.Handle, offset)
	}
	c.away = false
	unlockStore()
	f.held = false
	return err
}

// transfer copies whole sectors, and possibly fewer than wanted.
func (p *process) transfer(f *volumeFile, addr, size, offset uint64, write bool) uint64 {
	if size == 0 {
		return 0
	}
	if !write && offset >= f.Size() {
		return 0 // the end of the file
	}
	size = min(size, transferMax)
	if !f.Valid(offset, int(size)) {
		return invalid
	}
	access := uint64(vm.Write)
	if write {
		access = vm.Read
	}
	c := thisCPU()
	buffer := bytesOf(diskBuffers+uintptr(c.index)*block.MaxTransfer, block.MaxTransfer)
	for done := uint64(0); done < size; {
		for f.held {
			breathe()
		}
		n := min(size-done, block.MaxTransfer, fs.ChunkSize-(offset+done)%fs.ChunkSize)
		b := p.user(addr+done, n, access)
		if b == nil {
			return badAddress
		}
		if f.index == 0 || !f.Valid(offset+done, int(n)) {
			return badFD // closed by another thread, and maybe opened again
		}
		if write && store.Shared(&f.Handle, offset+done) {
			if err := f.claim(offset + done); err != fs.OK {
				return storeError(err)
			}
			continue
		}
		var err fs.Result
		f.requests++
		if write {
			copy(buffer, b)
			alone := !store.Settled(&f.Handle, offset+done)
			if alone {
				lockStore()
			}
			c.away = true
			err = store.Write(&f.Handle, offset+done, buffer[:n])
			c.away = false
			if alone {
				unlockStore()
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
			if b = p.user(addr+done, n, access); b == nil {
				return badAddress
			}
			copy(b, buffer)
		}
		done += n
	}
	return size
}

// sync makes what the volumes got durable.
func (p *process) sync() uint64 {
	c := thisCPU()
	lockStore()
	c.away = true
	err := store.Flush()
	c.away = false
	unlockStore()
	return storeError(err)
}

func bytesOf(addr, size uintptr) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(addr)), size)
}
