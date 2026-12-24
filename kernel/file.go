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

	nonblock     = 0x800
	closeOnExec  = 0x80000
	appendFile   = 0x400
	tooManyFiles = ^uint64(23) // EMFILE
)

// A descriptor belongs to one process. Duplicates and children share the
// open description, including the current offset and the nonblocking flag.
type fileDescriptor struct {
	file    *description
	cloexec bool
}

type description struct {
	refs, kind         int
	flags, pos         uint64
	id                 int    // socket number, console stream, or filesystem node
	owner              int    // stable open-description lock owner
	signalOwner        uint64 // f_owner_ex (type and PID)
	unix               *unixSocket
	recvTime, sendTime uint64                           // socket timeouts in counter ticks
	data               [len(auxiliaryVector{}) * 8]byte // a snapshot for /proc or /etc
	size               int
	pipe               *pipe
	image              *guestImage
	program            []byte
}

type application struct {
	images  [64]guestImage
	charged uint64
	scope   uint32
	refs    int
	files   [512]description
	locks   fs.FileLocks
	unix    [maxSockets]unixSocket
	auto    uint32
	epolls  [32]epollSet
	pipes   [128]pipe
	disk    *appDisk
	path    [64]byte
	pathLen int
	image   *guestImage
	program []byte
}

func (p *process) initFiles() bool {
	at := frames.Block()
	if at == 0 {
		return false
	}
	b := physicalMemory(at, uint64(unsafe.Sizeof(application{})))
	clear(b)
	p.app = (*application)(unsafe.Pointer(&b[0]))
	p.app.refs, p.app.scope = 1, uint32(p.pid)
	p.softFiles, p.hardFiles = volumeBase, volumeBase
	for i := range 3 {
		p.newFile(consoleFile, uint64(min(i, 1)), i)
	}
	return true
}

var _ [blockSize - unsafe.Sizeof(application{})]byte

func (p *process) freeFD(low uint64) uint64 {
	for fd := low; fd < p.softFiles; fd++ {
		if p.fds[fd].file == nil {
			return fd
		}
	}
	return tooManyFiles
}

func (p *process) newFile(kind int, flags uint64, id int) uint64 {
	fd := p.freeFD(0)
	if fd == tooManyFiles {
		return fd
	}
	for i := range p.app.files {
		f := &p.app.files[i]
		if f.refs == 0 {
			*f = description{refs: 1, kind: kind, flags: flags &^ closeOnExec, id: id, owner: -1 - i}
			p.fds[fd] = fileDescriptor{file: f, cloexec: flags&closeOnExec != 0}
			p.top = max(p.top, int(fd)+1)
			return fd
		}
	}
	return tooManyFiles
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
	for p.top != 0 && p.fds[p.top-1].file == nil {
		p.top--
	}
	p.closeDescription(f)
	return 0
}

// Any close on this inode drops the process's POSIX locks. Temporary
// references used by an in-flight syscall do not count as closes.
func (p *process) closeDescription(f *description) {
	if f.kind == regularFile && f.flags&pathOnly == 0 {
		p.app.locks.Release(f.id, int(p.pid))
	}
	p.dropFile(f)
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
				d.cloexec = true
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
	if f.kind == eventFile || f.kind == pipeFile || f.kind == socketFile {
		p.unwatch(f)
	}
	switch f.kind {
	case epollFile:
		p.app.epolls[f.id] = epollSet{}
	case regularFile, linkFile, socketNode, directoryFile:
		p.app.locks.Release(f.id, f.owner)
		p.app.locks.Release(-1-f.id, f.owner)
		p.releaseNode(f.id)
	case executableFile:
		if f.image != nil {
			f.image.release()
		}
	case socketFile:
		p.network.Close(f.id)
		if f.unix != nil && f.unix.node != 0 {
			p.releaseNode(f.unix.node)
		}
	case pipeFile:
		f.pipe.close(f)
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

func (p *process) closeFiles(exec bool) {
	if p.app == nil {
		return
	}
	for i := range p.threads[:p.threadEnd] {
		if t := &p.threads[i]; t.blocked != nil {
			p.dropFile(t.blocked)
			t.blocked = nil
		}
	}
	for i := range p.fds[:p.top] {
		if f := &p.fds[i]; f.file != nil && (!exec || f.cloexec) {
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
			if a.image != nil {
				a.image.release()
			}
			if a.disk != nil {
				a.disk.release()
			}
			releaseRun(uint64(uintptr(unsafe.Pointer(a))-directMap), 1)
		}
		p.app = nil
	}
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
		p.fds[target] = fileDescriptor{file: f, cloexec: cloexec}
		p.top = max(p.top, int(target)+1)
		if previous != nil {
			p.closeDescription(previous)
		}
	}
	return target
}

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
	case 1: // F_GETFD
		if p.fds[fd].cloexec {
			return 1
		}
	case 2:
		p.fds[fd].cloexec = arg&1 != 0
	case 3: // F_GETFL
		return f.flags
	case 4:
		const mutable = nonblock | appendFile
		f.flags = f.flags&^mutable | arg&mutable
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

func (p *process) fileIO(t *thread, fd, addr, count uint64, write bool) uint64 {
	f := p.file(fd)
	if f == nil || f.flags&pathOnly != 0 || write && f.flags&3 == 0 || !write && f.flags&3 == 1 {
		return badFD
	}
	switch f.kind {
	case socketFile:
		return p.socketIO(f, write, addr, count, 0, 0, 0)
	case eventFile:
		return p.event(f, addr, count, write)
	case consoleFile:
		if !write {
			return p.readConsole(t, addr, count)
		}
		return p.writeConsole(t, f.id, addr, count)
	case pipeFile:
		return p.pipeIO(t, fd, addr, count, write)
	}
	return p.fileAt(f, addr, count, f.pos, write, true)
}

// readv/writev may stop at a short transfer. UDP must be handled as one
// datagram, not as a series of writes.
func (p *process) vectorIO(t *thread, fd, addr, n, offset uint64, write, positioned bool) uint64 {
	if n > 1024 {
		return invalid
	}
	f := p.file(fd)
	if f == nil {
		return badFD
	}
	if positioned {
		if int64(offset) < 0 {
			return invalid
		}
		if f.kind == socketFile || f.kind == pipeFile || f.kind == consoleFile {
			return notSeekable
		}
	} else if f.kind == socketFile && !p.network.Stream(f.id) {
		return p.packetIO(f, write, addr, n, 0, 0)
	}
	// A disk operation may yield and another thread may reuse fd.
	// Pin the description for the entire vector.
	f.refs++
	result := p.vectorTransfer(t, f, fd, addr, n, offset, write, positioned)
	p.dropFile(f)
	return result
}

func (p *process) vectorTransfer(t *thread, f *description, fd, addr, n, offset uint64, write, positioned bool) uint64 {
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
		if positioned {
			result = p.fileAt(f, data, size, offset+done, write, false)
		} else if f.kind == regularFile {
			result = p.fileAt(f, data, size, f.pos, write, true)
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
