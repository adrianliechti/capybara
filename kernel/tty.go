//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/terminal"
	"github.com/adrianliechti/capybara/internal/vm"
)

func (p *process) initConsole() {
	// Roomette and the management programs already handle a raw console.
	p.input.Init(p.native() && (!p.hostShell() || p.host.tty))
	p.window, p.ttyGroup = [4]uint16{24, 80}, p.pgid
}

func (p *process) consoleSignal(sig uint64) {
	for _, q := range processes {
		if q != nil && q.app == p.app && q.pgid == p.ttyGroup && !q.exited {
			q.queueSignal(nil, sig, signalInfo{code: 128}) // SI_KERNEL
		}
	}
}

func (p *process) consoleByte(ch byte) {
	if sig := p.input.Put(ch, p.emit); sig != 0 {
		p.consoleSignal(uint64(sig))
	}
}

func (p *process) terminalIOCTL(request, arg uint64) uint64 {
	const notTTY = ^uint64(24) // ENOTTY
	if p.hostShell() && !p.host.tty {
		return notTTY
	}
	q := p.terminal()
	switch request {
	case 0x5401, 0x5402, 0x5403, 0x5404: // TCGETS, TCSETS, TCSETSW, TCSETSF
		access := uint64(vm.Read)
		if request == 0x5401 {
			access = vm.Write
		}
		b := p.user(arg, uint64(unsafe.Sizeof(terminal.Termios{})), access)
		if b == nil {
			return badAddress
		}
		mode := (*terminal.Termios)(unsafe.Pointer(&b[0]))
		if request == 0x5401 {
			*mode = q.input.Mode()
		} else {
			if request == 0x5404 {
				q.input.Flush()
			}
			q.input.Set(*mode)
			q.kick()
		}
	case 0x540b: // TCFLSH
		if arg > 2 {
			return invalid
		}
		if arg != 1 {
			q.input.Flush()
		}
	case 0x540f, 0x5429: // TIOCGPGRP, TIOCGSID
		if q.sid != p.sid {
			return notTTY
		}
		id := q.ttyGroup
		if request == 0x5429 {
			id = q.sid
		}
		if !p.putInt(arg, id) {
			return badAddress
		}
	case 0x5410: // TIOCSPGRP
		if q.sid != p.sid {
			return notTTY
		}
		b := p.user(arg, 4, vm.Read)
		if b == nil {
			return badAddress
		}
		group := *(*int32)(unsafe.Pointer(&b[0]))
		if group < 0 {
			return invalid
		}
		for _, target := range processes {
			if target != nil && target.app == p.app && target.pgid == uint64(group) && !target.exited {
				if target.sid != p.sid {
					return notPermitted
				}
				q.ttyGroup = target.pgid
				return 0
			}
		}
		return noProcess
	case 0x5413, 0x5414: // TIOCGWINSZ, TIOCSWINSZ
		access := uint64(vm.Write)
		if request == 0x5414 {
			access = vm.Read
		}
		b := p.user(arg, 8, access)
		if b == nil {
			return badAddress
		}
		size := (*[4]uint16)(unsafe.Pointer(&b[0]))
		if request == 0x5413 {
			*size = q.window
		} else if value := *size; q.window != value {
			q.window = value
			q.consoleSignal(28) // SIGWINCH
		}
	default:
		return notTTY
	}
	return 0
}

// Preserve a readv across a sleep as a single request. A canonical line
// can span several buffers and a read must never consume the next line.
func (p *process) readConsole(t *thread, f *description, addr, count uint64, vector bool) uint64 {
	if count == 0 {
		return 0
	}
	size := count
	if vector {
		v := p.words(addr, count*2, vm.Read)
		if v == nil {
			return badAddress
		}
		size = 0
		for i := range count {
			n := v[2*i+1]
			if n > 1<<63-1-size {
				return invalid
			}
			size += n
		}
		if size == 0 {
			return 0
		}
	}
	input := &p.terminal().input
	if wait, delay := input.Wait(size); wait && (!p.hostShell() || !p.host.eof) {
		if f.flags&nonblock == 0 {
			t.status, t.waitCall, t.deadline = reading, 63, 0
			if vector {
				t.waitCall = 65
			}
			t.ioAddr, t.ioSize = size, input.Pending()
			if delay != 0 {
				t.deadline = counter() + delay*p.hz/10
			}
			thisCPU().yield = true
			return 0
		}
		if input.Pending() == 0 {
			return again
		}
	}
	return p.copyConsole(addr, count, vector)
}

func (p *process) wakeConsole(t *thread, now uint64) {
	input := &p.terminal().input
	if wait, delay := input.Wait(t.ioAddr); wait && (!p.hostShell() || !p.host.eof) {
		if delay == 0 {
			t.deadline = 0
		} else if t.deadline == 0 || t.ioSize != input.Pending() {
			t.deadline = now + delay*p.hz/10
		}
		t.ioSize = input.Pending()
		if t.deadline == 0 || now < t.deadline {
			return
		}
	}
	p.activate()
	t.status = runnable
	t.result(p.copyConsole(t.x[1], t.x[2], t.waitCall == 65))
}

func (p *process) copyConsole(addr, count uint64, vector bool) uint64 {
	input := &p.terminal().input
	if input.Pending() == 0 {
		return 0
	}
	var v []uint64
	if vector {
		v = p.words(addr, 2*count, vm.Read)
		if v == nil {
			return badAddress
		}
	}
	done := uint64(0)
	for {
		if vector {
			if len(v) == 0 {
				break
			}
			addr, count, v = v[0], v[1], v[2:]
			if count == 0 {
				continue
			}
		}
		dst := p.user(addr, min(count, input.Pending()), vm.Write)
		if dst == nil {
			if done == 0 {
				return badAddress
			}
			break
		}
		n, end := input.Read(dst)
		// All the console descriptions use one terminal. Rearm an
		// edge-triggered stdin watch after a read drains that terminal.
		if p.hostShell() && !input.Readable() {
			for i := range p.app.fileEnd {
				f := p.app.description(i)
				if f.refs != 0 && f.kind == consoleFile {
					p.settle(f)
				}
			}
		}
		done += uint64(n)
		if end || !vector {
			break
		}
	}
	return done
}
