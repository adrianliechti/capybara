//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/vm"
)

const (
	notTTY = ^uint64(24) // ENOTTY

	maxPTYs   = 32
	ptyPath   = "/dev/pts/"
	ptyPages  = 4
	ptyOutput = 7 << 10
)

var _ [ptyPages*pageSize - unsafe.Sizeof(pty{})]byte

// A pseudo-terminal. A terminal emulator holds the master, and the shell
// has the slave as its terminal. What the master writes passes the line
// discipline, what the slave writes waits in a ring.
type pty struct {
	tty
	sid        uint64 // the session it controls
	master     bool
	locked     bool
	opened     bool // the slave, at least once
	slaves     int  // open descriptions
	head, tail uint64
	output     [ptyOutput]byte
}

func (q *pty) pending() uint64 { return q.tail - q.head }
func (q *pty) room() uint64    { return ptyOutput - q.pending() }

func (q *pty) put(ch byte) {
	if ch == '\n' && q.input.CRLF() && q.room() > 1 {
		q.output[q.tail%ptyOutput] = '\r'
		q.tail++
	}
	if q.room() != 0 {
		q.output[q.tail%ptyOutput] = ch
		q.tail++
	}
}

// Programs find these directories even where the volume lacks them.
func deviceDir(path []byte) bool {
	switch string(path) {
	case "/dev/pts", "/dev/dri", "/dev/input":
		return true
	}
	return false
}

func (p *process) findPTY(path []byte, f *description) bool {
	if len(path) <= len(ptyPath) || string(path[:len(ptyPath)]) != ptyPath {
		return false
	}
	name := path[len(ptyPath):]
	n := parseNumber(name, maxPTYs-1)
	if (n == 0 || name[0] == '0') && string(name) != "0" || p.app.ptys[n] == nil {
		return false
	}
	f.kind, f.id = ptySlave, int(n)
	return true
}

// controlling returns the terminal of this session, or -1.
func (p *process) controlling() int {
	for i, q := range p.app.ptys {
		if q != nil && q.sid == p.sid {
			return i
		}
	}
	return -1
}

// openPTY makes a new pair for /dev/ptmx, or opens the slave of one.
func (p *process) openPTY(id int, flags uint64) uint64 {
	const noCTTY = 0x100
	if id >= 0 {
		q := p.app.ptys[id]
		if q.locked || !q.master {
			return inputOutput
		}
		fd := p.newFile(ptySlave, flags&^noCTTY, id)
		if int64(fd) < 0 {
			return fd
		}
		q.slaves++
		q.opened = true
		if flags&noCTTY == 0 && q.sid == 0 && p.sid == p.pid && p.controlling() < 0 && p.terminal().sid != p.sid {
			q.sid, q.ttyGroup = p.sid, p.pgid
		}
		return fd
	}
	for i := range p.app.ptys {
		if p.app.ptys[i] != nil {
			continue
		}
		if p.app.charged+ptyPages*pageSize > p.limit {
			return noMemory
		}
		q := (*pty)(kernelPages(ptyPages))
		if q == nil {
			return noMemory
		}
		fd := p.newFile(ptyMaster, flags&^noCTTY, i)
		if int64(fd) < 0 {
			freeKernelPages(unsafe.Pointer(q), ptyPages)
			return fd
		}
		q.input.Init(true)
		q.master, q.locked = true, true
		p.app.ptys[i] = q
		p.app.charged += ptyPages * pageSize
		return fd
	}
	return ^uint64(27) // ENOSPC
}

func (p *process) closePTY(f *description) {
	q := p.app.ptys[f.id]
	if f.kind == ptyMaster {
		q.master = false
		p.hangup(q)
	} else {
		q.slaves--
	}
	if q.master || q.slaves != 0 {
		p.ptyChanged(f.id)
		return
	}
	p.app.ptys[f.id] = nil
	p.app.charged -= ptyPages * pageSize
	freeKernelPages(unsafe.Pointer(q), ptyPages)
}

// The window is closed, or the shell has ended. The programs still in
// the foreground learn it from a signal, even if they are stopped.
func (p *process) hangup(q *pty) {
	const sigHup = 1
	sid, group := q.sid, q.ttyGroup
	q.sid, q.ttyGroup = 0, 0
	if sid == 0 {
		return
	}
	if leader := byPID(sid); leader != nil && leader.app == p.app && leader.pgid != group {
		leader.queueSignal(nil, sigHup, signalInfo{code: 128})
		leader.queueSignal(nil, sigCont, signalInfo{code: 128})
	}
	if group != 0 {
		p.groupSignal(group, sigHup)
		p.groupSignal(group, sigCont)
	}
}

// leaveTerminal ends the session of a leader that exits.
func (p *process) leaveTerminal() {
	if p.app != nil && p.sid == p.pid {
		if i := p.controlling(); i >= 0 {
			p.hangup(p.app.ptys[i])
		}
	}
}

func (p *process) ptyEvents(f *description) uint32 {
	q := p.app.ptys[f.id]
	var ready uint32
	if f.kind == ptyMaster {
		if q.pending() != 0 {
			ready |= netstack.Readable
		}
		if q.opened && q.slaves == 0 {
			ready |= netstack.Hangup
		}
		if q.input.Space() != 0 {
			ready |= netstack.Writable
		}
		return ready
	}
	if !q.master {
		return netstack.Readable | netstack.Writable | netstack.Hangup | netstack.Error
	}
	if q.input.Readable() {
		ready |= netstack.Readable
	}
	if q.room() > 1 {
		ready |= netstack.Writable
	}
	return ready
}

// ptyChanged follows every transfer. It records falling edges for epoll
// and has the CPUs look at the processes that may wait for the other end.
func (p *process) ptyChanged(id int) {
	for i := range p.app.fileEnd {
		if f := p.app.description(i); f.watches != 0 && f.id == id && (f.kind == ptyMaster || f.kind == ptySlave) {
			p.settle(f)
		}
	}
	p.wakeFamily()
}

func (p *process) wakeFamily() {
	p.app.wake()
	if p.exited {
		return // its memory may be gone, and nobody waits there
	}
	for i := range p.threads[:p.threadEnd] {
		p.wakePoll(&p.threads[i])
	}
}

// wake has the CPUs look at what the processes wait for.
func (a *application) wake() {
	for _, q := range processes {
		if q != nil && q.app == a && !q.exited && q.waitsForInput() {
			q.kick()
		}
	}
}

func (p *process) waitsForInput() bool {
	for i := range p.threads[:p.threadEnd] {
		switch p.threads[i].status {
		case polling, pollList, selecting, descriptorWait, reading:
			return true
		}
	}
	return false
}

func (p *process) readPTY(f *description, addr, size uint64) uint64 {
	q := p.app.ptys[f.id]
	if size == 0 {
		return 0
	}
	n := min(size, q.pending())
	if n == 0 {
		if q.opened && q.slaves == 0 {
			return inputOutput
		}
		return again
	}
	dst := p.user(addr, n, vm.Write)
	if dst == nil {
		return badAddress
	}
	at := q.head % ptyOutput
	k := copy(dst, q.output[at:])
	copy(dst[k:], q.output[:])
	q.head += n
	p.ptyChanged(f.id)
	return n
}

func (p *process) writePTY(f *description, addr, size uint64) uint64 {
	q := p.app.ptys[f.id]
	if !q.master {
		return inputOutput
	}
	if size == 0 {
		return 0
	}
	src := p.user(addr, min(size, ptyOutput), vm.Read)
	if src == nil {
		return badAddress
	}
	n := 0
	for n < len(src) && q.room() > 1 {
		q.put(src[n])
		n++
	}
	if n == 0 {
		return again
	}
	p.ptyChanged(f.id)
	return uint64(n)
}

func (p *process) typePTY(f *description, addr, size uint64) uint64 {
	q := p.app.ptys[f.id]
	if size == 0 {
		return 0
	}
	src := p.user(addr, min(size, pageSize), vm.Read)
	if src == nil {
		return badAddress
	}
	n := 0
	for n < len(src) && q.input.Accepts(src[n]) {
		if sig := q.input.Put(src[n], q.put); sig != 0 {
			p.groupSignal(q.ttyGroup, uint64(sig))
		}
		n++
	}
	if n == 0 {
		return again
	}
	p.ptyChanged(f.id)
	return uint64(n)
}

func (p *process) ptyIOCTL(f *description, request, arg uint64) uint64 {
	q := p.app.ptys[f.id]
	switch request {
	case 0x5409, 0x540a, 0x5425: // TCSBRK, TCXONC, TCSBRKP
		return 0
	}
	if f.kind == ptyMaster {
		switch request {
		case 0x80045430: // TIOCGPTN
			if !p.putInt(arg, uint64(f.id)) {
				return badAddress
			}
			return 0
		case 0x40045431: // TIOCSPTLCK
			b := p.user(arg, 4, vm.Read)
			if b == nil {
				return badAddress
			}
			q.locked = *(*uint32)(unsafe.Pointer(&b[0])) != 0
			return 0
		case 0x5441: // TIOCGPTPEER
			return p.openPTY(f.id, arg)
		}
		return p.terminalIOCTL(f, request, arg)
	}
	switch request {
	case 0x540e: // TIOCSCTTY
		if q.sid == p.sid {
			return 0
		}
		if p.sid != p.pid || p.controlling() >= 0 || q.sid != 0 && arg != 1 {
			return notPermitted
		}
		q.sid, q.ttyGroup = p.sid, p.pgid
		return 0
	case 0x5422: // TIOCNOTTY
		if q.sid != p.sid {
			return notTTY
		}
		if p.sid == p.pid {
			p.hangup(q)
		}
		return 0
	}
	return p.terminalIOCTL(f, request, arg)
}
