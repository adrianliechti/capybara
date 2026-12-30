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
// configuration names, and each belongs to one process at a time. The names of
// volumes on a USB disk start with its own, see units.go.
const (
	volumeBase   = 4096 // ordinary descriptors end before raw volume handles
	transferMax  = 256 << 10
	notPermitted = ^uint64(0)
	inputOutput  = ^uint64(4)
	busy         = ^uint64(15)
	noSpace      = ^uint64(27)
	readOnlyFS   = ^uint64(29)
	noOperation  = ^uint64(94) // EOPNOTSUPP
)

// volumeStore has the volumes of a disk, and its files, since the larger ones
// are in the store too.
type volumeStore struct {
	fs.Store
	disk       block.Device
	files      *fs.Volume
	unit       *unit // nil for the main disk
	busy       bool
	pending    *writeWindow // earliest deadline, or nil
	windows    [4]writeWindow
	writeFrame uint64   // one shared block, zero while using the mount buffer
	used       []uint64 // for files that are larger than 64 KiB
	chunks     []uint32
	memory     [2]uint64 // of the files and of the store
	blocks     [2]int
}

var nextMountID uint64
var store *volumeStore // of the main disk

// All normal users, including volume clones, see a committed disk.
func (s *volumeStore) Lock() {
	s.acquire()
	s.commitWrites()
}

// Writeback and file-specific sync manage pending ranges themselves.
func (s *volumeStore) acquire() {
	for s.busy {
		breathe()
	}
	s.busy = true
}

func (s *volumeStore) Unlock() { s.busy = false }

type volumeFile struct {
	fs.Handle
	store    *volumeStore // nil for a whole disk
	unit     *unit        // the USB disk, or nil for the main one
	index    int          // in the store, plus one. Zero is free.
	chunks   uintptr
	pos      uint64 // lseek position. Sector transfers use explicit offsets.
	requests int    // under way without the kernel's lock
	held     bool   // a thread waits until there are none
	detached bool   // a removed disk owns the descriptor until its caller closes it
	copying  bool   // unpublished import or private export snapshot
}

// mountFiles returns what went wrong, or nothing.
func (s *volumeStore) mountFiles(d block.Device, files *fs.Volume) string {
	s.disk, s.files, files.Guard = d, files, s
	chunks := fs.StoreChunks(d.Sectors())
	const table = fs.Memory + uint64(unsafe.Sizeof(fs.NodeIDs{}))
	n := (table + uint64(chunks)*(fs.ExtendWords*8+4) + blockSize - 1) / blockSize
	at := frames.Run(int(n))
	if at == 0 {
		return "not enough memory"
	}
	s.memory[0], s.blocks[0] = at, int(n)
	memory := physicalMemory(at, n*blockSize)
	if chunks != 0 {
		words := unsafe.Pointer(&memory[table])
		s.used = unsafe.Slice((*uint64)(words), chunks*fs.ExtendWords)
		s.chunks = unsafe.Slice((*uint32)(unsafe.Add(words, chunks*fs.ExtendWords*8)), chunks)
	}
	if err := files.Mount(d, memory[:fs.Memory]); err != fs.OK {
		s.unmount()
		return err.String()
	}
	nextMountID++
	files.TrackNodes((*fs.NodeIDs)(unsafe.Pointer(&memory[fs.Memory])), nextMountID)
	files.SetClock(fileTime)
	if !files.UUID.Valid() && !files.ReadOnly() {
		// Pre-UUID media receive a persistent ID on their first writable mount.
		var seed [16]byte
		if randomBytes(seed[:]) {
			files.Identify(fs.NewUUID(seed), files.Label())
		}
	}
	return ""
}

func (l *eventLine) filesystem(files *fs.Volume) {
	l.text("WFS2 mounted")
	if files.ReadOnly() {
		l.text(" read-only")
		l.warning = true
	}
	if files.Damaged() {
		l.text(", files are missing because the disk is damaged")
		l.warning = true
	}
}

func (store *volumeStore) mount(line *eventLine) {
	disk := store.disk
	if disk == nil || disk.Sectors() < fs.StoreSectors {
		return
	}
	n := (fs.StoreMemory(fs.StoreChunks(disk.Sectors())) + blockSize - 1) / blockSize
	memory := frames.Run(n)
	if memory == 0 {
		line.text(", not enough memory for volumes")
		line.warning = true
		return
	}
	err := store.Mount(disk, physicalMemory(memory, uint64(n)*blockSize))
	if err != fs.OK {
		releaseRun(memory, n)
		if err != fs.Corrupt {
			line.text(", volumes: ")
			line.text(err.String())
			line.warning = true
		}
		return
	}
	// Only VirtIO has a batch-sized DMA buffer.
	store.BatchIO = disk == &drives && drives.Device == &virtioBlock
	store.memory[1], store.blocks[1] = memory, n
	if err := store.files.Extend(&store.Store, store.used, store.chunks); err != fs.OK {
		line.text(", no space for large files: ")
		line.text(err.String())
		line.warning = true
	}
	line.text(", volumes ")
	line.number(store.Total() >> 20)
	line.text(" MiB, free ")
	line.number(store.Free() >> 20)
}

// unmount also works if the disk is gone. Nobody has a volume open.
func (s *volumeStore) unmount() {
	s.files.Unmount()
	s.Unmount()
	for i := range s.memory {
		releaseRun(s.memory[i], s.blocks[i])
		s.blocks[i] = 0
	}
	for i := range images {
		if images[i].store == s {
			images[i].store = nil // running guests keep theirs
		}
	}
}

func releaseRun(at uint64, blocks int) {
	for i := range blocks {
		if !frames.ReleaseBlock(at + uint64(i)*blockSize) {
			panicText("released memory that is not in use")
		}
	}
}

// openFile returns the open file of a volume, if a process has one.
func openFile(store *volumeStore, index int) *volumeFile {
	_, file := store.holder(index)
	return file
}

// A native filesystem holds its volume until the last descendant exits.
func (store *volumeStore) holder(index int) (*process, *volumeFile) {
	for _, p := range processes {
		if p == nil {
			continue
		}
		if p.app != nil && p.app.disk != nil {
			if f := &p.app.disk.backing; f.store == store && f.index == index+1 {
				return p, f
			}
		}
		for i := range p.volumes {
			if f := &p.volumes[i]; f.store == store && f.index == index+1 {
				return p, f
			}
		}
	}
	return nil, nil
}

// openVolume returns noEntry for a path that is no volume's.
func (p *process) openVolume(path, flags uint64) uint64 {
	const prefix = uint64(len(guest.VolumePath))
	var name [guest.MaxVolumePath + 1]byte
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
	store, _ := storeOf(name[:n])
	if store == nil {
		return p.open(name[:n], flags) // a whole disk, or none
	}
	store.Lock()
	fd := p.open(name[:n], flags)
	store.Unlock()
	return fd
}

// A launcher can take time to start Linux and open its disks. Keep each
// named volume reserved from the moment its configuration is accepted,
// including between a close and a reopen. Aliases use the same store.
func (s *volumeStore) reserved(name []byte, except *process) *process {
	for _, q := range processes {
		if q == nil || q == except {
			continue
		}
		for i, disk := range q.config.Disks[:q.config.DiskCount] {
			if q.config.Mounts[i].Bind {
				continue
			}
			if other, vol := storeOf(disk); other == s && string(name) == string(vol) {
				return q
			}
		}
	}
	return nil
}

// findDisk returns what a name of a configuration stands for, or an error: a
// volume or, without a store, a whole disk. The caller has the lock.
func (p *process) findDisk(name []byte) (store *volumeStore, u *unit, index int, problem uint64) {
	if drive, whole := wholeUnit(name); whole {
		u = drive
		if u == nil || u.volume.Mounted() || u.media[0] != nil {
			return nil, nil, 0, noEntry
		}
		if u.reserved || u.user() != nil {
			return nil, nil, 0, busy
		}
		return nil, u, 0, 0
	}
	store, name = storeOf(name)
	if store == nil {
		return nil, nil, 0, noEntry
	}
	index, err := store.Find(name)
	if err != fs.OK {
		return nil, nil, 0, noEntry
	}
	if openFile(store, index) != nil || store.reserved(name, p) != nil {
		return nil, nil, 0, busy
	}
	return store, store.unit, index, 0
}

// diskProblem tells whether a guest could have the disk.
func (p *process) diskProblem(name []byte) uint64 {
	store, _ := storeOf(name)
	if store != nil {
		store.Lock()
	}
	_, _, _, problem := p.findDisk(name)
	if store != nil {
		store.Unlock()
	}
	return problem
}

func (p *process) open(name []byte, flags uint64) uint64 {
	store, unit, index, problem := p.findDisk(name)
	if problem != 0 {
		return problem
	}
	if store == nil && p.admin {
		return noEntry // the service only has to do with volumes
	}
	if store == nil && unit.ReadOnly() && flags&3 != 0 {
		return readOnlyFS
	}
	return p.openSlot(store, unit, index, false)
}

func (p *process) openSlot(store *volumeStore, unit *unit, index int, copying bool) uint64 {
	for i := range p.volumes {
		f := &p.volumes[i]
		if f.index != 0 || f.detached {
			continue
		}
		if store != nil {
			if f.chunks == 0 {
				if f.chunks = p.allocateBlock(); f.chunks == 0 {
					return noMemory
				}
			}
			table := unsafe.Slice((*uint32)(unsafe.Pointer(direct(f.chunks))), blockSize/4)
			if store.Open(&f.Handle, index, table) != fs.OK {
				return inputOutput
			}
		}
		f.store, f.unit, f.index, f.copying, f.pos = store, unit, index+1, copying, 0
		return volumeBase + uint64(i)
	}
	return ^uint64(23) // EMFILE
}

// copyVolume opens an unpublished volume for the SSH service, or publishes
// one it has finished writing. Closing the descriptor without publishing
// releases all the space, including when the service itself is stopped.
func (p *process) copyVolume(op, arg, size uint64) uint64 {
	if op == fs.CopyPublish {
		f := p.volume(arg)
		if f == nil || !f.copying || f.lost() {
			return badFD
		}
		f.settle()
		s := f.store
		s.Lock()
		c := thisCPU()
		c.away = true
		err := s.Publish(f.index - 1)
		c.away = false
		if err == fs.OK {
			f.copying = false
		}
		s.Unlock()
		f.held = false
		return fileError(err)
	}
	var path [guest.MaxVolumePath + 1]byte
	n, err := p.userString(arg, path[:])
	if err != 0 {
		return err
	}
	s, name := storeOf(path[:n])
	if s == nil || len(name) == 0 || !s.Mounted() {
		return noEntry
	}
	s.Lock()
	c := thisCPU()
	c.away = true
	index, result := -1, fs.BadName
	switch op {
	case fs.CopyDisk:
		if size > 0 && size <= 512<<30 {
			index, result = s.Stage(name, fs.DiskVolume, (size+fs.ChunkSize-1)&^(fs.ChunkSize-1))
		}
	case fs.CopyImage:
		if size > 0 && size <= elfLimit-elfBase {
			index, result = s.Stage(name, fs.ImageVolume, size)
		}
	case fs.CopySnapshot:
		var source int
		if source, result = s.Find(name); result == fs.OK {
			held := s.settled(source)
			index, result = s.Snapshot(name)
			if held != nil {
				held.held = false
			}
		}
	}
	fd := fileError(result)
	if result == fs.OK {
		fd = p.openSlot(s, s.unit, index, true)
		if int64(fd) < 0 {
			s.AbortCopy(index)
		}
	}
	c.away = false
	s.Unlock()
	return fd
}

// The caller has settled the file, so it cannot be detached while we wait.
func (f *volumeFile) abortCopy() {
	if f.index == 0 || !f.copying || f.lost() {
		return
	}
	s := f.store
	s.Lock()
	c := thisCPU()
	c.away = true
	s.AbortCopy(f.index - 1)
	c.away = false
	f.copying = false
	s.Unlock()
}

// whole tells whether it is a disk and not a volume.
func (f *volumeFile) whole() bool { return f.store == nil }

// lost tells whether the disk was pulled. Nothing starts to use it any more.
func (f *volumeFile) lost() bool { return f.unit != nil && f.unit.disk.Gone() }

func (f *volumeFile) Size() uint64 {
	if f.whole() {
		return f.unit.Sectors() * block.SectorSize
	}
	return f.Handle.Size()
}

func (f *volumeFile) Valid(offset uint64, size int) bool {
	if f.whole() {
		return offset%block.SectorSize == 0 && size > 0 && size%block.SectorSize == 0 &&
			offset <= f.Size() && uint64(size) <= f.Size()-offset
	}
	return f.Handle.Valid(offset, size)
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
		if f.whole() {
			return invalid
		}
		if a > f.Size() {
			return ^uint64(26) // EFBIG
		}
		if a == 0 {
			return p.shrink(f, true, 0, 0)
		}
		return 0
	case 47: // fallocate
		if a != 3 || f.whole() { // FALLOC_FL_KEEP_SIZE | FALLOC_FL_PUNCH_HOLE
			return noOperation
		}
		return p.shrink(f, false, b, c)
	case 62: // lseek. A raw disk has a fixed end.
		switch b {
		case 0:
		case 1:
			a += f.pos
		case 2:
			a += f.Size()
		default:
			return invalid
		}
		if a > f.Size() {
			return invalid
		}
		f.pos = a
		return a
	case 67, 68: // pread64, pwrite64
		return p.transfer(f, []uint64{a, b}, b, c, n == 68)
	case 69, 70: // preadv, pwritev
		if b == 0 {
			return 0
		}
		io := (*ioScratch)(unsafe.Pointer(diskBuffers + diskScratch))
		v := io.vectors[thisCPU().index][:]
		if b > uint64(len(v))/2 {
			return invalid
		}
		src := p.words(a, 2*b, vm.Read)
		if src == nil {
			return badAddress
		}
		v = v[:2*b]
		copy(v, src)
		size := uint64(0)
		for i := range b {
			length := v[2*i+1]
			if length > 1<<63-1-size {
				return invalid
			}
			size += length
		}
		return p.transfer(f, v, size, c, n == 70)
	case 82, 83: // fsync, fdatasync
		return f.sync()
	}
	return unsupported
}

// shrink gives back space of a volume, or all that it has.
func (p *process) shrink(f *volumeFile, all bool, offset, size uint64) uint64 {
	store := f.store
	f.settle()
	if f.lost() {
		f.held = false
		return inputOutput
	}
	store.Lock()
	c := thisCPU()
	c.away = true
	result := uint64(badFD)
	if f.index == 0 || f.store != store {
		// Another thread closed it, and may have opened something else.
	} else if all {
		result = storeError(store.Clear(&f.Handle))
	} else {
		result = p.punch(f, offset, size)
	}
	c.away = false
	store.Unlock()
	f.held = false
	return result
}

// punch frees whole chunks and clears what the range has of others.
func (p *process) punch(f *volumeFile, offset, size uint64) uint64 {
	if offset > f.Size() || size > f.Size()-offset || (offset|size)%block.SectorSize != 0 {
		return invalid
	}
	store := f.store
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

// guestImage holds a launcher or a snapshot of a private file. Large
// images use whole blocks. Small snapshots share a block with other pages.
type guestImage struct {
	account   *application
	store     *volumeStore
	id        uint32
	addr      uint64
	size      uint64
	allocated uint64
	users     int
}

var images [maxProcesses]guestImage

// A snapshot is immutable and already charged to the application. Borrow
// complete pages directly, including across fork. A short last page still
// needs a private zero-filled tail. Never borrow from an unrelated image.
func (img *guestImage) readOnlyPage(src []byte) uintptr {
	if img == nil || img.account == nil || len(src) != pageSize {
		return 0
	}
	page := uintptr(unsafe.Pointer(&src[0])) - directMap
	if page&pageMask != 0 || uint64(page) < img.addr || uint64(page)+pageSize > img.addr+img.size {
		return 0
	}
	return page
}

// loadImage reads a volume with a program, unless a running guest has it.
func loadImage(name []byte) *guestImage {
	store, name := storeOf(name)
	if store == nil {
		return nil
	}
	store.Lock()
	img := store.loadImage(name)
	store.Unlock()
	return img
}

func (store *volumeStore) loadImage(name []byte) *guestImage {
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
		if images[i].users != 0 && images[i].store == store && images[i].id == h.ID() {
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
	*img = guestImage{store: store, id: h.ID(), addr: addr, size: h.Size(), allocated: uint64(n) * blockSize, users: 1}
	showConsole() // this can take a minute on a slow card
	if store.Read(&h, 0, physicalMemory(addr, size)) != fs.OK {
		img.release()
		return nil
	}
	return img
}

var imageChunks [vm.MaxImageSize / fs.ChunkSize]uint32

func (img *guestImage) release() {
	if img.users--; img.users != 0 {
		return
	}
	if img.account != nil {
		img.account.charged -= img.allocated
	}
	if img.allocated >= blockSize {
		releaseRun(img.addr, int(img.allocated/blockSize))
		return
	}
	for offset := uint64(0); offset < img.allocated; offset += pageSize {
		if !frames.ReleasePage(img.addr + offset) {
			panicText("released an unused file page")
		}
	}
}

func volumeCommand(args []byte) {
	op, name, size, ok := words3(args)
	if !ok {
		op = []byte("?")
	}
	if len(op) == 0 {
		store.Lock()
		store.list(nil)
		store.Unlock()
		listUnitVolumes()
		return
	}
	manageVolume(op, name, size)
}

func manageVolume(op, name, size []byte) {
	store, name := storeOf(name)
	if store == nil {
		commandError("error: there is no such disk of Capybara\n")
		return
	}
	store.Lock()
	c := thisCPU()
	c.away = true
	store.manage(op, name, size)
	c.away = false
	store.Unlock()
}

func (store *volumeStore) manage(op, name, size []byte) {
	const usage = "usage: volume, volume format, volume create NAME MIB,\n" +
		"volume clone NAME NEW or volume rm NAME\n"
	created := name
	if string(op) == "clone" {
		if len(name) == 0 || len(size) == 0 {
			commandError(usage)
			return
		}
		var target *volumeStore
		if target, created = storeOf(size); target != store {
			commandError("error: a clone is on the same disk as the volume\n")
			return
		}
	}
	if store.unit == nil && op[0] == 'c' && guest.WholeDisk(created) != 0 {
		commandError("error: a whole disk has this name\n")
		return
	}
	err := fs.OK
	switch string(op) {
	case "format":
		if len(name) != 0 {
			commandError(usage)
			return
		}
		if store.Mounted() {
			commandError("error: there already are volumes\n")
			return
		}
		if store.files == nil || !store.files.Mounted() {
			err = fs.NoVolume
		} else if err = store.Format(store.disk); err == fs.OK {
			var line eventLine
			line.text("formatted")
			store.mount(&line)
			printBytes(line.data[:line.n])
			put('\n')
		}
	case "create":
		mib := parseNumber(size, 1<<20)
		if mib == 0 || mib > blockSize/4 { // see volumeFile.chunks
			commandError("error: size must be 1 to 524288 MiB\n")
			return
		}
		err = store.Create(name, fs.DiskVolume, mib<<20)
	case "clone":
		err = store.clone(name, created)
	case "rm":
		if len(name) == 0 || len(size) != 0 {
			commandError(usage)
			return
		}
		var index int
		if index, err = store.Find(name); err == fs.OK {
			if openFile(store, index) != nil || store.reserved(name, nil) != nil {
				commandError("error: volume is in use\n")
				return
			}
			err = store.Remove(name)
		}
	default:
		commandError(usage)
		return
	}
	if err != fs.OK {
		commandError("error: ")
		printText(err.String())
		put('\n')
	}
}

// clone may copy the disk of a guest that runs. It holds off the guest's
// requests for a moment, so that the clone has all that the guest wrote before,
// as after a loss of power.
func (store *volumeStore) clone(name, clone []byte) fs.Result {
	index, err := store.Find(name)
	if err != fs.OK {
		return err
	}
	f := store.settled(index)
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

// list has the name of the disk before those of its volumes.
func (store *volumeStore) list(disk []byte) {
	if !store.Mounted() {
		if disk == nil {
			printText("no volumes, see volume format\n")
		}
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
				if disk != nil {
					printBytes(disk)
					printText("  ")
				}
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
		printBytes(disk)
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
	if disk != nil {
		printBytes(disk)
		printText("  ")
	}
	printNumber(store.Free() >> 20)
	printText(" of ")
	printNumber(store.Total() >> 20)
	printText(" MiB\n")
}
