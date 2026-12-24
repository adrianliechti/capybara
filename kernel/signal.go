//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/vm"

// The Linux kernel ABI has 64 signals and an eight-byte sigset, including
// on machines where libc would use a larger sigset_t.
const (
	sigKill  = 9
	sigSegv  = 11
	sigPipe  = 13
	sigChild = 17
	sigCont  = 18
	sigStop  = 19

	unblockable   = 1<<(sigKill-1) | 1<<(sigStop-1)
	stopSignals   = 15 << (sigStop - 1)
	saNoChildWait = 2
	saRestorer    = 0x04000000
	saOnStack     = 0x08000000
	saRestart     = 0x10000000
	saNoDefer     = 0x40000000
	saResetHand   = 0x80000000
	interrupted   = ^uint64(3)  // EINTR
	brokenPipe    = ^uint64(31) // EPIPE
	trampoline    = vdsoCode + vdsoSize
)

type action struct {
	handler, flags, restorer, mask uint64
}

// The first sender wins when a standard signal is already pending.
type signalInfo struct {
	code          int32
	value, status uint64 // sender pid or fault address, child status
}

type signalQueue struct {
	bits uint64
	info [64]signalInfo
}

type signals struct {
	actions [65]action
	pending signalQueue
	stopped bool
}

type threadSignals struct {
	pending      signalQueue
	syscall, arg uint64 // interrupted syscall for SA_RESTART
	savedMask    uint64
}

func sigbit(sig uint64) uint64 { return 1 << ((sig - 1) & 63) }

func (s signalInfo) write(dst []uint64, sig uint64) {
	dst[0], dst[1], dst[2], dst[3] = sig, uint64(uint32(s.code)), s.value, s.status
}

func (p *process) discardSignals(bits uint64) {
	p.pending.bits &^= bits
	for i := range p.threads[:p.threadEnd] {
		p.threads[i].pending.bits &^= bits
	}
}

func (p *process) sigaction(sig, addr, old, size uint64) uint64 {
	if size != 8 || sig == 0 || sig > 64 || addr != 0 && (sig == sigKill || sig == sigStop) {
		return invalid
	}
	var next action
	if addr != 0 {
		in := p.words(addr, 4, vm.Read)
		if in == nil {
			return badAddress
		}
		next = action{in[0], in[1], in[2], in[3] &^ unblockable}
	}
	a := &p.actions[sig]
	if old != 0 {
		out := p.words(old, 4, vm.Write)
		if out == nil {
			return badAddress
		}
		out[0], out[1], out[2], out[3] = a.handler, a.flags, a.restorer, a.mask
	}
	if addr != 0 {
		*a = next
		if next.ignored(sig) {
			p.discardSignals(sigbit(sig))
		}
	}
	return 0
}

func (p *process) sigmask(t *thread, how, addr, old, size uint64) uint64 {
	if size != 8 {
		return invalid
	}
	mask := t.mask
	if addr != 0 {
		in := p.words(addr, 1, vm.Read)
		if in == nil {
			return badAddress
		}
		switch how {
		case 0:
			mask |= in[0]
		case 1:
			mask &^= in[0]
		case 2:
			mask = in[0]
		default:
			return invalid
		}
	}
	if old != 0 {
		out := p.words(old, 1, vm.Write)
		if out == nil {
			return badAddress
		}
		out[0] = t.mask
	}
	t.mask = mask &^ unblockable
	return 0
}

func (t *thread) altFlags() uint64 {
	if t.altSize == 0 {
		return 2 // SS_DISABLE
	}
	if t.sp-t.alt < t.altSize {
		return 1 // SS_ONSTACK
	}
	return 0
}

func (p *process) altStack(t *thread, addr, old uint64) uint64 {
	flags := t.altFlags()
	sp, size := t.alt, t.altSize
	if addr != 0 {
		if flags == 1 {
			return notPermitted
		}
		in := p.words(addr, 3, vm.Read)
		if in == nil {
			return badAddress
		}
		switch uint32(in[1]) {
		case 2:
			sp, size = 0, 0
		case 0, 1:
			sp, size = in[0], in[2]
			if size < minAltStack || sp >= vm.Limit || size > vm.Limit-sp {
				return noMemory
			}
		default:
			return invalid
		}
	}
	if old != 0 {
		out := p.words(old, 3, vm.Write)
		if out == nil {
			return badAddress
		}
		out[0], out[1], out[2] = t.alt, flags, t.altSize
	}
	t.alt, t.altSize = sp, size
	return 0
}

func (a action) ignored(sig uint64) bool {
	return a.handler == 1 || a.handler == 0 && (sig == sigChild || sig == sigCont || sig == 23 || sig == 28)
}

func (p *process) interruptCPUs() {
	p.kick()
	for i, c := range cpus[:cpuCount] {
		if c != thisCPU() && c.active == p && i != p.cpu {
			sendKick(i)
		}
	}
}

func (p *process) terminate(sig uint64) {
	p.termSignal, p.exitCode, p.exited = sig, 128+sig, true
	p.interruptCPUs()
}

// A targeted signal stays with the named kernel thread, even while masked.
// A process signal is claimed by the first eligible thread at a safe point.
func (p *process) queueSignal(t *thread, sig uint64, info signalInfo) {
	if sig == 0 || p.exited {
		return
	}
	bit := sigbit(sig)
	switch {
	case sig == sigKill:
		p.terminate(sig)
		return
	case sig == sigCont:
		p.jobChange(sig)
		p.discardSignals(stopSignals)
	case bit&stopSignals != 0:
		p.discardSignals(sigbit(sigCont))
		if sig == sigStop {
			p.jobChange(sig)
			return
		}
	}
	a := p.actions[sig]
	if a.ignored(sig) && (t == nil || t.mask&bit == 0) {
		return
	}
	q := &p.pending
	if t != nil {
		q = &t.pending
	}
	if q.bits&bit == 0 {
		q.info[sig-1], q.bits = info, q.bits|bit
		p.interruptCPUs()
	}
}

// Linux-visible PIDs and groups live within the launching application's
// boundary. In particular, kill(-1, sig) cannot reach management or a VM.
func (p *process) kill(call, a, b, c uint64) uint64 {
	pid, sig := int64(int32(a)), b
	tid := a
	if call == 131 {
		tid, sig = b, c
		if pid <= 0 {
			return invalid
		}
	}
	if sig > 64 || call != 129 && int32(tid) <= 0 {
		return invalid
	}
	info := signalInfo{value: p.pid}
	if call != 129 {
		info.code = -6 // SI_TKILL
		for _, q := range processes {
			if q == nil || q.app != p.app || q.exited || call == 131 && q.pid != a {
				continue
			}
			for i := range q.threads[:q.threadEnd] {
				if t := &q.threads[i]; t.status != unused && t.tid == tid {
					q.queueSignal(t, sig, info)
					return 0
				}
			}
		}
		return noProcess
	}
	found := false
	for _, q := range processes {
		if q == nil || q.app != p.app || q.exited {
			continue
		}
		if pid > 0 && int64(q.pid) == pid || pid == 0 && q.pgid == p.pgid ||
			pid == -1 && q != p || pid < -1 && -pid == int64(q.pgid) {
			q.queueSignal(nil, sig, info)
			found = true
		}
	}
	if found {
		return 0
	}
	return noProcess
}

func (p *process) handleSignals(t *thread) {
	for {
		sig, info := p.takeSignal(t, ^t.mask)
		if sig == 0 {
			return
		}
		a := p.actions[sig]
		if a.ignored(sig) {
			continue
		}
		if a.handler == 0 {
			if sigbit(sig)&stopSignals != 0 {
				p.jobChange(sig)
			} else {
				p.terminate(sig)
			}
			return
		}
		p.activate()
		if t.status != runnable {
			if a.flags&saRestart != 0 && (t.status == childWait || t.status == reading || t.status == piping || t.status == lockWait || (t.status == waiting || t.status == descriptorWait) && t.deadline == 0) {
				t.x[8], t.x[0], t.pc = t.syscall, t.arg, t.pc-syscallSize
			} else {
				t.result(interrupted)
				if t.status == selecting {
					p.selectRemaining(t)
				}
				if t.status == sleeping && t.ioAddr != 0 {
					if ts := p.words(t.ioAddr, 2, vm.Write); ts != nil {
						left := system.nanoseconds(t.deadline - min(counter(), t.deadline))
						ts[0], ts[1] = left/1e9, left%1e9
					} else {
						t.result(badAddress)
					}
				}
			}
			if t.blocked != nil {
				p.dropFile(t.blocked)
				t.blocked = nil
			}
			t.status = runnable
		}
		p.signalHandler(t, sig, info)
		return
	}
}

// Keep frames on the user stack. A handler can leave with siglongjmp
// without ever calling rt_sigreturn. Such frames must not accumulate in
// the kernel, even when the next signal arrives on a different stack.
func (p *process) signalHandler(t *thread, sig uint64, info signalInfo) {
	a := p.actions[sig]
	if a.handler < 2 || a.handler >= vm.Limit || t.mask&sigbit(sig) != 0 {
		p.terminate(sig)
		return
	}
	alt := t.altFlags()
	top := t.sp - redZone
	onAlt := alt == 1
	if a.flags&saOnStack != 0 && alt == 0 {
		top = t.alt + t.altSize
		onAlt = true
	}
	addr := (top-frameSize)&^15 - frameBias
	if onAlt && addr < t.alt {
		p.terminate(sigSegv)
		return
	}
	out := p.words(addr, frameSize/8, vm.Write)
	if out == nil {
		p.terminate(sigSegv)
		return
	}
	clear(out)
	uc := out[contextOffset/8:]
	uc[2], uc[3], uc[4], uc[maskWord] = t.alt, alt, t.altSize, t.mask
	if t.restoreMask {
		uc[maskWord] = t.savedMask
		t.restoreMask = false
	}
	info.write(out[infoOffset/8:], sig)
	restorer := uint64(vdso + trampoline)
	if a.flags&saRestorer != 0 {
		restorer = a.restorer
	}
	t.saveContext(out, uc, addr, restorer)
	t.sp, t.pc = addr, a.handler
	t.x[0], t.x[1], t.x[2] = sig, addr+infoOffset, addr+contextOffset
	t.mask |= a.mask
	if a.flags&saNoDefer == 0 {
		t.mask |= sigbit(sig)
	}
	if a.flags&saResetHand != 0 {
		p.actions[sig] = action{}
	}
}

func (p *process) sigreturn(t *thread) uint64 {
	if t.sp&15 != 0 {
		p.terminate(sigSegv)
		return 0
	}
	in := p.words(t.sp-frameBias, frameSize/8, vm.Read)
	if in == nil {
		p.terminate(sigSegv)
		return 0
	}
	uc := in[contextOffset/8:]
	// The whole context is user-controlled. Restore only user registers
	// and keep privileged flags, exception state and TLS from the trap.
	t.mask = uc[maskWord] &^ unblockable
	result, ok := p.restoreContext(t, uc)
	if !ok || t.sp >= vm.Limit || t.pc >= vm.Limit {
		p.terminate(sigSegv)
		return 0
	}
	base, flags, size := uc[2], uint32(uc[3]), uc[4]
	if flags == 2 {
		t.alt, t.altSize = 0, 0
	} else if flags <= 1 && size >= minAltStack && base < vm.Limit && size <= vm.Limit-base {
		t.alt, t.altSize = base, size
	}
	return result
}

func (p *process) signalCall(t *thread, n, a, b, c, d uint64) uint64 {
	switch n {
	case 129, 130, 131:
		return p.kill(n, a, b, c)
	case 132:
		return p.altStack(t, a, b)
	case 133:
		if a == 0 {
			return badAddress
		}
		if err := p.waitMask(t, a, b); err != 0 {
			return err
		}
		t.status, t.deadline = suspending, 0
		thisCPU().yield = true
		return 0
	case 137:
		return p.sigtimedwait(t, a, b, c, d)
	case 134:
		return p.sigaction(a, b, c, d)
	case 135:
		return p.sigmask(t, a, b, c, d)
	case 136:
		if b != 8 {
			return invalid
		}
		out := p.words(a, 1, vm.Write)
		if out == nil {
			return badAddress
		}
		out[0] = (p.pending.bits | t.pending.bits) & t.mask
		return 0
	case 139:
		return p.sigreturn(t)
	}
	return unsupported
}

func (t *thread) pipeSignal(n uint64) bool {
	switch n {
	case 64, 66:
		return true
	case 206:
		return t.x[3]&msgNoSignal == 0
	case 211:
		return t.x[2]&msgNoSignal == 0
	}
	return false
}

// pselect6, ppoll, epoll_pwait and sigsuspend replace the mask atomically for
// the wait. On a signal, the frame restores the original mask.
func (p *process) waitMask(t *thread, addr, size uint64) uint64 {
	if addr == 0 {
		return 0
	}
	if size != 8 {
		return invalid
	}
	set := p.words(addr, 1, vm.Read)
	if set == nil {
		return badAddress
	}
	t.savedMask, t.restoreMask, t.mask = t.mask, true, set[0]&^unblockable
	return 0
}

func (t *thread) finishMask() {
	if t.restoreMask {
		t.mask, t.restoreMask = t.savedMask, false
	}
}

func (p *process) takeSignal(t *thread, eligible uint64) (uint64, signalInfo) {
	q := &t.pending
	bits := q.bits & eligible
	if bits == 0 {
		q = &p.pending
		bits = q.bits & eligible
		if bits == 0 {
			return 0, signalInfo{}
		}
	}
	sig := uint64(1)
	for bits&1 == 0 {
		bits >>= 1
		sig++
	}
	q.bits &^= sigbit(sig)
	return sig, q.info[sig-1]
}

func (p *process) takeWaitSignal(t *thread) uint64 {
	if (p.pending.bits|t.pending.bits)&t.waitSet == 0 {
		return 0
	}
	var out []uint64
	if t.ioAddr != 0 {
		p.activate()
		out = p.words(t.ioAddr, 16, vm.Write)
		if out == nil {
			return badAddress
		}
	}
	sig, info := p.takeSignal(t, t.waitSet)
	if out != nil {
		clear(out)
		info.write(out, sig)
	}
	return sig
}

func (p *process) sigtimedwait(t *thread, set, info, timeout, size uint64) uint64 {
	if size != 8 {
		return invalid
	}
	in := p.words(set, 1, vm.Read)
	if in == nil {
		return badAddress
	}
	t.waitSet, t.ioAddr = in[0]&^unblockable, info
	t.deadline = 0
	if timeout != 0 {
		when, err := p.relativeTimeout(timeout)
		if err != 0 {
			return err
		}
		t.deadline = when
	}
	if sig := p.takeWaitSignal(t); sig != 0 {
		return sig
	}
	if timeout != 0 && t.deadline <= counter() {
		return again
	}
	t.status = signalWait
	thisCPU().yield = true
	return 0
}
