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
	if length == 0 || flags&0x23 != 0x22 || prot > 7 {
		return invalid
	}
	if size == 0 {
		return noMemory
	}
	if flags&0x100000 != 0 { // MAP_FIXED_NOREPLACE
		if !vm.Valid(addr, size) {
			return invalid
		}
		if p.space.Gap(addr, size) != addr {
			return exists
		}
	} else if flags&0x10 == 0 {
		hint := addr
		if addr = p.space.Gap(hint, size); addr != hint && size >= blockSize {
			// Leave room to align the mapping, so that blocks can back it.
			if at := p.space.Gap(0, size+blockSize); at != 0 {
				addr = (at + blockMask) &^ blockMask
			}
		}
	}
	if flags&0x10 != 0 && (!p.canRemove(addr, addr+size) || p.hyp.pinned(addr, addr+size)) {
		return noMemory
	}
	if !p.space.Set(addr, size, prot, false) || flags&0x10 != 0 && !p.change(addr, size, 0, true) {
		return noMemory
	}
	if flags&0x10 != 0 {
		p.forget(addr, addr+size)
	}
	return addr
}

func (p *process) vmCall(n, a, b, c uint64) uint64 {
	size := vm.Length(b)
	if n == 226 && a < vm.Base {
		if a%vm.Page != 0 || size == 0 || c > 7 {
			return invalid
		}
		if !p.space.ProtectImage(&p.exe, a, size, c) || !p.change(a, size, c, false) {
			return noMemory
		}
		return 0
	}
	if !vm.Valid(a, size) {
		return invalid
	}
	if (n != 233 || c == 4 || c == 8) && p.hyp.pinned(a, a+size) {
		return busy
	}
	switch n {
	case 215: // munmap
		if !p.canRemove(a, a+size) || !p.space.Set(a, size, 0, true) || !p.change(a, size, 0, true) {
			return noMemory
		}
		p.shadow.unmap(a, a+size)
		p.forget(a, a+size)
	case 226: // mprotect
		if c > 7 {
			return invalid
		}
		if c&vm.Write != 0 && p.sealed(a, a+size) {
			return accessDenied
		}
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

// A waiter can move from a shared object onto a private word in the
// process doing the requeue. Keep the identity of that word with the
// waiter even when it belongs to a different process in the family.
type futexKey struct{ owner, addr uint64 }

func (p *process) futexKey(addr, op uint64) futexKey {
	if op&0x80 == 0 {
		if f := p.mapping(addr); f != nil && f.shared != nil {
			return futexKey{addr: f.shared.key + (addr - f.base)}
		}
	}
	return futexKey{owner: p.pid, addr: addr}
}

// The kernel lock covers the comparison, wakeups and changes of key.
// Moving a waiter leaves its original bitset and timeout in place.
type futexOp struct {
	from, to         futexKey
	wake, move, mask uint64
	prefer           *process
	done             uint64
}

// A tag is only a filter. Collisions and stale tags after a signal
// or timeout are harmless because apply checks the status, full key
// and bit mask before it can wake or move a waiter.
func (key futexKey) tag() uint16 {
	return uint16(key.addr>>2^key.addr>>16^key.owner) | 1
}

func (op *futexOp) apply(p *process) {
	want := op.from.tag()
	for i := range p.threads[:p.threadEnd] {
		if op.done == op.wake+op.move {
			return
		}
		if p.waitID[i] != want {
			continue
		}
		w := &p.threads[i]
		if w.status != waiting || w.futex != op.from || w.waitSet&op.mask == 0 {
			continue
		}
		if op.done < op.wake {
			p.waitID[i] = 0
			w.status = runnable
			if op.prefer != p || !p.preferWaiter(i) {
				p.share()
			}
		} else {
			p.waitID[i] = op.to.tag()
			w.futex = op.to
		}
		op.done++
	}
}

// Repeated single wakes of the same private peer often precede
// a wait by the caller. Switch locally in that case. First wakes
// and changes of peer still wake an idle CPU for parallel work.
func (p *process) preferWaiter(i int) bool {
	c := thisCPU()
	tid := p.threads[i].tid
	previous := p.partner[c.selected]
	p.partner[c.selected] = tid
	if previous != tid || len(processes) != 1 || processes[0] != p || p.threads[i].running {
		return false
	}
	c.preferred, c.yield = i, true
	return true
}

func (p *process) wakeFutex(op futexOp) uint64 {
	op.apply(p)
	if p.app.refs > 1 && op.done < op.wake+op.move {
		for _, q := range processes {
			if q != nil && q != p && q.app == p.app && !q.exited && !q.execing {
				op.apply(q)
				if op.done == op.wake+op.move {
					break
				}
			}
		}
	}
	return op.done
}

func (p *process) futex(t *thread, addr, op, val, timeout uint64) uint64 {
	if addr%4 != 0 {
		return invalid
	}
	command := op &^ 0x180 // PRIVATE and CLOCK_REALTIME
	mask := uint64(0xffffffff)
	if command == 9 || command == 10 {
		mask &= t.x[5]
		if mask == 0 {
			return invalid
		}
	}
	if op&0x100 != 0 && command != 9 {
		return unsupported
	}
	b := p.user(addr, 4, vm.Read)
	if b == nil {
		return badAddress
	}
	key := p.futexKey(addr, op)
	switch command {
	case 0, 9: // FUTEX_WAIT, FUTEX_WAIT_BITSET
		if *(*uint32)(unsafe.Pointer(&b[0])) != uint32(val) {
			return again
		}
		var deadline, err uint64
		if timeout != 0 {
			if command == 0 {
				deadline, err = p.relativeTimeout(timeout)
			} else {
				deadline, err = p.absoluteTimeout(timeout, op&0x100 != 0)
			}
			if err != 0 {
				return err
			}
			if deadline <= counter() {
				return timedOut
			}
		}
		p.waitID[thisCPU().selected] = key.tag()
		t.status, t.futex, t.deadline, t.waitSet = waiting, key, deadline, mask
		thisCPU().yield = true
		return 0
	case 1, 10: // FUTEX_WAKE, FUTEX_WAKE_BITSET
		o := futexOp{from: key, wake: uint64(uint32(val)), mask: mask}
		if op == 0x81 && val == 1 { // FUTEX_WAKE_PRIVATE
			o.prefer = p
		}
		return p.wakeFutex(o)
	case 3, 4: // FUTEX_REQUEUE, FUTEX_CMP_REQUEUE
		target := t.x[4]
		if target%4 != 0 || int32(val) < 0 || int32(timeout) < 0 {
			return invalid
		}
		if p.user(target, 4, vm.Read) == nil {
			return badAddress
		}
		if command == 4 && *(*uint32)(unsafe.Pointer(&b[0])) != uint32(t.x[5]) {
			return again
		}
		return p.wakeFutex(futexOp{
			from: key, to: p.futexKey(target, op), wake: uint64(uint32(val)),
			move: uint64(uint32(timeout)), mask: mask,
		})
	}
	return unsupported
}

func (p *process) putInt(addr, value uint64) bool {
	b := p.user(addr, 4, vm.Write)
	if b == nil {
		return false
	}
	*(*uint32)(unsafe.Pointer(&b[0])) = uint32(value)
	return true
}

const (
	cloneSetTLS   = 0x80000
	parentSetTID  = 0x100000
	childClearTID = 0x200000
	childSetTID   = 0x1000000
	cloneStores   = cloneSetTLS | parentSetTID | childClearTID | childSetTID
)

func (p *process) clone(t *thread, sp uint64) uint64 {
	const (
		threadFlags = 0x100 | 0x200 | 0x400 | 0x800 | 0x10000
		optional    = 0x40000 | 0x400000 | cloneStores
	)
	flags := t.x[0]
	if flags&0x10000 == 0 {
		return p.fork(t, flags, sp)
	}
	if flags&threadFlags != threadFlags || flags&^(threadFlags|optional) != 0 || sp == 0 || sp >= vm.Limit {
		return invalid
	}
	for i := range p.threads {
		child := &p.threads[i]
		if child.status == unused && !child.running {
			tid := nextID()
			if flags&parentSetTID != 0 && !p.putInt(t.x[2], tid) || flags&childSetTID != 0 && !p.putInt(t.childTID(), tid) {
				return badAddress
			}
			*child = thread{registers: t.registers, status: runnable, tid: tid, mask: t.mask}
			if flags&childClearTID != 0 {
				child.clearTID = t.childTID()
			}
			p.threadEnd = max(i+1, p.threadEnd)
			child.sp = sp
			child.cloneTLS()
			child.result(0)
			p.share()
			return child.tid
		}
	}
	return again
}

func (p *process) call(t *thread, n uint64) uint64 {
	x := &t.x
	a, b, c, d := x[0], x[1], x[2], x[3]
	switch n {
	case sysShadow: // Capybara guest execution
		return p.shadowCall(t)
	case 72:
		return p.selectFiles(t)
	case 73:
		return p.pollMany(t, a, b, c, d, x[4], false)
	case 19, 20, 21, 22, 441:
		return p.poll(t, n, a, b, c, d)
	case 23: // dup
		return p.fcntl(t, a, 0, 0)
	case 24: // dup3
		if a == b || c&^closeOnExec != 0 {
			return invalid
		}
		return p.dup(a, b, c != 0)
	case 29:
		if f := p.file(a); f != nil && (f.kind == kvmFile || f.vmHandle()) {
			if f.flags&pathOnly != 0 || !p.canKVM() {
				return badFD
			}
			// KVM_RUN releases the lock. Pin the open description if
			// another thread closes or replaces this file descriptor.
			f.refs++
			result := p.kvmIoctl(t, f, uint32(b), c)
			p.dropFile(f)
			return result
		}
		return p.ioctl(a, b, c)
	case 25:
		return p.fcntl(t, a, b, c)
	case 32:
		return p.flock(t, a, b)
	case 436:
		return p.closeRange(uint32(a), uint32(b), uint32(c))
	case 17, 34, 35, 36, 38, 43, 44, 45, 48, 49, 50, 52, 53, 54, 55, 56, 61, 78, 79, 80, 88, 276, 291, 439, 452:
		return p.fileOp(n, a, b, c, d, x[4])
	case 81, 267: // sync, syncfs
		if n == 267 {
			if f := p.file(a); f == nil || (f.kind != regularFile && f.kind != directoryFile) {
				return badFD
			}
		}
		if p.app != nil && p.app.disk != nil {
			err := p.app.disk.syncWrites()
			if n == 267 {
				return err
			}
		}
		return 0
	case 46, 47, 62, 67, 68, 69, 70, 82, 83:
		if p.volume(a) != nil {
			return p.volumeCall(n, a, b, c, d)
		}
		if n == 67 || n == 68 {
			f := p.file(a)
			if f == nil {
				return badFD
			}
			return p.fileAt(f, b, c, d, n == 68, false)
		}
		if n == 69 || n == 70 {
			return p.vectorIO(t, a, b, c, d, 0, n == 70, true)
		}
		return p.fileOp(n, a, b, c, d, x[4])
	case 57:
		if i := a - volumeBase; i < uint64(len(p.volumes)) && p.volumes[i].detached {
			p.volumes[i].detached = false
			return 0
		}
		if f := p.volume(a); f != nil {
			f.settle()
			f.abortCopy()
			f.index, f.held = 0, false
			return 0
		}
		return p.closeFD(a)
	case 59:
		return p.newPipe(a, b)
	case 63, 64:
		return p.fileIO(t, a, b, c, n == 64)
	case 65, 66:
		return p.vectorIO(t, a, b, c, 0, 0, n == 66, false)
	case 286, 287: // preadv2, pwritev2. Offset -1 uses the file position.
		return p.vectorIO(t, a, b, c, d, uint64(uint32(x[5])), n == 287, d != ^uint64(0))
	case 71, 76, 285:
		return p.transferFile(t, n)
	case 166: // umask
		return p.setUmask(a)
	case 93:
		if t.clearTID != 0 && p.putInt(t.clearTID, 0) {
			p.wakeFutex(futexOp{from: p.futexKey(t.clearTID, 0), wake: 1, mask: 0xffffffff})
		}
		t.status = unused
		for p.threadEnd > 0 && p.threads[p.threadEnd-1].status == unused {
			p.threadEnd--
		}
		p.exited, p.exitCode = p.threadEnd == 0, a&255
		thisCPU().yield = true
		return 0
	case 94: // exit_group
		p.exitCode, p.exited = a&255, true
		return 0
	case 95, 260:
		return p.wait(t, n, a)
	case 96: // set_tid_address
		t.clearTID = a
		return t.tid
	case 98:
		return p.futex(t, a, b, c, d)
	case 101:
		return p.nanosleep(t, 1, 0, a, b)
	case 115:
		return p.nanosleep(t, a, b, c, d)
	case 102, 103, 107, 108, 110, 111:
		return p.timerCall(t, n, a, b, c, d)
	case 113, 114, 169:
		return p.clockCall(t, n, a, b)
	case 160:
		return p.uname(a)
	case 163:
		return p.prlimit(0, a, 0, b)
	case 164:
		return p.prlimit(0, a, b, 0)
	case 165:
		return p.rusage(t, a, b)
	case 214:
		return p.brk(a)
	case 232:
		return p.mincore(a, b, c)
	case 261:
		return p.prlimit(a, b, c, d)
	case 120, 121, 123: // sched_getscheduler, sched_getparam, sched_getaffinity
		return p.scheduling(n, uint64(uint32(a)), b, c)
	case 124: // sched_yield
		// Only try shared access on the next call if this CPU has
		// nobody else to run. Oversubscribed workers keep taking turns.
		c := thisCPU()
		c.parallel = p.noYieldTarget(c)
		c.yield = true
		return 0
	case 129, 130, 131, 132, 133, 134, 135, 136, 137, 139:
		return p.signalCall(t, n, a, b, c, d)
	case 172:
		return p.pid
	case 173:
		return p.parentPID()
	case 174, 175, 176, 177:
		return 0
	case 148, 150: // getresuid, getresgid
		if !p.putInt(a, 0) || !p.putInt(b, 0) || !p.putInt(c, 0) {
			return badAddress
		}
		return 0
	case 168: // getcpu
		// Number the assigned CPUs densely, like sched_getaffinity.
		index := uint64(0)
		for i := uint32(0); i < thisCPU().index; i++ {
			if p.uses(i) {
				index++
			}
		}
		if a != 0 && !p.putInt(a, index) || b != 0 && !p.putInt(b, 0) {
			return badAddress
		}
		return 0
	case 179:
		return p.sysinfo(a)
	case 167:
		return p.prctl(a, b)
	case 158: // getgroups: root has no supplementary groups
		if int32(a) < 0 {
			return invalid
		}
		return 0
	case 154, 155, 156, 157:
		return p.processGroup(n, a, b)
	case 178:
		return t.tid
	case sysControl:
		return p.control(t)
	case 198, 199, 200, 201, 202, 242, 203, 204, 205, 206, 207, 208, 209, 210, 211, 212:
		return p.socketCall(t, n)
	case 215, 226, 233:
		return p.vmCall(n, a, b, c)
	case 216:
		return p.remap(a, b, c, d)
	case 220:
		return p.clone(t, b)
	case 221:
		return p.execve(t, a, b, c)
	case 222:
		if d&0x20 == 0 {
			return p.mapFile(a, b, c, d, x[4], x[5])
		}
		if d&3 == 1 {
			return p.mapShared(a, b, c, d)
		}
		return p.mmap(a, b, c, d)
	case 279:
		return p.memfd(a, b)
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

func (p *process) writeConsole(t *thread, a int, b, c uint64) uint64 {
	data := p.user(b, c, vm.Read)
	if data == nil && c != 0 {
		return badAddress
	}
	if p.hostShell() && p.host.owner != 0 {
		return p.writeHost(a, data)
	}
	if p.tool && !p.hostShell() {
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
	out := p.terminal()
	if (attached == out || out.streaming) && len(data) != 0 {
		// A serial line or a pipe can be slower than the guest.
		if data = data[:out.consoleLimit(uint64(len(data)))]; len(data) == 0 {
			t.status, t.deadline, t.ioAddr = sleeping, counter()+p.hz/500, 0
			thisCPU().yield = true
			return ^uint64(3) // EINTR
		}
	}
	for _, ch := range data {
		out.emitStream(ch, a == 2)
	}
	return uint64(len(data))
}
