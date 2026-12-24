//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/vm"
)

// Volumes are the disks of guests. A process only finds those that its
// configuration names, and each belongs to one process at a time.
const (
	volumeBase   = 200 // file descriptors
	transferMax  = 256 << 10
	notPermitted = ^uint64(0)
	inputOutput  = ^uint64(4)
	busy         = ^uint64(15)
	noSpace      = ^uint64(27)
	readOnlyFS   = ^uint64(29)
	noOperation  = ^uint64(94) // EOPNOTSUPP
)

var store fs.Store

type volumeFile struct {
	fs.Handle
	index    int // in the store, plus one. Zero is free.
	chunks   uintptr
	requests int  // under way without the kernel's lock
	held     bool // a thread waits until there are none
}

func mountStore() {
	if disk == nil || disk.Sectors() < fs.StoreSectors {
		return
	}
	n := (fs.StoreMemory(fs.StoreChunks(disk.Sectors())) + blockSize - 1) / blockSize
	memory := frames.Run(n)
	if memory == 0 {
		return
	}
	err := store.Mount(disk, physicalMemory(memory, uint64(n)*blockSize))
	if err != fs.OK {
		for i := range n {
			frames.ReleaseBlock(memory + uint64(i)*blockSize)
		}
		if err != fs.Corrupt {
			printText(", volumes: ")
			printText(err.String())
		}
		return
	}
	if err := volume.Extend(&store, largeFiles.used, largeFiles.chunks); err != fs.OK {
		printText(", no space for large files: ")
		printText(err.String())
	}
	printText(", volumes ")
	printNumber(store.Total() >> 20)
	printText(" MiB, free ")
	printNumber(store.Free() >> 20)
}

// openFile returns the open file of a volume, if a process has one.
func openFile(index int) *volumeFile {
	for _, p := range processes {
		if p == nil {
			continue
		}
		for i := range p.volumes {
			if p.volumes[i].index == index+1 {
				return &p.volumes[i]
			}
		}
	}
	return nil
}

func (p *process) openVolume(path uint64) uint64 {
	lockStore()
	fd := p.findVolume(path)
	unlockStore()
	return fd
}

func (p *process) findVolume(path uint64) uint64 {
	const prefix = uint64(len(guest.VolumePath))
	var name [fs.MaxVolumeName + 1]byte
	head := p.user(path, prefix, vm.Read)
	if head == nil || string(head) != guest.VolumePath {
		return noEntry
	}
	n := 0
	for ; ; n++ {
		b := p.user(path+prefix+uint64(n), 1, vm.Read)
		if b == nil || n == len(name) {
			return noEntry
		}
		if b[0] == 0 {
			break
		}
		name[n] = b[0]
	}
	if !p.admin && !p.config.HasDisk(name[:n]) {
		return ^uint64(12) // EACCES
	}
	index, err := store.Find(name[:n])
	if err != fs.OK {
		return noEntry
	}
	if openFile(index) != nil {
		return busy
	}
	for i := range p.volumes {
		f := &p.volumes[i]
		if f.index != 0 {
			continue
		}
		if f.chunks == 0 {
			if f.chunks = p.allocateBlock(); f.chunks == 0 {
				return noMemory
			}
		}
		table := unsafe.Slice((*uint32)(unsafe.Pointer(direct(f.chunks))), blockSize/4)
		if store.Open(&f.Handle, index, table) != fs.OK {
			return inputOutput
		}
		f.index = index + 1
		return volumeBase + uint64(i)
	}
	return ^uint64(23) // EMFILE
}

func (p *process) volume(fd uint64) *volumeFile {
	if i := fd - volumeBase; fd >= volumeBase && i < uint64(len(p.volumes)) && p.volumes[i].index != 0 {
		return &p.volumes[i]
	}
	return nil
}

func storeError(err fs.Result) uint64 {
	switch err {
	case fs.OK:
		return 0
	case fs.Full, fs.NoSpace:
		return noSpace
	case fs.ReadOnly:
		return readOnlyFS
	}
	return inputOutput
}

// volumeCall serves the calls that only volumes support.
func (p *process) volumeCall(n, fd, a, b, c uint64) uint64 {
	f := p.volume(fd)
	if f == nil {
		return badFD
	}
	switch n {
	case 46: // ftruncate. A volume keeps its size.
		if a > f.Size() {
			return ^uint64(26) // EFBIG
		}
		if a == 0 {
			return p.shrink(f, true, 0, 0)
		}
		return 0
	case 47: // fallocate
		if a != 3 { // FALLOC_FL_KEEP_SIZE | FALLOC_FL_PUNCH_HOLE
			return noOperation
		}
		return p.shrink(f, false, b, c)
	case 67, 68: // pread64, pwrite64
		return p.transfer(f, a, b, c, n == 68)
	case 69, 70: // preadv, pwritev
		if b > 1024 {
			return invalid
		}
		done := uint64(0)
		for i := range b {
			v := p.words(a+i*16, 2, vm.Read)
			if v == nil {
				return badAddress
			}
			size := v[1]
			count := p.transfer(f, v[0], size, c+done, n == 70)
			if int64(count) < 0 {
				if done != 0 {
					break
				}
				return count
			}
			done += count
			if count != size || done >= transferMax {
				break
			}
		}
		return done
	case 82, 83: // fsync, fdatasync
		return p.sync()
	}
	return unsupported
}

var zeros [block.MaxTransfer]byte

// shrink gives back space of a volume, or all that it has.
func (p *process) shrink(f *volumeFile, all bool, offset, size uint64) uint64 {
	f.settle()
	lockStore()
	c := thisCPU()
	c.away = true
	result := uint64(badFD)
	if f.index == 0 {
		// Another thread closed it.
	} else if all {
		result = storeError(store.Clear(&f.Handle))
	} else {
		result = p.punch(f, offset, size)
	}
	c.away = false
	unlockStore()
	f.held = false
	return result
}

// punch frees whole chunks and clears what the range has of others.
func (p *process) punch(f *volumeFile, offset, size uint64) uint64 {
	if offset > f.Size() || size > f.Size()-offset || (offset|size)%block.SectorSize != 0 {
		return invalid
	}
	end := offset + size
	first := (offset + fs.ChunkSize - 1) &^ (fs.ChunkSize - 1)
	last := end &^ (fs.ChunkSize - 1)
	if first < last {
		if err := store.Discard(&f.Handle, first, last-first); err != fs.OK {
			return storeError(err)
		}
	} else if size != 0 && (store.Shared(&f.Handle, offset) || store.Shared(&f.Handle, end-1)) {
		// Zeros would need a copy of the chunk, and this is to free space.
		// Roomette keeps the data then, or writes the zeros by itself.
		return busy
	} else {
		first, last = end, end
	}
	for _, part := range [...][2]uint64{{offset, first}, {last, end}} {
		for at := part[0]; at < part[1]; {
			n := min(part[1]-at, block.MaxTransfer)
			if store.Mapped(&f.Handle, at) || store.Mapped(&f.Handle, at+n-1) {
				if err := store.Write(&f.Handle, at, zeros[:n]); err != fs.OK {
					return storeError(err)
				}
			}
			at += n
		}
	}
	return 0
}

// guestImage is a launcher in RAM, for all processes that run it.
type guestImage struct {
	id     uint32
	addr   uint64
	size   uint64
	blocks int
	users  int
}

var images [maxProcesses]guestImage

// loadImage reads a volume with a program, unless a running guest has it.
func loadImage(name []byte) *guestImage {
	index, err := store.Find(name)
	if err != fs.OK {
		return nil
	}
	if _, kind, _, _ := store.Volume(index); kind != fs.ImageVolume {
		return nil
	}
	var h fs.Handle
	if store.Open(&h, index, imageChunks[:]) != fs.OK {
		return nil
	}
	var img *guestImage
	for i := range images {
		if images[i].users != 0 && images[i].id == h.ID() {
			images[i].users++
			return &images[i]
		}
		if images[i].users == 0 {
			img = &images[i]
		}
	}
	size := (h.Size() + block.SectorSize - 1) &^ (block.SectorSize - 1)
	n := int((size + blockSize - 1) / blockSize)
	addr := frames.Run(n)
	if addr == 0 {
		return nil
	}
	*img = guestImage{id: h.ID(), addr: addr, size: h.Size(), blocks: n, users: 1}
	if store.Read(&h, 0, physicalMemory(addr, size)) != fs.OK {
		img.release()
		return nil
	}
	return img
}

var imageChunks [1024]uint32 // images of up to 1 GiB

func (img *guestImage) release() {
	if img.users--; img.users != 0 {
		return
	}
	for i := range img.blocks {
		if !frames.ReleaseBlock(img.addr + uint64(i)*blockSize) {
			panicText("released an image that is not in use")
		}
	}
}

func volumeCommand(args []byte) {
	lockStore()
	c := thisCPU()
	c.away = true
	manageVolumes(args)
	c.away = false
	unlockStore()
}

func manageVolumes(args []byte) {
	const usage = "usage: volume, volume format, volume create NAME MIB, volume create-image NAME BYTES,\n" +
		"volume clone NAME NEW or volume rm NAME\n"
	op, name, size, ok := words3(args)
	if !ok {
		printText(usage)
		return
	}
	err := fs.OK
	switch string(op) {
	case "":
		listVolumes()
		return
	case "format":
		if len(name) != 0 {
			printText(usage)
			return
		}
		if store.Mounted() {
			printText("error: there already are volumes\n")
			return
		}
		if !volume.Mounted() {
			err = fs.NoVolume
		} else if err = store.Format(disk); err == fs.OK {
			printText("formatted")
			mountStore()
			put('\n')
		}
	case "create-image": // the service writes it next
		bytes := parseNumber(size, elfLimit-elfBase)
		if bytes == 0 {
			printText("error: an image has up to 288 MiB\n")
			return
		}
		err = store.Create(name, fs.ImageVolume, bytes)
	case "create":
		mib := parseNumber(size, 1<<20)
		if mib == 0 || mib > blockSize/4 { // see volumeFile.chunks
			printText("error: size must be 1 to 524288 MiB\n")
			return
		}
		err = store.Create(name, fs.DiskVolume, mib<<20)
	case "clone":
		if len(size) == 0 {
			printText(usage)
			return
		}
		err = cloneVolume(name, size)
	case "rm":
		if len(name) == 0 || len(size) != 0 {
			printText(usage)
			return
		}
		var index int
		if index, err = store.Find(name); err == fs.OK {
			if openFile(index) != nil {
				printText("error: volume is in use\n")
				return
			}
			err = store.Remove(name)
		}
	default:
		printText(usage)
		return
	}
	if err != fs.OK {
		printText("error: ")
		printText(err.String())
		put('\n')
	}
}

// cloneVolume may copy the disk of a guest that runs. It holds off the
// guest's requests for a moment, so that the clone has all that the guest wrote
// before, as after a loss of power.
func cloneVolume(name, clone []byte) fs.Result {
	index, err := store.Find(name)
	if err != fs.OK {
		return err
	}
	f := holdVolume(index)
	err = store.Clone(name, clone)
	if f != nil {
		f.held = false
	}
	return err
}

// parseNumber returns zero for anything but a number up to limit.
func parseNumber(b []byte, limit uint64) uint64 {
	n := uint64(0)
	for _, ch := range b {
		if ch < '0' || ch > '9' {
			return 0
		}
		if n = n*10 + uint64(ch-'0'); n > limit {
			return 0
		}
	}
	return n
}

func listVolumes() {
	if !store.Mounted() {
		printText("no volumes, see volume format\n")
		return
	}
	for i := range fs.MaxVolumes {
		name, kind, size, used := store.Volume(i)
		if name == nil {
			continue
		}
		if kind == fs.FilesVolume {
			if used != 0 {
				printText("files  ")
				printNumber(used >> 20)
				printText(" MiB used by large files\n")
			}
			continue
		}
		if kind == fs.ImageVolume {
			printText("image  ")
		} else {
			printText("disk   ")
		}
		for _, ch := range name {
			put(ch)
		}
		printText("  ")
		printNumber((size + 1<<20 - 1) >> 20)
		printText(" MiB, ")
		printNumber(used >> 20)
		printText(" used")
		if common := store.Common(i); common != 0 {
			printText(", ")
			printNumber(common >> 20)
			printText(" of it shared")
		}
		put('\n')
	}
	printText("free   ")
	printNumber(store.Free() >> 20)
	printText(" of ")
	printNumber(store.Total() >> 20)
	printText(" MiB\n")
}
