//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/vm"
)

// A pipe holds one page. Writes of at most PIPE_BUF are indivisible.
// There are two open descriptions, no matter how many descriptors name them.
type pipe struct {
	page           uint64
	head, used     int
	reader, writer *description
	busy           bool // a splice is using this page during disk I/O
}

func (p *process) newPipe(addr, flags uint64) uint64 {
	if flags&^(nonblock|closeOnExec) != 0 {
		return invalid
	}
	out := p.words(addr, 1, vm.Write)
	if out == nil {
		return badAddress
	}
	for i := range p.app.pipes {
		q := &p.app.pipes[i]
		if q.page != 0 {
			continue
		}
		page := frames.Page()
		if page == 0 {
			return noMemory
		}
		*q = pipe{page: page}
		r := p.newFile(pipeFile, flags, i)
		w := p.newFile(pipeFile, flags|1, i)
		if r == tooManyFiles || w == tooManyFiles {
			if r != tooManyFiles {
				q.reader = p.file(r)
				q.reader.pipe = q
				p.closeFD(r)
			} else {
				frames.ReleasePage(page)
				q.page = 0
			}
			return tooManyFiles
		}
		q.reader, q.writer = p.file(r), p.file(w)
		q.reader.pipe, q.writer.pipe = q, q
		out[0] = r | w<<32
		return 0
	}
	return tooManyFiles
}

func (q *pipe) close(f *description) {
	if q.reader == f {
		q.reader = nil
	} else {
		q.writer = nil
	}
	if q.reader == nil && q.writer == nil {
		if !frames.ReleasePage(q.page) {
			panicText("pipe page is not in use")
		}
		q.page = 0
	}
}

func (q *pipe) events(f *description) uint32 {
	if q.busy {
		return 0
	}
	var ready uint32
	if q.reader == f {
		if q.used != 0 {
			ready |= netstack.Readable
		}
		if q.writer == nil {
			ready |= netstack.Hangup | netstack.Readable
		}
	} else {
		// A writable notification guarantees room for PIPE_BUF bytes.
		// Otherwise an atomic write could get EAGAIN without a new edge.
		if q.used == 0 {
			ready |= netstack.Writable
		}
		if q.reader == nil {
			ready |= netstack.Error
		}
	}
	return ready
}

func (p *process) pipeIO(t *thread, fd, addr, size uint64, write bool) uint64 {
	f := p.file(fd)
	if size == 0 {
		return 0
	}
	result := p.pipeTransfer(f, addr, size)
	if result != again || f.flags&nonblock != 0 || t == nil {
		return result
	}
	t.blocked, t.ioAddr, t.ioSize = f, addr, size
	f.refs++
	t.status, t.deadline = piping, 0
	thisCPU().yield = true
	return 0
}

func (p *process) pipeTransfer(f *description, addr, size uint64) uint64 {
	q := f.pipe
	if q.busy {
		return again
	}
	b := physicalMemory(q.page, pageSize)
	var count uint64
	if f == q.reader {
		if q.used == 0 {
			if q.writer == nil {
				return 0
			}
			return again
		}
		count = min(size, uint64(q.used))
		dst := p.user(addr, count, vm.Write)
		if dst == nil {
			return badAddress
		}
		n := copy(dst, b[q.head:])
		copy(dst[n:], b)
		q.head = (q.head + int(count)) % pageSize
		q.used -= int(count)
	} else {
		if q.reader == nil {
			return brokenPipe
		}
		count = min(size, uint64(pageSize-q.used))
		if count == 0 || count < size && size <= pageSize {
			return again
		}
		src := p.user(addr, count, vm.Read)
		if src == nil {
			return badAddress
		}
		n := copy(b[(q.head+q.used)%pageSize:], src)
		copy(b, src[n:])
		q.used += int(count)
	}
	p.pipeChanged(f)
	return count
}

func (p *process) pipeChanged(f *description) {
	p.settle(f)
	cpu := int(thisCPU().index)
	for _, other := range processes {
		if other != nil && other.app == p.app && other.cpu != cpu && other.waitsForPipe(f.pipe) {
			other.kick()
		}
	}
}

// A thread can copy data through its own pipe on a different CPU.
// Interrupt the home CPU only if it might need to wake a waiter.
func (p *process) waitsForPipe(q *pipe) bool {
	for i := range p.threads[:p.threadEnd] {
		t := &p.threads[i]
		switch t.status {
		case piping:
			if t.blocked == q.reader || t.blocked == q.writer {
				return true
			}
		case polling, pollList, selecting, descriptorWait:
			// A poll or splice can depend on more than one descriptor.
			return true
		}
	}
	return false
}

func (p *process) wakePipe(t *thread) {
	f := t.blocked
	if f.pipe.reader == f && f.pipe.used == 0 && f.pipe.writer != nil {
		return
	}
	p.activate()
	if result := p.pipeTransfer(f, t.ioAddr, t.ioSize); result != again {
		t.status, t.blocked = runnable, nil
		if result == brokenPipe {
			p.queueSignal(t, sigPipe, signalInfo{value: p.pid})
		}
		t.result(result)
		p.dropFile(f)
	}
}
