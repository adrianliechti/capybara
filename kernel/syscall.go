//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

// Both CPUs use the same Linux errno values. The common dispatcher
// uses asm-generic syscall numbers. AMD64 normalizes its own on entry.
const (
	noEntry     = ^uint64(1)
	badFD       = ^uint64(8)
	again       = ^uint64(10)
	noMemory    = ^uint64(11)
	badAddress  = ^uint64(13)
	invalid     = ^uint64(21)
	unsupported = ^uint64(37)
	timedOut    = ^uint64(109)
)

func (p *process) mmap(addr, length, prot, flags uint64) uint64 {
	size := vm.Length(length)
	if size == 0 || flags&0x22 != 0x22 || prot > 7 {
		return invalid
	}
	if flags&0x10 == 0 {
		hint := addr
		if addr = p.space.Gap(hint, size); addr != hint && size >= blockSize {
			// Leave room to align the mapping, so that blocks can back it.
			if at := p.space.Gap(0, size+blockSize); at != 0 {
				addr = (at + blockMask) &^ blockMask
			}
		}
	}
	if !p.space.Set(addr, size, prot, false) || flags&0x10 != 0 && !p.change(addr, size, 0, true) {
		return noMemory
	}
	return addr
}

func (p *process) vmCall(n, a, b, c uint64) uint64 {
	size := vm.Length(b)
	if !vm.Valid(a, size) {
		return invalid
	}
	switch n {
	case 215: // munmap
		if !p.space.Set(a, size, 0, true) || !p.change(a, size, 0, true) {
			return noMemory
		}
	case 226: // mprotect
		if !p.space.Covers(a, size) || !p.space.Set(a, size, c, false) || !p.change(a, size, c, false) {
			return noMemory
		}
	case 233: // madvise
		switch c {
		case 4, 8: // MADV_DONTNEED, MADV_FREE
			if !p.change(a, size, 0, true) {
				return noMemory
			}
		case 14: // MADV_HUGEPAGE
			p.advise(a, size)
		}
	}
	return 0
}

func (p *process) words(addr, n, access uint64) []uint64 {
	b := p.user(addr, n*8, access)
	if b == nil {
		return nil
	}
	return unsafe.Slice((*uint64)(unsafe.Pointer(&b[0])), n)
}

func (p *process) sleepUntil(addr uint64) uint64 {
	ts := p.words(addr, 2, vm.Read)
	if ts == nil || ts[1] >= 1e9 || int64(ts[0]) < 0 {
		return 0
	}
	base := counter() + ts[1]*p.hz/1e9
	if ts[0] > (^uint64(0)-base)/p.hz {
		return ^uint64(0)
	}
	return base + ts[0]*p.hz
}

func (p *process) futex(t *thread, addr, op, val, timeout uint64) uint64 {
	b := p.user(addr, 4, vm.Read)
	if b == nil {
		return badAddress
	}
	switch op & 127 {
	case 0: // FUTEX_WAIT
		if *(*uint32)(unsafe.Pointer(&b[0])) != uint32(val) {
			return again
		}
		var deadline uint64
		if timeout != 0 {
			deadline = p.sleepUntil(timeout)
			if deadline == 0 {
				return invalid
			}
		}
		t.status, t.futex, t.deadline = waiting, addr, deadline
		thisCPU().yield = true
		return 0
	case 1: // FUTEX_WAKE
		woken := uint64(0)
		for i := range p.threads {
			w := &p.threads[i]
			if w.status == waiting && w.futex == addr && woken < val {
				w.status = runnable
				p.share()
				woken++
			}
		}
		return woken
	}
	return unsupported
}

func (p *process) clone(t *thread, sp uint64) uint64 {
	for i := range p.threads {
		child := &p.threads[i]
		if child.status == unused {
			p.tid++
			*child = thread{registers: t.registers, status: runnable, tid: p.tid}
			child.sp = sp
			child.cloneTLS()
			child.result(0)
			p.share()
			return child.tid
		}
	}
	return again
}

func (p *process) call(t *thread) uint64 {
	x := &t.x
	n, a, b, c, d := t.syscallNumber(), x[0], x[1], x[2], x[3]
	switch n {
	case sysShadow: // Capybara guest execution
		return p.shadowCall(t)
	case 19, 20, 21, 22:
		return p.poll(t, n, a, b, c, d)
	case 25: // fcntl
		if i := p.socketID(a); i >= 0 {
			if b == 0 || b == 1030 { // F_DUPFD, F_DUPFD_CLOEXEC
				return p.newFD(i, c)
			}
			if b == 3 { // F_GETFL
				return 0x802 // O_RDWR | O_NONBLOCK
			}
			return 0
		}
		if a <= 2 || p.info(a) != nil || p.volume(a) != nil {
			return 0
		}
		return badFD
	case 46, 47, 67, 68, 69, 70, 82, 83:
		return p.volumeCall(n, a, b, c, d)
	case 56: // openat
		if fd := p.openVolume(b, c); fd != noEntry {
			return fd
		}
		return p.openInfo(b, c)
	case 57: // close
		if f := p.info(a); f != nil {
			*f = infoFile{}
		}
		if i := p.socketID(a); i >= 0 {
			p.closeSocket(a, i)
		}
		if f := p.volume(a); f != nil {
			f.settle()
			f.index, f.held = 0, false
		}
		return 0
	case 63:
		if f := p.info(a); f != nil {
			return p.readInfo(f, b, c)
		}
		if i := p.socketID(a); i >= 0 {
			return p.socketIO(i, false, b, c, 0, 0)
		}
		if a == eventFD {
			return p.event(b, c, false)
		}
		if a != 0 {
			return badFD
		}
		return p.readConsole(t, b, c)
	case 64: // write
		if i := p.socketID(a); i >= 0 {
			return p.socketIO(i, true, b, c, 0, 0)
		}
		if a == eventFD {
			return p.event(b, c, true)
		}
		if a != 1 && a != 2 {
			return badFD
		}
		data := p.user(b, c, vm.Read)
		if data == nil && c != 0 {
			return badAddress
		}
		if p.tool {
			if a == 1 && p.saving != nil {
				// Only this CPU works with files, so the others can go on.
				c := thisCPU()
				c.away = true
				err := p.saving.Append(data)
				c.away = false
				if err != fs.OK {
					return storeError(err)
				}
				p.output += len(data)
			} else if a == 1 {
				if len(data) > len(download)-p.output {
					return ^uint64(26) // EFBIG
				}
				p.output += copy(download[p.output:], data)
			} else {
				for _, ch := range data {
					putRemote(ch)
				}
			}
			return c
		}
		if attached == p && len(data) != 0 {
			// A serial line is slower than a guest, which then has to wait.
			if data = data[:min(len(data), consoleRoom()/2)]; len(data) == 0 {
				t.status, t.deadline = sleeping, counter()+p.hz/500
				thisCPU().yield = true
				return ^uint64(3) // EINTR
			}
		}
		for _, ch := range data {
			p.emit(ch)
		}
		return uint64(len(data))
	case 79: // fstatat
		return p.statInfo(p.infoData(b), c)
	case 80: // fstat
		if f := p.info(a); f != nil {
			return p.statInfo(f.data, b)
		}
		if f := p.volume(a); f != nil {
			return p.stat(f.Size(), b)
		}
		return badFD
	case 93:
		t.status = unused
		thisCPU().yield = true
		return 0
	case 94: // exit_group
		p.exitCode, p.exited = a, true
		return 0
	case 98:
		return p.futex(t, a, b, c, d)
	case 101:
		t.deadline = p.sleepUntil(a)
		if t.deadline == 0 {
			return invalid
		}
		t.status = sleeping
		thisCPU().yield = true
		return 0
	case 113: // clock_gettime
		ts := p.words(b, 2, vm.Write)
		if ts == nil {
			return badAddress
		}
		if a == 0 { // CLOCK_REALTIME
			ts[0], ts[1] = p.wall()
			return 0
		}
		now := p.nanoseconds(counter())
		ts[0], ts[1] = now/1e9, now%1e9
		return 0
	case 123: // sched_getaffinity
		dst := p.words(c, 1, vm.Write)
		if dst == nil || b < 8 {
			return invalid
		}
		dst[0] = 1<<uint(p.cpuTotal()&63) - 1
		return 8
	case 124:
		thisCPU().yield = true
		return 0
	case 132: // sigaltstack
		return p.resetSignalState(b, 3)
	case 134: // rt_sigaction
		return p.resetSignalState(c, 4)
	case 135: // rt_sigprocmask
		return p.resetSignalState(c, 1)
	case 172:
		return 1
	case 178:
		return t.tid
	case sysControl:
		return p.control(t)
	case 198, 200, 201, 202, 242, 203, 204, 205, 206, 207, 208, 209, 210:
		return p.socketCall(t, n)
	case 215, 226, 233:
		return p.vmCall(n, a, b, c)
	case 220:
		return p.clone(t, b)
	case 222:
		return p.mmap(a, b, c, d)
	case 278: // getrandom
		data := p.user(a, b, vm.Write)
		if data == nil && b != 0 {
			return badAddress
		}
		if !randomBytes(data) {
			return again
		}
		return b
	}
	return p.archCall(t)
}

// There is no signal delivery in the initial ABI. Runtime startup can
// query the default disposition and empty mask. In particular, Roomette
// must not infer that a SIGSEGV handler can recover from a user fault.
func (p *process) resetSignalState(addr, count uint64) uint64 {
	if addr != 0 {
		state := p.words(addr, count, vm.Write)
		if state == nil {
			return badAddress
		}
		clear(state)
	}
	return 0
}
