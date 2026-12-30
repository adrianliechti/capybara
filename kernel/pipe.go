//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/buffer"
	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/vm"
)

// A pipe holds one page. Writes of at most PIPE_BUF are indivisible.
// There are two open descriptions, no matter how many descriptors name them.
type pipe struct {
	page           uint64
	head, used     int
	reader, writer *description
	busy           bool                           // a splice is using this page during disk I/O
	turn           struct{ next, serving uint32 } // serializes parallel transfers on this pipe
	_              [72]byte                       // keep the turns of two busy pipes on different cache lines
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
		if int64(r) < 0 {
			frames.ReleasePage(page)
			q.page = 0
			return r
		}
		q.reader = p.file(r)
		q.reader.pipe = q
		w := p.newFile(pipeFile, flags|1, i)
		if int64(w) < 0 {
			p.closeFD(r)
			return w
		}
		q.writer = p.file(w)
		q.writer.pipe = q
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
		q.read(dst)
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
		q.write(src)
	}
	p.pipeChanged(f)
	return count
}

func (q *pipe) read(dst []byte) {
	b := physicalMemory(q.page, pageSize)
	n := buffer.Copy(dst, b[q.head:])
	buffer.Copy(dst[n:], b)
	q.head = (q.head + len(dst)) % pageSize
	q.used -= len(dst)
}

func (q *pipe) write(src []byte) {
	b := physicalMemory(q.page, pageSize)
	tail := (q.head + q.used) % pageSize
	n := buffer.Copy(b[tail:], src)
	buffer.Copy(b, src[n:])
	q.used += len(src)
}

// The caller holds shared access to the process, descriptor and page
// tables. Local sockets check their own readiness rules. Leave pipe
// faults, short transfers, wakeups and edges to ordinary dispatch.
func (p *process) parallelIO(c *processor, fd, addr, size uint64, write bool) (uint64, bool) {
	if p.exited || p.stopped || p.execing || size == 0 || size > pageSize {
		return 0, false
	}
	f := p.file(fd)
	if !f.permitsIO(write) {
		return 0, false
	}
	if f.kind != pipeFile {
		return p.parallelLocal(f, addr, size, write)
	}
	q := f.pipe
	// A writer invalidates this check before any waiter, watcher,
	// splice or endpoint can change. Only the ring can change under us.
	if c.checked != q {
		if q.busy || q.reader == nil || q.writer == nil || q.reader.watches != 0 || q.writer.watches != 0 || p.waitsForPipe(q) {
			return 0, false
		}
		if p.app.refs > 1 {
			for _, other := range processes {
				if other != nil && other != p && other.app == p.app && other.waitsForPipe(q) {
					return 0, false
				}
			}
		}
		c.checked = q
	}
	if !p.resident(addr, size, !write) {
		return 0, false
	}
	acquire(&q.turn)
	ok := false
	if write {
		if size <= uint64(pageSize-q.used) {
			q.write(raw(addr, size))
			ok = true
		}
	} else if size <= uint64(q.used) {
		q.read(raw(addr, size))
		ok = true
	}
	releaseLock(&q.turn)
	return size, ok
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
