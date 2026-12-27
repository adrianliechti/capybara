//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/vm"
)

const (
	scmRights      = 1
	scmCredentials = 2
	scmMaxFD       = 253
	msgCtrunc      = 8
)

// Linux uses eight-byte alignment for control records on both CPUs.
type controlHeader struct {
	length      uint64
	level, kind uint32
}

// Each record holds references to open descriptions, never the sender's
// descriptor numbers. The receiving socket owns the records, including
// while a new connection is waiting for accept.
type unixControl struct {
	next       *unixControl
	start, end uint64
	pid        uint64 // zero marks a free record
	count      int
	files      [scmMaxFD]*description
}

// Resolve the entire control block before committing any bytes or taking
// any references. A sender may supply several SCM_RIGHTS records.
func (p *process) parseControl(addr, size uint64, files *[scmMaxFD]*description) (int, uint64) {
	if size > 64<<10 {
		return 0, ^uint64(netstack.NoBuffer - 1)
	}
	data := p.user(addr, size, vm.Read)
	if data == nil {
		return 0, badAddress
	}
	count := 0
	for len(data) >= 16 {
		h := *(*controlHeader)(unsafe.Pointer(&data[0]))
		if h.length < 16 || h.length > uint64(len(data)) || h.level != 1 {
			return 0, invalid
		}
		body := data[16:h.length]
		switch h.kind {
		case scmRights:
			if len(body)/4 > len(files)-count {
				return 0, invalid
			}
			for len(body) >= 4 {
				fd := *(*uint32)(unsafe.Pointer(&body[0]))
				f := p.file(uint64(fd))
				if f == nil {
					return 0, badFD
				}
				// A cycle of sockets holding one another would need a
				// garbage collector independent of descriptor lifetimes.
				if f.unix != nil || f.vmHandle() {
					return 0, noOperation
				}
				files[count] = f
				count++
				body = body[4:]
			}
		case scmCredentials:
			if len(body) != 12 {
				return 0, invalid
			}
			if *(*[3]uint32)(unsafe.Pointer(&body[0])) != [3]uint32{uint32(p.pid), 0, 0} {
				return 0, notPermitted
			}
		default:
			return 0, invalid
		}
		data = data[min((h.length+7)&^7, uint64(len(data))):]
	}
	return count, 0
}

func (p *process) sendUnix(f *description, data []byte, receiver int, files []*description) (int, int) {
	if receiver < 0 {
		receiver = p.network.UnixPeer(f.id)
	}
	var to *unixSocket
	var m *unixControl
	if receiver >= 0 {
		to = &p.app.unix[receiver]
		if len(files) != 0 || to.passCred {
			// Credentials of consecutive stream writes from the same
			// sender need only one record. Rights always form a barrier.
			if tail := to.last; to.kind == netstack.UnixStream && len(files) == 0 && tail != nil &&
				tail.count == 0 && tail.pid == p.pid && tail.end == to.sent {
				m = tail
			} else {
				for i := range p.app.control {
					if p.app.control[i].pid == 0 {
						m = &p.app.control[i]
						break
					}
				}
				if m == nil {
					return 0, netstack.NoBuffer
				}
			}
		}
	}
	var n, err int
	if u := f.unix; u.kind == netstack.UnixGram {
		var name []byte
		if u.bound {
			name = u.local.bytes()
		}
		n, err = p.network.SendUnixgram(f.id, receiver, name, data)
	} else {
		n, err = p.network.Write(f.id, data, netstack.Endpoint{})
	}
	if err != 0 || to == nil || n == 0 && to.kind == netstack.UnixStream {
		return n, err
	}
	start := to.sent
	if to.kind == netstack.UnixStream {
		to.sent += uint64(n)
	} else {
		to.sent++
	}
	if m != nil {
		if m.pid == 0 {
			m.start, m.pid, m.count = start, p.pid, len(files)
			for i, file := range files {
				m.files[i] = file
				file.refs++
			}
			if to.first == nil {
				to.first = m
			} else {
				to.last.next = m
			}
			to.last = m
		}
		m.end = to.sent
	}
	return n, 0
}

// Stream reads may include earlier bytes but must stop at the end of
// the first send carrying rights. Do not mix different senders' credentials.
func (u *unixSocket) limitRead(dst []byte) []byte {
	if m := u.first; m != nil && u.kind == netstack.UnixStream {
		stop := m.end
		if u.passCred && u.read < m.start {
			stop = m.start
		}
		return dst[:min(uint64(len(dst)), stop-u.read)]
	}
	return dst
}

func (p *process) putControl(m *unixControl, credentials bool, out []byte, h []uint64) {
	if credentials {
		if len(out) < 28 {
			h[6] |= msgCtrunc
		}
		if len(out) < 16 {
			return
		}
		size := min(len(out), 32)
		clear(out[:size])
		*(*controlHeader)(unsafe.Pointer(&out[0])) = controlHeader{uint64(min(size, 28)), 1, scmCredentials}
		pid := uint32(m.pid)
		copy(out[16:], unsafe.Slice((*byte)(unsafe.Pointer(&pid)), 4))
		out, h[5] = out[size:], uint64(size)
	}
	if m.count == 0 {
		return
	}
	count := 0
	for count < m.count && len(out) >= 20+count*4 {
		fd := p.freeFD(0)
		if fd == tooManyFiles {
			break
		}
		file := m.files[count]
		file.refs++
		p.fds[fd] = fileDescriptor{file: file, cloexec: h[6]&msgCmsgCloexec != 0}
		p.top = max(p.top, int(fd)+1)
		*(*uint32)(unsafe.Pointer(&out[16+count*4])) = uint32(fd)
		count++
	}
	if count != m.count {
		h[6] |= msgCtrunc
	}
	if count != 0 {
		size := 16 + count*4
		*(*controlHeader)(unsafe.Pointer(&out[0])) = controlHeader{uint64(size), 1, scmRights}
		padded := min(len(out), (size+7)&^7)
		clear(out[size:padded])
		h[5] += uint64(padded)
	}
}

// Finish all user copies before releasing references. Dropping the last
// reference to an unlinked file can wait for disk I/O and release the lock.
func (p *process) receiveControl(u *unixSocket, n int, flags uint64, out []byte, h []uint64) {
	if u == nil || u.read == u.sent || n == 0 && u.kind == netstack.UnixStream {
		return
	}
	end := u.read + 1
	if u.kind == netstack.UnixStream {
		end = u.read + uint64(n)
	}
	m := u.first
	if m != nil && end > m.start && h != nil {
		p.putControl(m, u.passCred, out, h)
	}
	if flags&msgPeek != 0 {
		return
	}
	u.read = end
	if m == nil || end <= m.start {
		return
	}
	if end >= m.end || !u.passCred {
		u.first = m.next
		if u.first == nil {
			u.last = nil
		}
		m.next = nil
		p.releaseControl(m)
	} else if m.count != 0 {
		// A short read took the rights. Keep credentials for the remainder.
		files, count := m.files, m.count
		m.count = 0
		for _, file := range files[:count] {
			p.dropFile(file)
		}
	}
}

func (p *process) releaseControl(m *unixControl) {
	for m != nil {
		for _, f := range m.files[:m.count] {
			p.dropFile(f)
		}
		next := m.next
		m.next, m.count, m.pid = nil, 0, 0
		m = next
	}
}

func (u *unixSocket) discardControl(list *unixControl) *unixControl {
	if u.first != nil {
		u.last.next, list = list, u.first
	}
	u.first, u.last, u.read, u.listener = nil, nil, u.sent, 0
	return list
}

func (p *process) closeUnix(id int) {
	u := &p.app.unix[id]
	node := u.node
	list := u.discardControl(nil)
	if p.network.Accepting(id) {
		for i := range p.app.unix {
			if pending := &p.app.unix[i]; pending.listener == id+1 {
				list = pending.discardControl(list)
			}
		}
	}
	p.network.Close(id)
	p.releaseControl(list)
	if node != 0 {
		p.releaseNode(node)
	}
}
