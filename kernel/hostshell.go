//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

// All members of one host shell family run on CPU 0, like the management
// service. They share open descriptions, a terminal and a bounded output
// queue. The working directory belongs to each individual process.
const pathsPerPage = 4

var _ [pageSize - pathsPerPage*unsafe.Sizeof(hostRef{})]byte

type hostSession struct {
	owner      uint64 // PID of sshd, or zero on the physical console
	tty, eof   bool
	returnHome bool // local Zsh accepted input and may return to the overview
	list       [fs.MaxFiles + 6]fs.HostEntry
	inodes     [fs.MaxFiles + 6]uint64
	paths      [(volumeBase + pathsPerPage - 1) / pathsPerPage]*[pathsPerPage]hostRef
	tables     [8]largeMountTable
	out        [lenOutput]byte
	stderr     [lenOutput / 64]uint64
	head, tail uint64
}

const lenOutput = 128 << 10

var _ [blockSize - unsafe.Sizeof(hostSession{})]byte

// Reserve the slot before a create or truncate can change the filesystem.
// The host shell family runs only on CPU 0.
func (p *process) reserveHostPath() uint64 {
	i, err := p.freeFile()
	if err != 0 {
		return err
	}
	page := &p.host.paths[i/pathsPerPage]
	if *page == nil {
		*page = (*[pathsPerPage]hostRef)(p.app.tablePage(p.limit))
		if *page == nil {
			return noMemory
		}
	}
	return 0
}

func (s *hostSession) ref(i int) *hostRef {
	return &s.paths[i/pathsPerPage][i%pathsPerPage]
}

func (p *process) initHost(tty bool) bool {
	at := frames.Block()
	if at == 0 {
		return false
	}
	b := physicalMemory(at, uint64(unsafe.Sizeof(hostSession{})))
	clear(b)
	p.host = (*hostSession)(unsafe.Pointer(&b[0]))
	p.host.tty = tty
	p.hostCwd.set([]byte("/"))
	return true
}

func (p *process) hostSystem() bool {
	return p.hostShell() && string(p.programPath[:p.programLen]) == "/bin/system"
}

func (p *process) hostLauncher() bool {
	if p.hostShell() {
		switch string(p.programPath[:p.programLen]) {
		case "/bin/mola", "/bin/timmy":
			return true
		}
	}
	return false
}

// A foreground launcher owns only its own guest's console. Keep the link
// by PID, independent of the shell's terminal and of reusable guest slots.
func (p *process) streamToLauncher() bool {
	if caller == nil || !caller.hostLauncher() {
		return false
	}
	caller.guestPID, p.streaming = p.pid, true
	return true
}

// An application never outlives the owning SSH channel. The scheduler reaps
// sessions on sshd shutdown, including an in-flight 'system ssh off' caller.
func (p *process) stopShells() {
	for _, q := range processes {
		if q != nil && q.hostShell() && q.host.owner == p.pid {
			q.exited, q.silent = true, true
		}
	}
}

func (p *process) closeFamily() {
	for _, q := range processes {
		if q != nil && q != p && q.app == p.app {
			q.exited = true
			q.remove()
		}
	}
}

func (s *hostSession) room() int { return len(s.out) - int(s.tail-s.head) }
func (s *hostSession) emit(ch byte, errout bool) {
	i := s.tail % uint64(len(s.out))
	mask := uint64(1) << (i % 64)
	if errout {
		s.stderr[i/64] |= mask
	} else {
		s.stderr[i/64] &^= mask
	}
	s.out[i] = ch
	s.tail++
}

// Partial writes and a blocking descriptor wait put backpressure on a slow
// SSH client. A large redirected stream can never overwrite unread bytes.
func (p *process) writeHost(stream int, data []byte) uint64 {
	s := p.host
	if len(data) == 0 {
		return 0
	}
	n := s.room() / 2
	if n == 0 {
		return again
	}
	crlf := s.tty && p.terminal().input.CRLF()
	data = data[:min(len(data), n)]
	for _, ch := range data {
		if crlf && ch == '\n' {
			s.emit('\r', false)
		}
		s.emit(ch, !s.tty && stream == 2)
	}
	if s.room() < 2 {
		thisCPU().yield = true
	}
	return uint64(len(data))
}

func (s *hostSession) drain(dst []byte) (int, uint64) {
	n, stream := 0, uint64(0)
	for s.head < s.tail && n < len(dst) {
		i := s.head % uint64(len(s.out))
		next := s.stderr[i/64] >> (i % 64) & 1
		if n != 0 && stream != next {
			break
		}
		dst[n], stream = s.out[i], next
		n++
		s.head++
	}
	return n, stream
}

const (
	shellStart = iota
	shellInput
	shellOutput
	shellEOF
	shellResize
	shellClose
)

func (p *process) shellControl(t *thread) uint64 {
	x := &t.x
	op, id, ptr, size, flags := x[1], x[2], x[3], x[4], x[5]
	if op == shellStart {
		if !hasHostShell() {
			return unsupported
		}
		var command [16 << 10]byte
		if size > uint64(len(command)) {
			return argumentListTooLong
		}
		var arg []byte
		if flags&2 != 0 {
			b := p.user(ptr, size, vm.Read)
			if b == nil && size != 0 {
				return badAddress
			}
			for _, ch := range b {
				if ch == 0 {
					return invalid
				}
			}
			arg = command[:copy(command[:], b)]
		}
		mode := []byte("script")
		if flags&1 != 0 {
			mode = []byte("terminal")
		}
		q := launch([]byte("zsh"), []byte("guest=native image=zsh"), mode, arg)
		p.activate()
		if q == nil {
			return noMemory
		}
		q.host.owner = p.pid
		q.setWindow(flags >> 16)
		return q.pid
	}
	var q *process
	for _, v := range processes {
		if v != nil && v.pid == id && v.parent == 0 && v.host != nil && v.host.owner == p.pid {
			q = v
			break
		}
	}
	if q == nil {
		return noProcess
	}
	s := q.host
	switch op {
	case shellInput:
		if s.eof || q.exited {
			return brokenPipe
		}
		b := p.user(ptr, min(size, q.input.Space()), vm.Read)
		if b == nil && size != 0 && q.input.Space() > 0 {
			return badAddress
		}
		for i, ch := range b {
			// Even canonical erase-line echo fits without truncation.
			if s.tty && s.room() < 32<<10 {
				return uint64(i)
			}
			q.consoleByte(ch)
		}
		q.kick()
		return uint64(len(b))
	case shellOutput:
		b := p.user(ptr, size, vm.Write)
		if b == nil {
			return badAddress
		}
		n, stream := s.drain(b)
		if n == 0 && q.exited {
			code := q.exitCode
			if q.termSignal != 0 {
				code = 128 + q.termSignal
			}
			stream = ^(code & 255)
		}
		t.second(stream)
		return uint64(n)
	case shellEOF:
		s.eof = true
		q.kick()
	case shellResize:
		q.setWindow(flags)
	case shellClose:
		q.exited = true
		q.remove()
		p.activate()
	default:
		return invalid
	}
	return 0
}

func (p *process) setWindow(size uint64) {
	rows, cols := uint16(size>>16), uint16(size)
	if rows != 0 && cols != 0 && (rows != p.window[0] || cols != p.window[1]) {
		p.window[0], p.window[1] = rows, cols
		if p.host.tty {
			p.consoleSignal(28)
		}
	}
}
