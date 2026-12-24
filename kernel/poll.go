//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/vm"
)

// One epoll set for each process. Go uses edge-triggered socket events and
// an eventfd to wake its timer poll. The serial port uses blocking I/O.
const (
	epollFD       = 3
	eventFD       = 4
	edgeTriggered = 1 << 31
)

type interest struct {
	tag            uint64
	mask, reported uint32
	registered     bool
}

type poller struct {
	value   uint64
	event   interest
	sockets [socketFiles]socketFile
	top     int // no descriptor from here on is in use
}

func (p *process) poll(t *thread, n, fd, op, arg, last uint64) uint64 {
	switch n {
	case 19: // eventfd2
		p.poller.value = uint64(uint32(fd))
		return eventFD
	case 20: // epoll_create1
		return epollFD
	case 21: // epoll_ctl
		if fd != epollFD {
			return badFD
		}
		w := &p.poller.event
		if arg != eventFD {
			if p.socketID(arg) < 0 {
				return badFD
			}
			w = &p.sockets[arg-socketBase].watch
		}
		if op == 2 {
			*w = interest{}
			return 0
		}
		if op != 1 && op != 3 {
			return invalid
		}
		event := p.user(last, epollSize, vm.Read)
		if event == nil {
			return badAddress
		}
		tag := *(*uint64)(unsafe.Pointer(&event[epollSize-8]))
		mask := *(*uint32)(unsafe.Pointer(&event[0]))
		*w = interest{tag: tag, mask: mask | netstack.Error | netstack.Hangup, registered: true}
		return 0
	case 22: // epoll_pwait
		if fd != epollFD || arg == 0 {
			return invalid
		}
		serviceNetwork()
		if count := p.deliver(op, arg); count != 0 {
			return count
		}
		if last != 0 {
			t.deadline = 0
			if int32(last) > 0 {
				t.deadline = counter() + uint64(int32(last))*p.hz/1000
			}
			t.status = polling
			thisCPU().yield = true
		}
		return 0
	}
	return unsupported
}

func (p *process) deliver(addr, maxEvents uint64) uint64 {
	var count uint64
	for i := -1; i < p.top && count < maxEvents; i++ {
		w := &p.poller.event
		var ready uint32
		if i < 0 {
			if p.poller.value != 0 {
				ready = netstack.Readable
			}
		} else {
			f := &p.sockets[i]
			w = &f.watch
			if !w.registered {
				continue
			}
			ready = p.network.Events(f.socket - 1)
		}
		if !w.registered {
			continue
		}
		flags := ready & w.mask
		if w.mask&edgeTriggered != 0 {
			flags &^= w.reported
			w.reported &= ready
		}
		if flags == 0 {
			continue
		}
		p.activate() // the scheduler looks at all processes
		event := p.user(addr+count*epollSize, epollSize, vm.Write)
		if event == nil {
			return badAddress
		}
		*(*uint32)(unsafe.Pointer(&event[0])) = flags
		*(*uint64)(unsafe.Pointer(&event[epollSize-8])) = w.tag
		w.reported |= flags
		count++
	}
	return count
}

// wanted says whether a thread waits for an event that has happened. The
// process may belong to another CPU, so its memory is out of reach.
func (p *process) wanted() bool {
	waits := false
	for i := range p.threads {
		waits = waits || p.threads[i].status == polling
	}
	for i := 0; waits && i < p.top; i++ {
		if f := &p.sockets[i]; f.watch.registered && p.network.Events(f.socket-1)&f.watch.mask&^f.watch.reported != 0 {
			return true
		}
	}
	return false
}

func (p *process) wakePoll(t *thread) {
	if t.status == polling {
		if count := p.deliver(t.x[1], t.x[2]); count != 0 {
			t.result(count)
			t.status = runnable
			p.share()
		}
	}
}

func (p *process) event(addr, size uint64, write bool) uint64 {
	if size < 8 {
		return invalid
	}
	if write {
		src := p.words(addr, 1, vm.Read)
		if src == nil {
			return badAddress
		}
		p.poller.value += src[0]
		for i := range p.threads {
			p.wakePoll(&p.threads[i])
		}
	} else {
		if p.poller.value == 0 {
			return again
		}
		dst := p.words(addr, 1, vm.Write)
		if dst == nil {
			return badAddress
		}
		dst[0], p.poller.value = p.poller.value, 0
		p.poller.event.reported = 0
	}
	return 8
}
