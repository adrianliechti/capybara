//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

const (
	noProcess = ^uint64(2) // ESRCH
	noChild   = ^uint64(9) // ECHILD
)

// Kernel slot numbers are for the shell. A Linux PID or TID is unique
// across slot reuse. Only members of this application can address it.
func byPID(id uint64) *process {
	for _, p := range processes {
		if p != nil && p.pid == id && !p.exited {
			return p
		}
	}
	return nil
}

func (p *process) terminal() *process {
	if p.parent != 0 && attached != p {
		if q := byPID(uint64(p.app.scope)); q != nil && q.app == p.app {
			return q
		}
	}
	return p
}

func (p *process) processGroup(n, pid, group uint64) uint64 {
	if n == 157 { // setsid
		for _, q := range processes {
			if q != nil && q.app == p.app && q.pgid == p.pid {
				return notPermitted
			}
		}
		p.sid, p.pgid = p.pid, p.pid
		return p.sid
	}
	q := p
	if pid != 0 {
		q = byPID(pid)
	}
	if q == nil || p.app != q.app {
		return noProcess
	}
	if n == 155 {
		return q.pgid
	}
	if n == 156 {
		return q.sid
	}
	if int32(group) < 0 {
		return invalid
	}
	if p != q {
		if q.parent != p.pid {
			return noProcess
		}
		if q.execed {
			return accessDenied
		}
	}
	if q.sid != p.sid || q.sid == q.pid {
		return notPermitted
	}
	if group == 0 || group == q.pid {
		q.pgid = q.pid
		return 0
	}
	for _, r := range processes {
		if r == nil || r.app != p.app {
			continue
		}
		if r.sid == q.sid && r.pgid == group {
			q.pgid = group
			return 0
		}
		// A short first pipeline stage can exit before its peers finish
		// joining the group. Preserve membership until its status is reaped.
		if p.hostShell() {
			for _, z := range r.children {
				if z.pid != 0 && z.sid == q.sid && z.group == group {
					q.pgid = group
					return 0
				}
			}
		}
	}
	return notPermitted
}

// Go uses PR_SET_PDEATHSIG in the child before exec. This scheduler
// models parent process death, rather than the creating thread exiting.
func (p *process) prctl(op, arg uint64) uint64 {
	switch op {
	case 1:
		if arg > 64 {
			return invalid
		}
		p.deathSignal = arg
	case 2:
		out := p.user(arg, 4, vm.Write)
		if out == nil {
			return badAddress
		}
		*(*uint32)(unsafe.Pointer(&out[0])) = uint32(p.deathSignal)
	default:
		return invalid
	}
	return 0
}

func (p *process) jobChange(sig uint64) {
	stop := sig != sigCont
	if p.stopped == stop {
		return
	}
	p.stopped, p.jobEvent = stop, sig
	p.interruptCPUs()
	if parent := byPID(p.parent); parent != nil {
		const noChildStop = 1
		if parent.actions[sigChild].flags&noChildStop == 0 {
			event := signalInfo{code: 5, value: p.pid, status: sig}
			if !stop {
				event.code = 6
			}
			parent.queueSignal(nil, sigChild, event)
		}
		parent.kick()
	}
}

// stopPeers brings all other CPUs using this memory into the kernel. They
// cannot touch it again until the caller releases the kernel lock.
func (p *process) stopPeers() {
	for i, c := range cpus[:cpuCount] {
		if c == thisCPU() || c.active != p {
			continue
		}
		in := uintptr(unsafe.Pointer(&c.inUser))
		if load32(in) != 0 {
			sendKick(i)
			for load32(in) != 0 {
				pause()
			}
		}
	}
}

// The child gets its own page tables and a snapshot of resident user
// private pages, including partially protected and huge mappings. Borrowed
// pages stay with the shared memory object or file snapshot inherited below.
func (m *memory) copyTable(dst, src uintptr, shift uint) bool {
	for i, entry := range pageTable(src) {
		if entry == 0 {
			continue
		}
		pa := uintptr(entry & physMask)
		out := &pageTable(dst)[i]
		if shift == 39 && i >= 256 || shift == 30 && i == 1 && pa == kernelRAM {
			*out = entry // supervisor direct map and identity-mapped kernel RAM
			continue
		}
		if shift > 12 && isTable(entry) {
			next := m.allocate()
			if next == 0 {
				return false
			}
			*out = uint64(next) | tableDesc
			if !m.copyTable(next, pa, shift-9) {
				return false
			}
			continue
		}
		size := uint64(pageSize)
		var fresh uintptr
		switch {
		case shift == 12 && entry&borrowedPages != 0:
			*out = entry &^ aliased
			continue
		case shift == 12:
			fresh = m.allocate()
		case shift == 21 && isBlock(entry):
			fresh = m.allocateBlock()
			size = blockSize
		default:
			return false
		}
		if fresh == 0 {
			return false
		}
		copy(physicalMemory(uint64(fresh), size), physicalMemory(uint64(pa), size))
		if permits(entry, vm.Exec) {
			for offset := uintptr(0); offset < uintptr(size); offset += pageSize {
				cleanCode(direct(fresh + offset))
			}
		}
		*out = uint64(fresh) | entry&^(physMask|aliased)
	}
	return true
}

func (p *process) canFork() bool {
	if p.tool && !p.hostShell() || p.admin || p.shadow.blocks[0] != 0 || p.hyp.active() || p.exited {
		return false
	}
	for i := range p.volumes {
		if p.volumes[i].index != 0 {
			return false
		}
	}
	return true
}

func (p *process) fork(t *thread, flags, sp uint64) uint64 {
	// syscall.ForkExec requests CLONE_VM|CLONE_VFORK|SIGCHLD. Suspend
	// the caller until exec or exit, using a private snapshot so a failed
	// launch cannot scribble on another goroutine's stack.
	mode := flags &^ cloneStores
	if mode != 17 && mode != 0x4111 && mode != 0x4011 || sp >= vm.Limit {
		return invalid
	}
	if !p.canFork() {
		return notPermitted
	}
	slot, used := -1, 0
	for i, q := range processes {
		if q == nil && slot < 0 {
			slot = i
		}
		if q != nil && q.parent == p.pid {
			used++
		}
		if p.children[i].pid != 0 {
			used++
		}
	}
	if slot < 0 || used == len(p.children) {
		return again
	}
	if p.used > p.limit-p.account.charged || frames.Free() < p.used+blockSize {
		return noMemory
	}
	block := frames.Block()
	if block == 0 {
		return noMemory
	}
	b := physicalMemory(block, uint64(unsafe.Sizeof(process{})))
	clear(b)
	q := (*process)(unsafe.Pointer(&b[0]))
	q.slot, q.cpu, q.cpus = slot, p.cpu, p.cpus
	q.pid, q.parent, q.pgid, q.sid = nextID(), p.pid, p.pgid, p.sid
	q.hz, q.started = p.hz, counter()
	q.textSize = copy(q.text[:], p.text[:p.textSize])
	q.config.Parse(q.text[:q.textSize])
	q.initConsole()
	n := copy(q.name[:36], nameOf(&p.name))
	q.name[n] = '.'
	var digits [11]byte
	pos := len(digits)
	for v := q.pid; v != 0; v /= 10 {
		pos--
		digits[pos] = byte('0' + v%10)
	}
	copy(q.name[n+1:], digits[pos:])
	q.memory.account, q.limit, q.asid = p.account, p.limit, processASID(slot)
	q.exe, q.space, q.huge = p.exe, p.space, p.huge
	q.programBreak = p.programBreak
	p.stopPeers()
	q.root = q.allocate()
	if q.root == 0 || !q.copyTable(q.root, p.root, 39) {
		q.release()
		releaseRun(block, 1)
		return noMemory
	}
	syncGuestCode()
	invalidateSpace(q.asid)
	q.fileMappings.inherit(&p.fileMappings)
	q.image = p.image
	if q.image != nil {
		q.image.users++
	}
	q.interp = p.interp
	if q.interp != nil {
		q.interp.users++
	}
	// libc fork uses CLONE_CHILD_SETTID and CLONE_CHILD_CLEARTID.
	// Only store the IDs after the snapshot, in their respective address
	// spaces. Nothing is visible to the scheduler until setup succeeds.
	ok := true
	if flags&childSetTID != 0 {
		q.activate()
		ok = q.putInt(t.childTID(), q.pid)
		p.activate()
	}
	if !ok || flags&parentSetTID != 0 && !p.putInt(t.x[2], q.pid) {
		q.release()
		releaseRun(block, 1)
		return badAddress
	}
	q.processInfo = p.processInfo
	q.host, q.hostCwd = p.host, p.hostCwd
	q.actions = p.actions
	q.app, q.network, q.poller = p.app, p.network, p.poller
	q.app.refs++
	for _, d := range q.fds[:q.top] {
		if d.file != nil {
			d.file.refs++
		}
	}
	q.threadEnd = 1
	first := &q.threads[0]
	first.registers = t.registers
	first.mask, first.alt, first.altSize = t.mask, t.alt, t.altSize
	first.tid, first.status = q.pid, runnable
	if flags&childClearTID != 0 {
		first.clearTID = t.childTID()
	}
	if flags&cloneSetTLS != 0 {
		first.cloneTLS()
	}
	if sp != 0 {
		first.sp = sp
	}
	first.result(0)
	processes[slot] = q
	if flags&0x4000 != 0 {
		t.status, t.futex, t.deadline = forkWait, q.pid, 0
		thisCPU().yield = true
	}
	q.kick()
	return q.pid
}

// Returning the pages and descriptors of an exited process need not wait
// for its parent. Only a small wait status lives until wait4 or waitid.
type childStatus struct {
	pid, group, code, signal, ran, sid uint64
}

func (p *process) releaseParent() {
	if parent := byPID(p.parent); parent != nil {
		for i := range parent.threads[:parent.threadEnd] {
			t := &parent.threads[i]
			if t.status == forkWait && t.futex == p.pid {
				t.status = runnable
				parent.kick()
				return
			}
		}
	}
}

func (p *process) notifyParent() {
	if p.parent == 0 {
		return
	}
	p.releaseParent()
	parent := byPID(p.parent)
	if parent == nil {
		return
	}
	status := signalInfo{code: 1, value: p.pid, status: p.exitCode & 255}
	if p.termSignal != 0 {
		status.code, status.status = 2, p.termSignal
	}
	parent.queueSignal(nil, sigChild, status)
	if a := parent.actions[sigChild]; a.handler == 1 || a.flags&saNoChildWait != 0 {
		parent.kick()
		return
	}
	for i := range parent.children {
		e := &parent.children[i]
		if e.pid == 0 {
			*e = childStatus{p.pid, p.pgid, p.exitCode & 255, p.termSignal, p.ran, p.sid}
			parent.kick()
			return
		}
	}
}

// Linux reports process transitions as wait status bits or as siginfo_t.
// Keeping the encoding here makes wait4 and waitid consume the same event.
func (p *process) waitResult(call, addr, usage, pid, reason, status, ran uint64) uint64 {
	if usage != 0 {
		out := p.words(usage, 18, vm.Write)
		if out == nil {
			return badAddress
		}
		clear(out)
		out[0], out[1] = ran/p.hz, ran%p.hz*1e6/p.hz
	}
	if call == 95 {
		if addr != 0 {
			info := p.words(addr, 16, vm.Write)
			if info == nil {
				return badAddress
			}
			clear(info)
			info[0], info[1], info[2], info[3] = sigChild, reason, pid, status
		}
		return 0
	}
	if addr != 0 {
		out := p.user(addr, 4, vm.Write)
		if out == nil {
			return badAddress
		}
		switch reason {
		case 1: // CLD_EXITED
			status <<= 8
		case 5: // CLD_STOPPED
			status = status<<8 | 0x7f
		case 6: // CLD_CONTINUED
			status = 0xffff
		}
		*(*uint32)(unsafe.Pointer(&out[0])) = uint32(status)
	}
	return pid
}

func (p *process) wait(t *thread, call, first uint64) uint64 {
	const (
		noHang    = 1
		stops     = 2
		exits     = 4
		continues = 8
		noWait    = 0x1000000
	)
	x := &t.x
	var pid, group uint64 // zero selects all
	addr, flags, usage := x[1], x[2], x[3]
	if call == 95 { // waitid
		addr, flags, usage = x[2], x[3], x[4]
		if flags&(stops|exits|continues) == 0 || flags&^(noHang|stops|exits|continues|noWait) != 0 {
			return invalid
		}
		switch first {
		case 0: // P_ALL
		case 1: // P_PID
			if int32(x[1]) <= 0 {
				return invalid
			}
			pid = x[1]
		case 2: // P_PGID
			if int32(x[1]) < 0 {
				return invalid
			}
			group = x[1]
			if group == 0 {
				group = p.pgid
			}
		default:
			return invalid
		}
	} else { // wait4
		if flags&^(noHang|stops|continues) != 0 {
			return invalid
		}
		flags |= exits
		id := int64(int32(first))
		switch {
		case id == 0:
			group = p.pgid
		case id > 0:
			pid = uint64(id)
		case id < -1:
			group = uint64(-id)
		}
	}
	if flags&exits != 0 {
		for i := range p.children {
			e := &p.children[i]
			if e.pid == 0 || pid != 0 && e.pid != pid || group != 0 && group != e.group {
				continue
			}
			reason, status := uint64(1), e.code
			if e.signal != 0 {
				reason, status = 2, e.signal
			}
			ret := p.waitResult(call, addr, usage, e.pid, reason, status, e.ran)
			if int64(ret) >= 0 && flags&noWait == 0 {
				p.childTicks += e.ran
				*e = childStatus{}
			}
			return ret
		}
	}
	found := false
	for _, q := range processes {
		if q == nil || q.parent != p.pid || pid != 0 && q.pid != pid || group != 0 && q.pgid != group {
			continue
		}
		found = true
		reason := uint64(5)
		if q.jobEvent == 0 {
			continue
		}
		if q.jobEvent == sigCont {
			if flags&continues == 0 {
				continue
			}
			reason = 6
		} else if flags&stops == 0 {
			continue
		}
		ret := p.waitResult(call, addr, usage, q.pid, reason, q.jobEvent, q.ran)
		if int64(ret) >= 0 && flags&noWait == 0 {
			q.jobEvent = 0
		}
		return ret
	}
	if !found {
		return noChild
	}
	if flags&noHang != 0 {
		if call == 95 && addr != 0 {
			b := p.user(addr, 128, vm.Write)
			if b == nil {
				return badAddress
			}
			clear(b)
		}
		return 0
	}
	t.waitCall, t.ioAddr = call, first
	t.status, t.deadline = childWait, 0
	thisCPU().yield = true
	return 0
}

func (p *process) wakeChild(t *thread) {
	p.activate()
	t.status = runnable
	t.result(p.wait(t, t.waitCall, t.ioAddr))
}
