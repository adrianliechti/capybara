//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/vm"
)

// Independent event loops may register the same socket. The set follows
// its open file description through dup and fork. Linux keys an interest
// by both the descriptor number and the original open file description.
const (
	edgeTriggered = 1 << 31
	oneShot       = 1 << 30
)

type epollSet struct {
	used        bool
	count, next int
	watches     [volumeBase]interest
}

type interest struct {
	file           *description
	fd             uint64
	tag            uint64
	mask, reported uint32
}

func (s *epollSet) remove(i int) {
	s.count--
	s.watches[i] = s.watches[s.count]
	s.watches[s.count] = interest{}
}

// A registration survives a close if the same open description still
// has a duplicate. Forget every registration before recycling its slot.
func (p *process) unwatch(f *description) {
	for i := range p.app.epolls {
		s := &p.app.epolls[i]
		for j := s.count - 1; j >= 0; j-- {
			if s.watches[j].file == f {
				s.remove(j)
			}
		}
	}
}

type poller struct {
	fds [volumeBase]fileDescriptor
	top int // no ordinary descriptor from here on is in use
}

func (p *process) poll(t *thread, n, fd, op, arg, last uint64) uint64 {
	switch n {
	case 19: // eventfd2
		if op&^(closeOnExec|nonblock|1) != 0 {
			return invalid
		}
		i := p.newFile(eventFile, 2|op&(closeOnExec|nonblock), int(op&1))
		if f := p.file(i); f != nil {
			f.pos = uint64(uint32(fd))
		}
		return i
	case 20: // epoll_create1
		if fd&^closeOnExec != 0 {
			return invalid
		}
		for i := range p.app.epolls {
			if !p.app.epolls[i].used {
				id := p.newFile(epollFile, fd, i)
				if int64(id) >= 0 {
					p.app.epolls[i].used = true
				}
				return id
			}
		}
		return tooManyFiles
	case 21: // epoll_ctl
		ep, f := p.file(fd), p.file(arg)
		if ep == nil || f == nil {
			return badFD
		}
		if ep.kind != epollFile || fd == arg || op < 1 || op > 3 {
			return invalid
		}
		switch f.kind {
		case eventFile, socketFile, pipeFile:
		default:
			return notPermitted
		}
		s := &p.app.epolls[ep.id]
		i := 0
		for i < s.count && (s.watches[i].file != f || s.watches[i].fd != arg) {
			i++
		}
		if op == 1 && i != s.count {
			return exists
		}
		if op != 1 && i == s.count {
			return noEntry
		}
		if op == 2 {
			s.remove(i)
			return 0
		}
		if i == len(s.watches) {
			return ^uint64(27) // ENOSPC
		}
		event := p.user(last, epollSize, vm.Read)
		if event == nil {
			return badAddress
		}
		tag := *(*uint64)(unsafe.Pointer(&event[epollSize-8]))
		mask := *(*uint32)(unsafe.Pointer(&event[0]))
		s.watches[i] = interest{file: f, fd: arg, tag: tag, mask: mask | netstack.Error | netstack.Hangup}
		if op == 1 {
			s.count++
		}
		return 0
	case 22, 441: // epoll_pwait and epoll_pwait2
		if p.kind(fd) != epollFile {
			return badFD
		}
		if arg == 0 || arg > 1<<31-1 {
			return invalid
		}
		if elfMachine != vm.MachineAMD64 || t.syscall != 232 { // old epoll_wait has only four arguments
			if err := p.waitMask(t, t.x[4], t.x[5]); err != 0 {
				return err
			}
		}
		t.deadline = 0
		if n == 441 {
			if last != 0 {
				when, err := p.relativeTimeout(last)
				if err != 0 {
					return err
				}
				t.deadline = when
			}
		} else if int32(last) >= 0 {
			t.deadline = counter() + uint64(int32(last))*p.hz/1000
		}
		serviceNetwork()
		ep := p.file(fd)
		if count := p.deliver(ep, op, arg); count != 0 {
			return count
		}
		if t.deadline == 0 || t.deadline > counter() {
			t.status, t.blocked = polling, ep
			ep.refs++
			thisCPU().yield = true
		}
		return 0
	}
	return unsupported
}

func (p *process) events(f *description) uint32 {
	switch f.kind {
	case epollFile:
		s := &p.app.epolls[f.id]
		for i := range s.watches[:s.count] {
			if p.pendingEvents(&s.watches[i]) != 0 {
				return netstack.Readable
			}
		}
	case eventFile:
		var flags uint32
		if f.pos != 0 {
			flags = netstack.Readable
		}
		if f.pos < ^uint64(1) {
			flags |= netstack.Writable
		}
		return flags
	case socketFile:
		return p.network.Events(f.id)
	case pipeFile:
		return f.pipe.events(f)
	}
	return 0
}

func (p *process) pendingEvents(w *interest) uint32 {
	ready := p.events(w.file)
	flags := ready & w.mask
	if w.mask&edgeTriggered != 0 {
		flags &^= w.reported
		w.reported &= ready
	}
	return flags
}

func (p *process) deliver(ep *description, addr, maxEvents uint64) uint64 {
	s := &p.app.epolls[ep.id]
	var count uint64
	for i := 0; i < s.count && count < maxEvents; i++ {
		if s.next >= s.count {
			s.next = 0
		}
		w := &s.watches[s.next]
		s.next++
		flags := p.pendingEvents(w)
		if flags == 0 {
			continue
		}
		p.activate()
		event := p.user(addr+count*epollSize, epollSize, vm.Write)
		if event == nil {
			if count != 0 {
				break
			}
			return badAddress
		}
		*(*uint32)(unsafe.Pointer(&event[0])) = flags
		*(*uint64)(unsafe.Pointer(&event[epollSize-8])) = w.tag
		w.reported |= flags
		if w.mask&oneShot != 0 {
			w.mask = 0
		}
		count++
	}
	return count
}

func (p *process) wanted() bool {
	if p.exited || p.execing || p.app == nil {
		return false
	}
	for i := range p.threads {
		t := &p.threads[i]
		if t.status == selecting || t.status == descriptorWait && p.events(t.blocked)&(uint32(t.ioSize)|netstack.Error|netstack.Hangup) != 0 {
			return true
		}
		if t.status == polling && p.events(t.blocked) != 0 {
			return true
		}
	}
	return false
}

func (p *process) wakePoll(t *thread) {
	if t.status == selecting {
		if n := p.pollDescriptors(t.ioAddr, t.ioSize); n != 0 {
			t.status = runnable
			t.result(n)
		}
	}
	if t.status == polling {
		if count := p.deliver(t.blocked, t.x[1], t.x[2]); count != 0 {
			p.dropFile(t.blocked)
			t.blocked = nil
			t.result(count)
			t.status = runnable
			p.share()
		}
	}
}

// An operation may drain and refill a buffer between poll calls. Record
// falling edges immediately, including for duplicates held by a child.
func (p *process) settle(f *description) {
	ready := p.events(f)
	for i := range p.app.epolls {
		s := &p.app.epolls[i]
		for j := range s.watches[:s.count] {
			if w := &s.watches[j]; w.file == f {
				w.reported &= ready
			}
		}
	}
}

func (p *process) event(f *description, addr, size uint64, write bool) uint64 {
	if size < 8 {
		return invalid
	}
	if write {
		src := p.words(addr, 1, vm.Read)
		if src == nil {
			return badAddress
		}
		if src[0] == ^uint64(0) {
			return invalid
		}
		if ^uint64(0)-f.pos <= src[0] {
			return again
		}
		f.pos += src[0]
		for i := range p.threads {
			p.wakePoll(&p.threads[i])
		}
	} else {
		if f.pos == 0 {
			return again
		}
		dst := p.words(addr, 1, vm.Write)
		if dst == nil {
			return badAddress
		}
		if f.id == 1 { // EFD_SEMAPHORE
			dst[0], f.pos = 1, f.pos-1
		} else {
			dst[0], f.pos = f.pos, 0
		}
		p.settle(f)
	}
	return 8
}

// A pollfd is an int32 and two shorts on both architectures. Never
// keep pointers to it across a sleep, another thread may munmap it.
func (p *process) pollDescriptors(addr, count uint64) uint64 {
	if count == 0 {
		return 0
	}
	p.activate()
	list := p.words(addr, count, vm.Write)
	if list == nil {
		return badAddress
	}
	var ready uint64
	for i, item := range list {
		fd := int32(item)
		requested := uint32(uint16(item>>32)) | netstack.Hangup | netstack.Error
		var events uint32
		if fd >= 0 {
			f := p.file(uint64(fd))
			switch {
			case f == nil:
				events = 0x20 // POLLNVAL
			case f.kind == consoleFile:
				term := p.terminal()
				if term.head != term.tail {
					events = netstack.Readable
				}
				if f.flags&3 != 0 {
					events |= netstack.Writable
				}
				events &= requested
			case f.kind == socketFile || f.kind == eventFile || f.kind == pipeFile || f.kind == epollFile:
				events = p.events(f) & requested
			default:
				events = (netstack.Readable | netstack.Writable) & requested
			}
		}
		list[i] = item&0xffffffffffff | uint64(events)<<48
		if events != 0 {
			ready++
		}
	}
	return ready
}

func (p *process) pollMany(t *thread, addr, count, timeout, mask, size uint64, millis bool) uint64 {
	if count > p.softFiles {
		return invalid
	}
	var when uint64
	if millis {
		if int32(timeout) >= 0 {
			when = counter() + uint64(int32(timeout))*p.hz/1000
		}
	} else if timeout != 0 {
		var err uint64
		if when, err = p.relativeTimeout(timeout); err != 0 {
			return err
		}
	}
	if err := p.waitMask(t, mask, size); err != 0 {
		return err
	}
	serviceNetwork()
	if n := p.pollDescriptors(addr, count); n != 0 || when != 0 && when <= counter() {
		return n
	}
	t.status, t.ioAddr, t.ioSize, t.deadline = selecting, addr, count, when
	thisCPU().yield = true
	return 0
}
