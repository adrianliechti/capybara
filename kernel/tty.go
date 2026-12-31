//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/terminal"
	"github.com/adrianliechti/capybara/internal/vm"
)

// A line discipline with its window and foreground process group. The
// console of a guest has one, and so does each pseudo-terminal.
type tty struct {
	input    terminal.Input
	window   [4]uint16
	ttyGroup uint64
}

func (p *process) line(f *description) *tty {
	if f.kind == consoleFile {
		return &p.terminal().tty
	}
	return &p.app.ptys[f.id].tty
}

// hungUp says that no more input can arrive.
func (p *process) hungUp(f *description) bool {
	if f.kind == consoleFile {
		return p.hostShell() && p.host.eof
	}
	return !p.app.ptys[f.id].master
}

// controls returns the session that has this terminal.
func (p *process) controls(f *description) uint64 {
	if f.kind == consoleFile {
		return p.terminal().sid
	}
	return p.app.ptys[f.id].sid
}

func (p *process) initConsole() {
	// Roomette and the management programs already handle a raw console.
	p.input.Init(p.native() && (!p.hostShell() || p.host.tty))
	p.window, p.ttyGroup = [4]uint16{24, 80}, p.pgid
}

func (p *process) consoleSignal(sig uint64) { p.groupSignal(p.ttyGroup, sig) }

func (p *process) groupSignal(group, sig uint64) {
	for _, q := range processes {
		if q != nil && q.app == p.app && q.pgid == group && !q.exited {
			q.queueSignal(nil, sig, signalInfo{code: 128}) // SI_KERNEL
		}
	}
}

func (p *process) consoleByte(ch byte) {
	if sig := p.input.Put(ch, p.emit); sig != 0 {
		p.consoleSignal(uint64(sig))
	}
}

func (p *process) terminalIOCTL(f *description, request, arg uint64) uint64 {
	if f.kind == consoleFile && p.hostShell() && !p.host.tty {
		return notTTY
	}
	q, sid := p.line(f), p.controls(f)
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
			if f.kind == consoleFile {
				p.terminal().kick()
			} else {
				p.ptyChanged(f.id)
			}
		}
	case 0x540b: // TCFLSH
		if arg > 2 {
			return invalid
		}
		if arg != 1 {
			q.input.Flush()
		}
	case 0x540f, 0x5429: // TIOCGPGRP, TIOCGSID
		if sid != p.sid && f.kind != ptyMaster {
			return notTTY
		}
		id := q.ttyGroup
		if request == 0x5429 {
			id = sid
		}
		if !p.putInt(arg, id) {
			return badAddress
		}
	case 0x5410: // TIOCSPGRP
		if sid != p.sid {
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
			p.groupSignal(q.ttyGroup, 28) // SIGWINCH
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
	input := &p.line(f).input
	if wait, delay := input.Wait(size); wait && !p.hungUp(f) {
		if f.flags&nonblock == 0 {
			t.status, t.waitCall, t.deadline = reading, 63, 0
			if vector {
				t.waitCall = 65
			}
			t.ioAddr, t.ioSize = size, input.Pending()
			t.blocked = f
			f.refs++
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
	return p.copyConsole(f, addr, count, vector)
}

func (p *process) wakeConsole(t *thread, now uint64) {
	f := t.blocked
	input := &p.line(f).input
	if wait, delay := input.Wait(t.ioAddr); wait && !p.hungUp(f) {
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
	t.result(p.copyConsole(f, t.x[1], t.x[2], t.waitCall == 65))
	p.releaseWait(t)
}

func (p *process) copyConsole(f *description, addr, count uint64, vector bool) uint64 {
	input := &p.line(f).input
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
		if f.kind == ptySlave {
			p.ptyChanged(f.id)
		} else if p.hostShell() && !input.Readable() {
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
