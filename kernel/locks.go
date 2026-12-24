//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

const (
	lockEnd = 1 << 63     // one past the largest signed file offset
	noLocks = ^uint64(36) // ENOLCK
)

// Traditional record locks belong to a PID. An OFD lock belongs to the
// open description, identified by a negative number. flock has a separate
// lock space on Linux, so use negative file numbers for those locks.
func (p *process) flock(t *thread, fd, op uint64) uint64 {
	f := p.file(fd)
	if f == nil || f.flags&pathOnly != 0 {
		return badFD
	}
	if f.kind != regularFile && f.kind != directoryFile {
		return invalid
	}
	file := -1 - f.id
	if op&^4 == 8 { // LOCK_UN
		p.app.locks.Release(file, f.owner)
		return 0
	}
	if op&^4 != 1 && op&^4 != 2 {
		return invalid
	}
	r := fs.RecordLock{File: file, Owner: f.owner, End: lockEnd, Write: op&2 != 0}
	if _, conflict := p.app.locks.Conflict(r); conflict {
		// Conversion drops an existing shared lock before waiting.
		p.app.locks.Release(file, f.owner)
	}
	return p.acquireLock(t, f, r, false, op&4 == 0)
}

func (p *process) recordLock(t *thread, f *description, cmd, addr uint64) uint64 {
	if f.kind != regularFile || f.flags&pathOnly != 0 {
		return badFD
	}
	owner := int(p.pid)
	access := uint64(vm.Read)
	if cmd == 5 || cmd == 36 {
		access = vm.Write
	}
	// Both LP64 ABIs use two shorts, padding, two off_t and a pid_t.
	b := p.words(addr, 4, access)
	if b == nil {
		return badAddress
	}
	if cmd >= 36 { // F_OFD_GETLK / SETLK / SETLKW
		if uint32(b[3]) != 0 {
			return invalid
		}
		owner, cmd = f.owner, cmd-31
	}
	kind, whence := uint16(b[0]), uint16(b[0]>>16)
	start, length := b[1], b[2]
	switch whence {
	case 0:
	case 1:
		start += f.pos
	case 2:
		start += p.statData(f).size
	default:
		return invalid
	}
	if kind > 2 || start >= lockEnd {
		return invalid
	}
	end := uint64(lockEnd)
	if int64(length) < 0 {
		if -length > start {
			return invalid
		}
		start, end = start+length, start
	} else if length != 0 {
		if length > lockEnd-start {
			return ^uint64(74) // EOVERFLOW
		}
		end = start + length
	}
	r := fs.RecordLock{File: f.id, Owner: owner, Start: start, End: end, Write: kind == 1}
	if cmd == 5 { // F_GETLK
		if kind == 2 {
			return invalid
		}
		other, conflict := p.app.locks.Conflict(r)
		if !conflict {
			b[0] = b[0]&^0xffff | 2
			return 0
		}
		b[0], b[1], b[2] = 0, other.Start, 0
		if other.Write {
			b[0] = 1
		}
		if other.End != lockEnd {
			b[2] = other.End - other.Start
		}
		b[3] = uint64(uint32(max(-1, other.Owner)))
		return 0
	}
	if kind == 0 && f.flags&3 == 1 || kind == 1 && f.flags&3 == 0 {
		return badFD
	}
	return p.acquireLock(t, f, r, kind == 2, cmd == 7)
}

func (p *process) acquireLock(t *thread, f *description, r fs.RecordLock, unlock, wait bool) uint64 {
	switch p.app.locks.Change(r, unlock) {
	case fs.OK:
		return 0
	case fs.Busy:
		if !wait {
			return again
		}
		t.status, t.blocked, t.lock, t.deadline = lockWait, f, r, 0
		f.refs++
		thisCPU().yield = true
		return 0
	}
	return noLocks
}

func (p *process) wakeLock(t *thread) {
	f := t.blocked
	result := badFD
	if p.file(t.arg) == f {
		switch p.app.locks.Change(t.lock, false) {
		case fs.Busy:
			return
		case fs.OK:
			result = 0
		default:
			result = noLocks
		}
	}
	t.status, t.blocked = runnable, nil
	t.result(result)
	p.dropFile(f)
}
