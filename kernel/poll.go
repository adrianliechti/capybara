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

var _ [pageSize - watchesPerPage*unsafe.Sizeof(interest{})]byte

type epollSet struct {
	used        bool
	count, next int
	watches     [volumeBase / watchesPerPage]*[watchesPerPage]interest
}

type interest struct {
	file           *description
	fd             uint64
	tag            uint64
	mask, reported uint32
}

const watchesPerPage = 128

func (s *epollSet) watch(i int) *interest {
	return &s.watches[i/watchesPerPage][i%watchesPerPage]
}

func (s *epollSet) close(a *application) {
	for i := range s.count {
		s.watch(i).file.watches--
	}
	for _, page := range s.watches {
		if page != nil {
			a.dropTablePage(unsafe.Pointer(page))
		}
	}
	*s = epollSet{}
}

func (s *epollSet) remove(i int) {
	s.watch(i).file.watches--
	s.count--
	*s.watch(i) = *s.watch(s.count)
	*s.watch(s.count) = interest{}
}

// A file usually has just one watch. Cache its indices so the hint
// survives the release of a table page. Always validate it, since
// removing another interest can move this one to a different slot.
func (p *process) soleWatch(f *description) *interest {
	if f.watches == 1 {
		s := &p.app.epolls[f.watchSet]
		if i := int(f.watchIndex); i < s.count && s.watch(i).file == f {
			return s.watch(i)
		}
	}
	return nil
}

// A registration survives a close if the same open description still
// has a duplicate. Forget every registration before recycling its slot.
func (p *process) unwatch(f *description) {
	if p.soleWatch(f) != nil {
		p.app.epolls[f.watchSet].remove(int(f.watchIndex))
		return
	}
	for i := range p.app.epolls {
		s := &p.app.epolls[i]
		for j := s.count - 1; j >= 0; j-- {
			if s.watch(j).file == f {
				s.remove(j)
			}
		}
	}
}

type poller struct {
	fds     [volumeBase]fileDescriptor
	firstFD uint64 // no free descriptor below this one
	top     int    // no ordinary descriptor from here on is in use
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
		if ep == nil || f == nil || f.flags&pathOnly != 0 {
			return badFD
		}
		if ep.kind != epollFile || fd == arg || op < 1 || op > 3 {
			return invalid
		}
		switch f.kind {
		case eventFile, socketFile, pipeFile, ptyMaster, ptySlave, cardFile, eventsFile:
		case consoleFile:
			if !p.hostShell() {
				return notPermitted
			}
		default:
			return notPermitted
		}
		s := &p.app.epolls[ep.id]
		i := s.count
		if f.watches != 0 {
			i = 0
			for i < s.count && (s.watch(i).file != f || s.watch(i).fd != arg) {
				i++
			}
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
		if i == volumeBase {
			return ^uint64(27) // ENOSPC
		}
		event := p.user(last, epollSize, vm.Read)
		if event == nil {
			return badAddress
		}
		tag := *(*uint64)(unsafe.Pointer(&event[epollSize-8]))
		mask := *(*uint32)(unsafe.Pointer(&event[0]))
		page := &s.watches[i/watchesPerPage]
		if *page == nil {
			*page = (*[watchesPerPage]interest)(p.app.tablePage(p.limit))
			if *page == nil {
				return noMemory
			}
		}
		f.watchSet, f.watchIndex = uint8(ep.id), uint16(i)
		*s.watch(i) = interest{file: f, fd: arg, tag: tag, mask: mask | netstack.Error | netstack.Hangup}
		if op == 1 {
			f.watches++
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
	if f.flags&pathOnly != 0 {
		return netstack.Error
	}
	switch f.kind {
	case epollFile:
		s := &p.app.epolls[f.id]
		for i := range s.count {
			if p.pendingEvents(s.watch(i)) != 0 {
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
	case ptyMaster, ptySlave:
		return p.ptyEvents(f)
	case cardFile:
		if c := &cards.files[f.id]; c.head != c.tail {
			return netstack.Readable
		}
	case eventsFile:
		if inputs[f.id].Ready(f.pos) {
			return netstack.Readable
		}
	case consoleFile:
		var flags uint32
		if p.terminal().input.Readable() || p.hostShell() && p.host.eof {
			flags = netstack.Readable
		}
		if f.flags&3 != 0 && (!p.hostShell() || p.host.room() >= 2) {
			flags |= netstack.Writable
		}
		return flags
	default:
		return netstack.Readable | netstack.Writable
	}
	return 0
}

func (p *process) pendingEvents(w *interest) uint32 {
	ready := p.events(w.file)
	flags := ready & w.mask
	if w.mask&edgeTriggered != 0 {
		// A new edge queues the descriptor. Delivery then samples all
		// its current events, including other bits that stayed ready.
		w.reported &= ready
		if flags&^w.reported == 0 {
			return 0
		}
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
		w := s.watch(s.next)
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
	for i := range p.threads[:p.threadEnd] {
		t := &p.threads[i]
		if t.status == pollList || t.status == selecting || t.status == descriptorWait && p.ioReady(t) {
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
		if n, done := p.selectReady(t); done {
			t.status = runnable
			t.result(n)
		}
	}
	if t.status == pollList {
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
	if f.watches != 0 {
		p.retainEvents(f, p.events(f))
	}
}

func (p *process) retainEvents(f *description, ready uint32) {
	if f.watches == 0 {
		return
	}
	if w := p.soleWatch(f); w != nil {
		w.reported &= ready
		return
	}
	for i := range p.app.epolls {
		s := &p.app.epolls[i]
		for j := range s.count {
			if w := s.watch(j); w.file == f {
				w.reported &= ready
				if f.watches == 1 {
					f.watchSet, f.watchIndex = uint8(i), uint16(j)
					return
				}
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
		p.signalEvent(f, src[0])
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
		p.retainEvents(f, p.events(f)&^netstack.Writable)
	}
	return 8
}

func (p *process) signalEvent(f *description, value uint64) {
	f.pos += value
	if f.pos != 0 && p.hyp.irqEvent(f) {
		f.pos = 0
	}
	// Linux wakes readers on each eventfd write. An edge-triggered
	// loop may rely on a new notification without draining it.
	p.retainEvents(f, p.events(f)&^netstack.Readable)
	for i := range p.threads[:p.threadEnd] {
		p.wakePoll(&p.threads[i])
	}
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
			if f := p.file(uint64(fd)); f == nil {
				events = 0x20 // POLLNVAL
			} else {
				events = p.events(f) & requested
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
	t.status, t.ioAddr, t.ioSize, t.deadline = pollList, addr, count, when
	thisCPU().yield = true
	return 0
}

// Linux select takes a timeval. pselect6 takes a timespec and a pointer
// to a pair holding the signal mask address and size.
func (t *thread) legacySelect() bool {
	return elfMachine == vm.MachineAMD64 && t.syscall == 23
}

func (p *process) selectFiles(t *thread) uint64 {
	if int32(t.arg) < 0 {
		return invalid
	}
	t.ioSize = min(uint64(uint32(t.arg)), volumeBase)
	t.deadline = 0
	if t.x[4] != 0 {
		ts := p.words(t.x[4], 2, vm.Read)
		if ts == nil {
			return badAddress
		}
		units := uint64(1e9)
		if t.legacySelect() {
			units = 1e6
		}
		ticks, ok := p.ticks(ts[0], ts[1], units)
		if !ok {
			return invalid
		}
		t.deadline = counter() + ticks
	}
	if !t.legacySelect() && t.x[5] != 0 {
		set := p.words(t.x[5], 2, vm.Read)
		if set == nil {
			return badAddress
		}
		if err := p.waitMask(t, set[0], set[1]); err != 0 {
			return err
		}
	}
	serviceNetwork()
	if n, done := p.selectReady(t); done {
		return n
	}
	t.status = selecting
	thisCPU().yield = true
	return 0
}

func (p *process) selectRemaining(t *thread) {
	if t.x[4] == 0 {
		return
	}
	if ts := p.words(t.x[4], 2, vm.Write); ts != nil {
		left := system.nanoseconds(t.deadline - min(counter(), t.deadline))
		ts[0], ts[1] = left/1e9, left%1e9
		if t.legacySelect() {
			ts[1] /= 1000
		}
	}
}

// Revalidate each fd_set after a sleep. They are both input and output,
// so only overwrite them when returning to the caller, including timeout.
func (p *process) selectReady(t *thread) (uint64, bool) {
	p.activate()
	var sets [3][]uint64
	var result [3][(volumeBase + 63) / 64]uint64
	var ready uint64
	words := (t.ioSize + 63) / 64
	for i, mask := range [3]uint32{netstack.Readable | netstack.Hangup | netstack.Error, netstack.Writable | netstack.Error, 2} {
		if t.x[1+i] == 0 || words == 0 {
			continue
		}
		bits := p.words(t.x[1+i], words, vm.Write)
		if bits == nil {
			return badAddress, true
		}
		sets[i] = bits
		for fd := uint64(0); fd < t.ioSize; fd++ {
			bit := uint64(1) << (fd & 63)
			if bits[fd/64]&bit == 0 {
				continue
			}
			f := p.file(fd)
			if f == nil {
				return badFD, true
			}
			if p.events(f)&mask != 0 {
				result[i][fd/64] |= bit
				ready++
			}
		}
	}
	if ready == 0 && (t.deadline == 0 || counter() < t.deadline) {
		return 0, false
	}
	for i, bits := range sets {
		copy(bits, result[i][:])
	}
	p.selectRemaining(t)
	return ready, true
}

// Event counters change only with exclusive access. A yield cannot
// wake an epoll waiter whose interests are all idle counters. Never
// sample sockets or alter edge state with shared access.
func (p *process) idleEpoll(f *description) bool {
	if f == nil || f.kind != epollFile {
		return false
	}
	s := &p.app.epolls[f.id]
	if s.count > 8 {
		return false
	}
	for i := range s.count {
		w := s.watch(i)
		if w.file.kind != eventFile || p.events(w.file)&w.mask != 0 {
			return false
		}
	}
	return true
}
