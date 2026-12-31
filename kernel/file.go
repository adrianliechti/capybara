//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

const (
	consoleFile = iota + 1
	socketFile
	eventFile
	epollFile
	infoFile
	nullFile
	zeroFile
	randomFile
	regularFile
	linkFile
	directoryFile
	pipeFile
	executableFile
	bundleFile
	socketNode // the filesystem name, distinct from the open socket
	kvmFile
	kvmVMFile
	kvmCPUFile
	kvmDeviceFile
	memoryFile // memfd_create
	ptyMaster
	ptySlave
	cardFile   // the screen, see card.go
	eventsFile // a keyboard, mouse or tablet, see input.go

	nonblock     = 0x800
	closeOnExec  = 0x80000
	appendFile   = 0x400
	tooManyFiles = ^uint64(23) // EMFILE
)

// A descriptor belongs to one process. Duplicates and children share the
// open description, including the current offset and the nonblocking flag.
type fileDescriptor struct {
	file    *description
	cloexec uint32 // aligned word for concurrent F_GETFD and F_SETFD
}

func newDescriptor(f *description, cloexec bool) fileDescriptor {
	d := fileDescriptor{file: f}
	if cloexec {
		d.cloexec = 1
	}
	return d
}

type description struct {
	refs, kind         int
	flags, pos         uint64
	id                 int    // socket number, console stream, or filesystem node
	owner              int    // stable open-description lock owner
	signalOwner        uint64 // f_owner_ex (type and PID)
	unix               *unixSocket
	reuseAddr          bool
	localOps           uint8 // successful transfers on a loopback TCP connection
	watchSet           uint8
	watchIndex         uint16
	watches            uint32                           // epoll interests in this open description
	recvTime, sendTime uint64                           // socket timeouts in counter ticks
	data               [len(auxiliaryVector{}) * 8]byte // a snapshot for /proc or /etc
	size               int
	pipe               *pipe
	image              *guestImage
	program            []byte
}

const (
	descriptionsPerPage = 8
	filePages           = (volumeBase + descriptionsPerPage - 1) / descriptionsPerPage
	applicationPages    = (int(unsafe.Sizeof(application{})) + pageMask) / pageSize
)

var _ [vm.BlockPages - applicationPages]byte
var _ [pageSize - unsafe.Sizeof(descriptionPage{})]byte

type descriptionPage [descriptionsPerPage]description

type application struct {
	// Start the pipe array on the page boundary so the hot fields of
	// adjacent pipes never share a 128-byte cache line.
	pipes      [128]pipe
	sources    fileSnapshots
	copies     forkRefs
	shared     [256]sharedMemory
	ptys       [maxPTYs]*pty
	nextKey    uint64
	charged    uint64
	scope      uint32
	refs       int
	files      [filePages]*descriptionPage
	firstFiles descriptionPage // includes stdin, stdout and stderr
	nextFile   int             // first possibly free description
	fileEnd    int             // high water mark for searching open descriptions
	locks      fs.FileLocks
	unix       [maxSockets]unixSocket
	control    [64]unixControl
	auto       uint32
	epolls     [32]epollSet
	disk       *appDisk
	path       [64]byte
	pathLen    int
	image      *guestImage
	program    []byte
}

func (p *process) initFiles() bool {
	p.app = (*application)(kernelPages(applicationPages))
	if p.app == nil {
		return false
	}
	p.app.files[0] = &p.app.firstFiles
	p.app.refs, p.app.scope = 1, uint32(p.pid)
	p.softFiles, p.hardFiles = volumeBase, volumeBase
	for i := range 3 {
		p.newFile(consoleFile, uint64(min(i, 1)), i)
	}
	return true
}

func (p *process) freeFD(low uint64) uint64 {
	for fd := max(low, p.firstFD); fd < p.softFiles; fd++ {
		if p.fds[fd].file == nil {
			if low <= p.firstFD {
				p.firstFD = fd
			}
			return fd
		}
	}
	return tooManyFiles
}

func (a *application) description(i int) *description {
	return &a.files[i/descriptionsPerPage][i%descriptionsPerPage]
}

// Keep open descriptions at stable addresses through dup, fork, epoll
// and descriptor passing. Only grow the table when its prefix fills.
func (p *process) freeFile() (int, uint64) {
	a := p.app
	for a.nextFile < a.fileEnd && a.description(a.nextFile).refs != 0 {
		a.nextFile++
	}
	if a.nextFile == volumeBase {
		return 0, tooManyFiles
	}
	page := &a.files[a.nextFile/descriptionsPerPage]
	if *page == nil {
		*page = (*descriptionPage)(a.tablePage(p.limit))
		if *page == nil {
			return 0, noMemory
		}
	}
	return a.nextFile, 0
}

func (p *process) newFile(kind int, flags uint64, id int) uint64 {
	fd := p.freeFD(0)
	if fd == tooManyFiles {
		return fd
	}
	i, err := p.freeFile()
	if err != 0 {
		return err
	}
	a := p.app
	f := a.description(i)
	*f = description{refs: 1, kind: kind, flags: flags &^ closeOnExec, id: id, owner: -1 - i}
	a.fileEnd = max(a.fileEnd, i+1)
	p.fds[fd] = newDescriptor(f, flags&closeOnExec != 0)
	p.top = max(p.top, int(fd)+1)
	return fd
}

func (p *process) file(fd uint64) *description {
	if fd >= uint64(p.top) {
		return nil
	}
	return p.fds[fd].file
}

func (p *process) kind(fd uint64) int {
	if f := p.file(fd); f != nil {
		return f.kind
	}
	return 0
}

func (p *process) closeFD(fd uint64) uint64 {
	f := p.file(fd)
	if f == nil {
		return badFD
	}
	p.fds[fd] = fileDescriptor{}
	p.firstFD = min(p.firstFD, fd)
	for p.top != 0 && p.fds[p.top-1].file == nil {
		p.top--
	}
	return p.closeDescription(f)
}

// Any close on this inode drops the process's POSIX locks. Temporary
// references used by an in-flight syscall do not count as closes.
func (p *process) closeDescription(f *description) uint64 {
	var err uint64
	if f.kind == regularFile && f.flags&pathOnly == 0 {
		p.app.locks.Release(f.id, int(p.pid))
		if d := p.app.disk; d != nil {
			err = d.syncFile(f.id)
		}
	}
	p.dropFile(f)
	return err
}

// close_range operates on ordinary descriptors. A process already owns
// its table, and all its threads share it.
func (p *process) closeRange(first, last, flags uint32) uint64 {
	const mark = 4 // CLOSE_RANGE_CLOEXEC
	if first > last || flags&^mark != 0 {
		return invalid
	}
	for i := first; i <= last && i < uint32(p.top); i++ {
		if d := &p.fds[i]; d.file != nil {
			if flags == mark {
				d.cloexec = 1
			} else {
				p.closeFD(uint64(i))
			}
		}
	}
	return 0
}

func (p *process) dropFile(f *description) {
	f.refs--
	if f.refs != 0 {
		return
	}
	p.app.nextFile = min(p.app.nextFile, -1-f.owner)
	if f.watches != 0 {
		p.unwatch(f)
	}
	switch f.kind {
	case kvmVMFile, kvmCPUFile, kvmDeviceFile:
		p.dropKVM(f)
	case epollFile:
		p.app.epolls[f.id].close(p.app)
	case regularFile, linkFile, socketNode, directoryFile:
		p.app.locks.Release(f.id, f.owner)
		p.app.locks.Release(-1-f.id, f.owner)
		p.releaseNode(f.id)
	case executableFile:
		if f.image != nil {
			f.image.release()
		}
	case socketFile:
		if f.unix != nil {
			p.closeUnix(f.id)
		} else {
			p.network.Close(f.id)
		}
	case pipeFile:
		f.pipe.close(f)
	case memoryFile:
		p.app.shared[f.id].release()
	case ptyMaster, ptySlave:
		if f.flags&pathOnly == 0 {
			p.closePTY(f)
		}
	case cardFile:
		if f.flags&pathOnly == 0 {
			cards.files[f.id].close()
		}
	}
}

func (p *process) releaseNode(id int) {
	if d := p.app.disk; id != 0 && d.orphan[id] && !p.inUse(id) {
		d.lock()
		// Acquiring the disk may yield. A rename can have finished
		// removing the entry and freed its slot in the meantime.
		if d.orphan[id] && !p.inUse(id) {
			d.discard(id)
		}
		d.unlock()
	}
}

func (p *process) releaseWait(t *thread) {
	blocked, src := t.blocked, t.source
	t.blocked, t.source = nil, nil
	if blocked != nil {
		p.dropFile(blocked)
	}
	if src != nil {
		p.dropFile(src)
	}
}

func (p *process) closeFiles(exec bool) {
	if p.app == nil {
		return
	}
	for i := range p.threads[:p.threadEnd] {
		p.releaseWait(&p.threads[i])
	}
	for i := range p.fds[:p.top] {
		if f := &p.fds[i]; f.file != nil && (!exec || f.cloexec != 0 || f.file.vmHandle()) {
			p.closeFD(uint64(i))
		}
	}
	if !exec {
		cwd := p.cwd
		p.cwd = 0
		p.releaseNode(cwd)
		a := p.app
		a.refs--
		if a.refs == 0 {
			a.sources.close(a)
			if p.hostShell() {
				for _, page := range p.host.paths {
					if page != nil {
						a.dropTablePage(unsafe.Pointer(page))
					}
				}
				releaseRun(uint64(uintptr(unsafe.Pointer(p.host))-directMap), 1)
			}
			if a.image != nil {
				a.image.release()
			}
			if a.disk != nil {
				a.disk.release()
			}
			for _, page := range a.files[1:] {
				if page == nil {
					break
				}
				a.dropTablePage(unsafe.Pointer(page))
			}
			freeKernelPages(unsafe.Pointer(a), applicationPages)
		}
		p.app = nil
	}
}

// These handles refer to the address space that created the VM.
func (f *description) vmHandle() bool {
	return f.kind == kvmVMFile || f.kind == kvmCPUFile || f.kind == kvmDeviceFile
}

func (p *process) dup(fd, target uint64, cloexec bool) uint64 {
	f := p.file(fd)
	if f == nil || target >= p.softFiles {
		return badFD
	}
	if target != fd {
		// Install atomically before a final close can wait for disk I/O.
		previous := p.file(target)
		f.refs++
		p.fds[target] = newDescriptor(f, cloexec)
		p.top = max(p.top, int(target)+1)
		if previous != nil {
			p.closeDescription(previous)
		}
	}
	return target
}

// The shared syscall path can read permissions while a different CPU
// changes status flags. Always read the entire aligned word on that path.
//
//go:noescape
func loadFileFlags(addr *uint64) uint64

//go:noescape
func storeFileFlags(addr *uint64, value uint64)

func (p *process) fcntl(t *thread, fd, cmd, arg uint64) uint64 {
	f := p.file(fd)
	if f == nil {
		if p.volume(fd) != nil {
			return 0
		}
		return badFD
	}
	switch cmd {
	case 0, 1030: // F_DUPFD, F_DUPFD_CLOEXEC
		if arg >= p.softFiles {
			return invalid
		}
		target := p.freeFD(arg)
		if target == tooManyFiles {
			return target
		}
		return p.dup(fd, target, cmd == 1030)
	case 1, 2: // F_GETFD, F_SETFD
		// Shared access keeps this slot alive. Concurrent callers
		// can only read or replace this one word. Dup, close, fork
		// and exec still take exclusive access to the table.
		flags := uintptr(unsafe.Pointer(&p.fds[fd].cloexec))
		if cmd == 1 {
			return uint64(load32(flags))
		}
		store32(flags, uint32(arg)&1)
	case 3: // F_GETFL
		return loadFileFlags(&f.flags)
	case 4: // F_SETFL
		// Publish the mutable bits together to every duplicate.
		// O_SYNC and O_DSYNC are fixed at open. FIONBIO and close
		// still take exclusive access.
		mutable := uint64(nonblock | appendFile)
		if f.kind == regularFile {
			mutable |= directFile
		}
		value := loadFileFlags(&f.flags)&^mutable | arg&mutable
		storeFileFlags(&f.flags, value)
	case 5, 6, 7, 36, 37, 38:
		return p.recordLock(t, f, cmd, arg)
	case 8, 9, 15, 16:
		return p.fileOwner(f, cmd, arg)
	case 1031, 1032: // F_SETPIPE_SZ, F_GETPIPE_SZ
		if f.kind != pipeFile {
			return badFD
		}
		if cmd == 1031 && arg > pageSize {
			return notPermitted
		}
		return pageSize
	case 1033, 1034: // F_ADD_SEALS, F_GET_SEALS
		return p.sealMemory(f, cmd, uint32(arg))
	default:
		return invalid
	}
	return 0
}

// The owner belongs to the open description, including across fork.
// Look up identifiers only inside this application, just as kill does.
func (p *process) fileOwner(f *description, cmd, arg uint64) uint64 {
	switch cmd {
	case 9: // F_GETOWN
		id := f.signalOwner >> 32
		if uint32(f.signalOwner) == 2 {
			return -id
		}
		return id
	case 16: // F_GETOWN_EX
		dst := p.words(arg, 1, vm.Write)
		if dst == nil {
			return badAddress
		}
		dst[0] = f.signalOwner
		return 0
	case 15: // F_SETOWN_EX
		src := p.words(arg, 1, vm.Read)
		if src == nil {
			return badAddress
		}
		arg = src[0]
	default: // F_SETOWN
		if int32(arg) < 0 {
			arg = -arg<<32 | 2
		} else {
			arg = arg<<32 | 1
		}
	}
	kind, id := uint32(arg), arg>>32
	if kind > 2 || int32(id) < 0 {
		return invalid
	}
	if id != 0 {
		var found bool
		for _, q := range processes {
			if q == nil || q.app != p.app || q.exited {
				continue
			}
			if kind == 0 {
				for i := range q.threads[:q.threadEnd] {
					if t := &q.threads[i]; t.status != unused && t.tid == id {
						found = true
					}
				}
			} else if kind == 1 && q.pid == id || kind == 2 && q.pgid == id {
				found = true
			}
		}
		if !found {
			return noProcess
		}
	}
	f.signalOwner = arg
	return 0
}

func (f *description) permitsIO(write bool) bool {
	if f == nil {
		return false
	}
	flags := loadFileFlags(&f.flags)
	return flags&pathOnly == 0 && (write && flags&3 != 0 || !write && flags&3 != 1)
}

// Avoid registering new shared readers for short-lived connections
// that do just one request and one response.
const localThreshold = 2

func (p *process) fileIO(t *thread, fd, addr, count uint64, write bool) uint64 {
	f := p.file(fd)
	if !f.permitsIO(write) {
		return badFD
	}
	switch f.kind {
	case socketFile:
		n := p.socketIO(f, write, addr, count, 0, 0, 0)
		if f.localOps == localThreshold {
			thisCPU().parallel = true
		} else if int64(n) > 0 && f.unix == nil && p.network.LoopbackPair(f.id) >= 0 {
			f.localOps++
		}
		return n
	case eventFile:
		return p.event(f, addr, count, write)
	case consoleFile:
		if !write {
			return p.readConsole(t, f, addr, count, false)
		}
		return p.writeConsole(t, f.id, addr, count)
	case ptyMaster:
		if write {
			return p.typePTY(f, addr, count)
		}
		return p.readPTY(f, addr, count)
	case ptySlave:
		if write {
			return p.writePTY(f, addr, count)
		}
		return p.readConsole(t, f, addr, count, false)
	case cardFile:
		if write {
			return invalid
		}
		return p.readCard(f, addr, count)
	case eventsFile:
		if write {
			return count // to a keyboard's lights
		}
		return p.readEvents(f, addr, count)
	case pipeFile:
		thisCPU().parallel = true
		return p.pipeIO(t, fd, addr, count, write)
	}
	return p.fileAt(f, addr, count, f.pos, write, true)
}

// readv/writev may stop at a short transfer. UDP must be handled as one
// datagram, not as a series of writes.
func (p *process) vectorIO(t *thread, fd, addr, n, offset, flags uint64, write, positioned bool) uint64 {
	if n > 1024 {
		return invalid
	}
	const rwfHiPri, rwfDSync, rwfSync, rwfAppend, rwfNoAppend = 1, 2, 4, 16, 32
	// Some libc versions implement pwritev with pwritev2 and
	// RWF_NOAPPEND. Raw volumes always use explicit sector offsets
	// and never append. Route both ABIs through the volume checks.
	if fd >= volumeBase && p.volume(fd) != nil {
		if !positioned || flags&^rwfNoAppend != 0 {
			return noOperation
		}
		if write {
			return p.volumeCall(70, fd, addr, n, offset)
		}
		return p.volumeCall(69, fd, addr, n, offset)
	}
	f := p.file(fd)
	if !f.permitsIO(write) {
		return badFD
	}
	// The disk drivers already poll for completion (RWF_HIPRI) and
	// every WFS2 commit flushes its data and metadata. Append overrides
	// apply only to this call, even on a shared open description.
	if flags&^(rwfHiPri|rwfDSync|rwfSync|rwfAppend|rwfNoAppend) != 0 || flags != 0 && f.kind != regularFile {
		return noOperation
	}
	if flags&rwfAppend != 0 && flags&rwfNoAppend != 0 {
		return invalid
	}
	atEnd := flags&rwfAppend != 0 || flags&rwfNoAppend == 0 && f.flags&appendFile != 0
	if positioned {
		if int64(offset) < 0 {
			return invalid
		}
		switch f.kind {
		case socketFile, pipeFile, consoleFile, ptyMaster, ptySlave, cardFile, eventsFile:
			return notSeekable
		}
	} else if (f.kind == consoleFile || f.kind == ptySlave) && !write {
		return p.readConsole(t, f, addr, n, true)
	} else if f.kind == socketFile && (f.unix != nil || !p.network.Stream(f.id)) {
		return p.packetIO(f, write, addr, n, 0, 0)
	}
	// A disk operation may yield and another thread may reuse fd.
	// Pin the description for the entire vector.
	f.refs++
	var result uint64
	if f.kind == regularFile {
		d := p.app.disk
		switch {
		case !write:
			d.lockRead(f.id)
			result = d.writeErr
		case flags&(rwfDSync|rwfSync) != 0:
			d.lock()
			result = d.writeErr
		default:
			result = p.lockWrite(f, addr, n, offset, true, !positioned, atEnd)
		}
	}
	if result == 0 {
		result = p.vectorTransfer(t, f, fd, addr, n, offset, write, positioned, atEnd)
	}
	if f.kind == regularFile {
		p.app.disk.unlock()
	}
	p.dropFile(f)
	return result
}

func (p *process) vectorTransfer(t *thread, f *description, fd, addr, n, offset uint64, write, positioned, atEnd bool) uint64 {
	if f.kind == regularFile && write && !atEnd && n > 1 {
		if result, ok := p.overwriteVector(f, addr, n, offset, !positioned); ok {
			return result
		}
	}
	done := uint64(0)
	for i := range n {
		v := p.words(addr+i*16, 2, vm.Read)
		if v == nil {
			if done == 0 {
				return badAddress
			}
			break
		}
		data, size := v[0], v[1]
		if size == 0 {
			continue
		}
		var result uint64
		if f.kind == regularFile {
			if done == transferMax {
				break
			}
			result = p.regularTransfer(f, data, min(size, transferMax-done), offset+done, write, !positioned, atEnd)
		} else if positioned {
			result = p.fileAt(f, data, size, offset+done, write, false)
		} else if f.kind == pipeFile && done != 0 {
			result = p.fileIO(nil, fd, data, size, write)
		} else {
			result = p.fileIO(t, fd, data, size, write)
		}
		if int64(result) < 0 {
			if done == 0 {
				return result
			}
			break
		}
		done += result
		if size != result {
			break
		}
	}
	return done
}
