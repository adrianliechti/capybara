//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/vm"
)

// Linux socket ABI. IPv6, raw sockets
// and arbitrary socket options are unsupported. A process with Capybara's
// address may only listen on the ports that its configuration forwards.
const (
	maxSockets     = 128 // of all
	afUnix         = 1
	afInet         = 2
	sockStream     = 1
	sockDgram      = 2
	noFamily       = ^uint64(96) // EAFNOSUPPORT
	noProtocol     = ^uint64(92) // EPROTONOSUPPORT
	noOption       = ^uint64(91) // ENOPROTOOPT
	msgPeek        = 2
	msgTrunc       = 0x20
	msgDontWait    = 0x40
	msgNoSignal    = 0x4000
	msgCmsgCloexec = 0x40000000
	connectPending = ^uint64(netstack.InProgress - 1)
)

func (p *process) socketPair(family, kind, proto, addr uint64) uint64 {
	if family != afUnix {
		return noFamily
	}
	typ := kind &^ (nonblock | closeOnExec)
	if typ != sockStream && typ != sockDgram && typ != netstack.UnixPacket || proto != 0 {
		return noProtocol
	}
	out := p.words(addr, 1, vm.Write)
	if out == nil {
		return badAddress
	}
	i, j, err := p.network.SocketPair(p.app.scope, byte(typ))
	if err != 0 {
		return -uint64(err)
	}
	flags := 2 | kind&(nonblock|closeOnExec)
	a := p.newFile(socketFile, flags, i)
	if int64(a) < 0 {
		p.network.Close(i)
		p.network.Close(j)
		return a
	}
	b := p.newFile(socketFile, flags, j)
	if int64(b) < 0 {
		p.closeFD(a)
		p.network.Close(j)
		return b
	}
	left, right := p.initUnix(a, byte(typ)), p.initUnix(b, byte(typ))
	left.peer, right.peer = right.local, left.local
	left.peerPID, right.peerPID = p.pid, p.pid
	out[0] = a | b<<32
	return 0
}

func (p *process) openSocket(family, kind, proto uint64) uint64 {
	typ := kind &^ (nonblock | closeOnExec)
	var i, err int
	switch family {
	case afUnix:
		if proto != 0 || typ != sockStream && typ != sockDgram && typ != netstack.UnixPacket {
			return noProtocol
		}
		i, err = p.network.OpenUnix(p.app.scope, byte(typ))
	case afInet:
		switch typ {
		case sockStream:
			if proto != 0 && proto != netstack.TCP {
				return noProtocol
			}
			proto = netstack.TCP
		case sockDgram:
			if proto == 0 {
				proto = netstack.UDP
			}
			if proto != netstack.UDP && proto != netstack.ICMP {
				return noProtocol
			}
		default:
			return noProtocol
		}
		i, err = p.network.OpenIn(byte(proto), p.app.scope)
	default:
		return noFamily
	}
	if err != 0 {
		return -uint64(err)
	}
	fd := p.newFile(socketFile, 2|kind&(nonblock|closeOnExec), i)
	if int64(fd) < 0 {
		p.network.Close(i)
	} else if family == afUnix {
		p.initUnix(fd, byte(typ))
	}
	return fd
}

func (p *process) endpoint(addr, size uint64) (netstack.Endpoint, uint64) {
	if size < 16 {
		return netstack.Endpoint{}, invalid
	}
	b := p.user(addr, 16, vm.Read)
	if b == nil {
		return netstack.Endpoint{}, badAddress
	}
	if b[0] != afInet || b[1] != 0 {
		return netstack.Endpoint{}, noFamily
	}
	ip := netstack.IP(b[4])<<24 | netstack.IP(b[5])<<16 | netstack.IP(b[6])<<8 | netstack.IP(b[7])
	if ip == metadataIP && !p.mayAskCloud() {
		return netstack.Endpoint{}, ^uint64(100) // ENETUNREACH
	}
	return netstack.Endpoint{IP: ip, Port: uint16(b[2])<<8 | uint16(b[3])}, 0
}

// sockaddr and getsockopt both take an in/out socklen_t pointer.
func (p *process) socketResult(addr, length uint64, value []byte) uint64 {
	return p.socketBytes(addr, length, value, true)
}

func (p *process) optionResult(addr, length uint64, value []byte) uint64 {
	return p.socketBytes(addr, length, value, false)
}

// For a short buffer, address calls report the full address length and
// getsockopt reports the number of option bytes actually copied.
func (p *process) socketBytes(addr, length uint64, value []byte, address bool) uint64 {
	b := p.user(length, 4, vm.Write)
	if b == nil {
		return badAddress
	}
	size := (*uint32)(unsafe.Pointer(&b[0]))
	if int32(*size) < 0 {
		return invalid
	}
	n := min(int(*size), len(value))
	if n > 0 {
		dst := p.user(addr, uint64(n), vm.Write)
		if dst == nil {
			return badAddress
		}
		copy(dst, value[:n])
	}
	if address {
		n = len(value)
	}
	*size = uint32(n)
	return 0
}

func (p *process) putEndpoint(addr, length uint64, ep netstack.Endpoint) uint64 {
	b := [16]byte{afInet, 0, byte(ep.Port >> 8), byte(ep.Port), byte(ep.IP >> 24), byte(ep.IP >> 16), byte(ep.IP >> 8), byte(ep.IP)}
	return p.socketResult(addr, length, b[:])
}

// The name of a sending datagram socket travels in the receive queue.
// For destinations, resolve a Unix pathname before mapping the payload,
// since the disk lookup can drop the kernel lock.
type socketAddress struct {
	ip       netstack.Endpoint
	unix     unixAddress
	receiver int // socket number plus one, or zero for a connected send
}

func (p *process) destination(f *description, addr, length uint64, dst *socketAddress) uint64 {
	if addr == 0 {
		return 0
	}
	if f.unix != nil {
		if f.unix.kind != netstack.UnixGram {
			return noOperation
		}
		other, err := p.unixEndpoint(f, addr, length, false)
		if err == 0 {
			dst.receiver = other.id + 1
		}
		return err
	}
	var err uint64
	dst.ip, err = p.endpoint(addr, length)
	return err
}

func (p *process) sendSocket(f *description, src []byte, dst *socketAddress, files []*description) (int, int) {
	if f.unix != nil {
		return p.sendUnix(f, src, dst.receiver-1, files)
	}
	batchSends = true
	n, err := p.network.Write(f.id, src, dst.ip)
	finishSends()
	return n, err
}

func (p *process) receiveSocket(f *description, dst []byte, from *socketAddress, peek, full bool) (int, int) {
	var n, err int
	if f.unix != nil {
		dst = f.unix.limitRead(dst)
	}
	if u := f.unix; u != nil && u.kind == netstack.UnixGram {
		n, from.unix.size, err = p.network.ReceiveUnixgram(f.id, dst, from.unix.data[:], peek, full)
	} else {
		n, from.ip, err = p.network.Receive(f.id, dst, peek, full)
	}
	return n, err
}

func (p *process) putSource(f *description, addr, length uint64, from *socketAddress) uint64 {
	if f.unix != nil {
		return p.socketResult(addr, length, from.unix.bytes())
	}
	return p.putEndpoint(addr, length, from.ip)
}

// Both endpoints, including duplicates and inherited descriptors, use
// the lower socket number. Different stacks can safely share a turn.
var localTurns [maxSockets]struct {
	turn struct{ next, serving uint32 }
	_    [120]byte
}

// The shared section pins the descriptors, socket topology, epoll slots
// and resident mappings. Only transfer on an established local stream.
// Blocking, deferred accepts, signals and multiple epoll registrations
// all stay with the ordinary dispatcher.
func (p *process) parallelLocal(f *description, addr, size uint64, write bool) (uint64, bool) {
	if f.kind != socketFile || f.localOps < localThreshold || loadFileFlags(&f.flags)&nonblock == 0 {
		return 0, false
	}
	w := p.soleWatch(f)
	if f.watches != 0 && w == nil {
		return 0, false
	}
	i := p.network.LoopbackPair(f.id)
	if i < 0 || !p.resident(addr, size, !write) {
		return 0, false
	}
	turn := &localTurns[i].turn
	acquire(turn)
	var n, err int
	if write {
		n, err = p.network.Write(f.id, raw(addr, size), netstack.Endpoint{})
	} else {
		n, _, err = p.network.Read(f.id, raw(addr, size))
	}
	// Record a falling edge while still holding the lock over both
	// rings. A simultaneous refill must be visible as a fresh edge.
	if w != nil && w.reported != 0 {
		w.reported &= p.network.Events(f.id)
	}
	releaseLock(turn)
	if err == netstack.Again {
		return again, true
	}
	return uint64(n), err == 0
}

func (p *process) socketIO(f *description, write bool, data, count, addr, length, flags uint64) uint64 {
	if flags&^(msgPeek|msgTrunc|msgDontWait|msgNoSignal) != 0 {
		return noOperation
	}
	var peer socketAddress
	var n, errno int
	if write {
		if err := p.destination(f, addr, length, &peer); err != 0 {
			return err
		}
		src := p.user(data, count, vm.Read)
		if src == nil && count != 0 {
			return badAddress
		}
		n, errno = p.sendSocket(f, src, &peer, nil)
	} else {
		dst := p.user(data, count, vm.Write)
		if dst == nil && count != 0 {
			return badAddress
		}
		n, errno = p.receiveSocket(f, dst, &peer, flags&msgPeek != 0, flags&msgTrunc != 0)
	}
	p.settle(f)
	if errno != 0 {
		return -uint64(errno)
	}
	if !write {
		var err uint64
		if addr != 0 {
			err = p.putSource(f, addr, length, &peer)
		}
		p.receiveControl(f.unix, n, flags, nil, nil)
		if err != 0 {
			return err
		}
	}
	return uint64(n)
}

// Check before downloading an image. Guests with their own network have
// their own port space as well.
func (p *process) checkPorts(c *guest.Config) string {
	if c.Own {
		return ""
	}
	for _, f := range c.Forwards[:c.ForwardCount] {
		if f.IP != 0 && f.IP != netstack.Loopback && f.IP != network.Address {
			return "The published address is not assigned to this host."
		}
		for _, q := range processes {
			if q == nil || q == p || q.config.Own || q.parent != 0 {
				continue
			}
			for _, prev := range q.config.Forwards[:q.config.ForwardCount] {
				if f.Conflicts(prev) {
					return "A published port is already in use."
				}
			}
		}
	}
	return ""
}

func (p *process) mayListen(port uint16) bool {
	if p.admin {
		if p.web {
			return port == webPort && webEnabled()
		}
		return !p.asks && !p.mole && !p.cloud && port == sshPort && sshEnabled()
	}
	if p.network != &network {
		return true
	}
	for _, f := range p.config.Forwards[:p.config.ForwardCount] {
		if !f.UDP && f.IP != netstack.Loopback && f.Host == port {
			return true
		}
	}
	return false
}

func (p *process) accept(f *description, addr, length, flags uint64) uint64 {
	if flags&^(nonblock|closeOnExec) != 0 {
		return invalid
	}
	id, err := p.network.Accept(f.id)
	p.settle(f)
	if err != 0 {
		return -uint64(err)
	}
	fd := p.newFile(socketFile, 2|flags, id)
	if int64(fd) < 0 {
		if f.unix != nil {
			p.closeUnix(id)
		} else {
			p.network.Close(id)
		}
		return fd
	}
	var peer socketAddress
	if f.unix != nil {
		u := &p.app.unix[id]
		u.listener = 0
		p.file(fd).unix, peer.unix = u, u.peer
	} else {
		peer.ip, _ = p.network.Peer(id)
	}
	if addr != 0 {
		if err := p.putSource(f, addr, length, &peer); err != 0 {
			p.closeFD(fd)
			return err
		}
	}
	return fd
}

func (p *process) socketCall(t *thread, n uint64) uint64 {
	x := &t.x
	fd, a, b, c, d, e := x[0], x[1], x[2], x[3], x[4], x[5]
	if n == 198 {
		return p.openSocket(fd, a, b)
	}
	if n == 199 {
		return p.socketPair(fd, a, b, c)
	}
	f := p.file(fd)
	if f == nil {
		return badFD
	}
	if f.kind != socketFile {
		return ^uint64(87)
	} // ENOTSOCK
	if f.unix != nil && (n == 200 || n == 203 || n == 206 || n == 211) {
		// Keep the binding and slot live across a disk lookup.
		f.refs++
		result := p.socketOp(f, n, a, b, c, d, e)
		p.dropFile(f)
		return result
	}
	return p.socketOp(f, n, a, b, c, d, e)
}

func (p *process) socketOp(f *description, n, a, b, c, d, e uint64) uint64 {
	i := f.id
	if f.unix != nil && (n == 200 || n == 201 || n == 203 || n == 204 || n == 205) {
		return p.unixCall(f, n, a, b)
	}
	switch n {
	case 200, 203: // bind, connect
		ep, err := p.endpoint(a, b)
		if err != 0 {
			return err
		}
		if n == 200 {
			return -uint64(p.network.Bind(i, ep))
		}
		if p.admin && !p.asks && ep.IP == netstack.Loopback && p.network.Protocol(i) == netstack.TCP {
			// An SSH tunnel can reach a declared host port, never an
			// arbitrary socket in a guest's private loopback namespace.
			for _, q := range processes {
				if q == nil || q.config.Own || q.parent != 0 {
					continue
				}
				for _, f := range q.config.Forwards[:q.config.ForwardCount] {
					if !f.UDP && f.Host == ep.Port && (f.IP == 0 || f.IP == netstack.Loopback) {
						return -uint64(p.network.ConnectLocalIn(i, ep.Port, q.app.scope))
					}
				}
			}
			return ^uint64(netstack.Refused - 1)
		}
		return -uint64(p.network.Connect(i, ep))
	case 201: // listen
		if ep := p.network.Local(i); ep.IP != netstack.Loopback && !p.mayListen(ep.Port) {
			if !p.admin {
				return -uint64(p.network.ListenLocal(i, int(min(a, 16))))
			}
			return accessDenied
		}
		return -uint64(p.network.Listen(i, int(min(a, 16))))
	case 202, 242: // accept, accept4
		if n == 202 {
			c = 0
		}
		return p.accept(f, a, b, c)
	case 204: // getsockname
		return p.putEndpoint(a, b, p.network.Local(i))
	case 205: // getpeername
		ep, err := p.network.Peer(i)
		if err != 0 {
			return -uint64(err)
		}
		return p.putEndpoint(a, b, ep)
	case 206, 207: // sendto, recvfrom
		return p.socketIO(f, n == 206, a, b, d, e, c)
	case 211, 212: // sendmsg, recvmsg
		if a == 0 {
			return badAddress
		}
		return p.packetIO(f, n == 211, 0, 0, a, b)
	case 208, 209: // setsockopt, getsockopt
		if a == 1 && (b == 20 || b == 21) { // SO_RCVTIMEO, SO_SNDTIMEO
			return p.socketTimeout(f, n == 208, b, c, d)
		}
		return p.socketOption(f, n == 208, a, b, c, d)
	case 210: // shutdown
		if a > 2 {
			return invalid
		}
		var discarded *unixControl
		if a == 0 || a == 2 {
			if err := p.network.CloseRead(i); err != 0 {
				return -uint64(err)
			}
			if f.unix != nil {
				discarded = f.unix.discardControl(nil)
			}
		}
		var err int
		if a != 0 {
			err = p.network.Shutdown(i)
		}
		p.releaseControl(discarded)
		return -uint64(err)
	}
	return unsupported
}

func (p *process) socketTimeout(f *description, set bool, key, addr, length uint64) uint64 {
	ptr := &f.recvTime
	if key == 21 {
		ptr = &f.sendTime
	}
	if set {
		if length < 16 {
			return invalid
		}
		tv := p.words(addr, 2, vm.Read)
		if tv == nil {
			return badAddress
		}
		value, ok := p.ticks(tv[0], tv[1], 1e6)
		if !ok {
			return invalid
		}
		*ptr = value
		return 0
	}
	// ticks rounded the requested microseconds up to a whole tick.
	tv := [2]uint64{*ptr / p.hz, *ptr % p.hz * 1e6 / p.hz}
	return p.optionResult(addr, length, unsafe.Slice((*byte)(unsafe.Pointer(&tv)), 16))
}

// Blocking sockets and eventfds only park the caller. Preserve the original syscall
// arguments and pin the description while the scheduler services the NIC
// and runs other threads (which may close or reuse the same descriptor).
func (p *process) waitIO(t *thread, n, result uint64) {
	var flags uint64
	switch n {
	case 63, 64, 65, 66, 202, 242, 286, 287:
	case 203:
		if result != connectPending {
			return
		}
	case 206, 207:
		flags = t.x[3]
	case 211, 212:
		flags = t.x[2]
	default:
		return
	}
	f := p.file(t.arg)
	if f == nil || !f.parks() && !(p.hostShell() && f.kind == consoleFile) || f.flags&nonblock != 0 || flags&msgDontWait != 0 {
		return
	}
	f.refs++
	p.parkIO(t, f, n)
}

// Reads of a pseudo-terminal's other end wait in readConsole instead.
func (f *description) parks() bool {
	switch f.kind {
	case socketFile, eventFile, ptyMaster, ptySlave, cardFile, eventsFile:
		return true
	}
	return false
}

// The caller has taken a reference for the duration of the wait.
func (p *process) parkIO(t *thread, f *description, n uint64) {
	timeout, event := f.recvTime, uint64(netstack.Readable)
	if n == 64 || n == 66 || n == 71 || n == 76 || n == 203 || n == 206 || n == 211 || n == 287 {
		timeout, event = f.sendTime, netstack.Writable
	}
	if t.source != nil && t.source.kind == socketFile {
		timeout = t.source.recvTime
	}
	t.status, t.blocked, t.ioAddr, t.ioSize = descriptorWait, f, n, event
	t.deadline = 0
	if timeout != 0 {
		t.deadline = counter() + timeout
	}
	thisCPU().yield = true
}

func (p *process) ioReady(t *thread) bool {
	f := t.blocked
	if src := t.source; src != nil {
		// A splice makes progress only when both ends are ready. Unlike
		// an atomic pipe write it can use a partially empty pipe.
		if f.pipe != nil && f.pipe.reader == nil {
			return true
		}
		if q := src.pipe; q != nil && q.used == 0 && q.writer == nil {
			return true // EOF does not need space at the destination.
		}
		if (src.pipe != nil || src.kind == socketFile) && p.events(src)&(netstack.Readable|netstack.Error|netstack.Hangup) == 0 {
			return false
		}
		if f.pipe != nil {
			return !f.pipe.busy && f.pipe.used < pageSize
		}
	}
	return p.events(f)&(uint32(t.ioSize)|netstack.Error|netstack.Hangup) != 0
}

func (p *process) wakeIO(t *thread, now uint64) {
	f, n := t.blocked, t.ioAddr
	result := again
	if t.source == nil && f != p.file(t.arg) {
		result = badFD
	} else if p.ioReady(t) {
		if n == 203 {
			result = -uint64(p.network.Status(f.id))
		} else {
			p.activate()
			t.x[8], t.x[0] = t.syscall, t.arg
			result = p.call(t, n)
		}
	}
	if result == again {
		if t.deadline == 0 || now < t.deadline {
			return
		}
		if n == 203 {
			result = connectPending
		}
	}
	if result == brokenPipe && t.pipeSignal(n) {
		p.queueSignal(t, sigPipe, signalInfo{value: p.pid})
	}
	// Dropping either end of a transfer may block on disk, even after
	// a timeout. Keep exec from replacing t while the lock is released.
	if t.source != nil {
		p.activate()
	}
	p.releaseWait(t)
	t.result(result)
	t.status = runnable
}

// packetIO gathers or scatters a single message. Unix sockets must also
// preserve the boundaries of sends carrying control records across iovecs.
func (p *process) packetIO(f *description, write bool, vectors, count, header, flags uint64) uint64 {
	id := f.id
	var h []uint64
	var peer socketAddress
	var err uint64
	var files [scmMaxFD]*description
	var rights int
	var control []byte
	if header != 0 {
		access := uint64(vm.Write)
		if write {
			access = vm.Read
		}
		h = p.words(header, 7, access)
		if h == nil {
			return badAddress
		}
		vectors, count = h[2], h[3]
		addr, size := h[4], h[5]
		if write {
			if size != 0 && f.unix == nil {
				return noOperation
			}
			if h[0] != 0 {
				err = p.destination(f, h[0], uint64(uint32(h[1])), &peer)
				if err != 0 {
					return err
				}
			}
			if size != 0 {
				// Look up a destination pathname before resolving the
				// rights. A disk lookup may drop the kernel lock.
				rights, err = p.parseControl(addr, size, &files)
				if err != 0 {
					return err
				}
			}
		} else if f.unix != nil && size != 0 && addr != 0 {
			control = p.user(addr, min(size, 32+16+4*(scmMaxFD+1)), vm.Write)
			if control == nil {
				return badAddress
			}
		}
	}
	if count > 1024 || flags&^(msgDontWait|msgNoSignal|msgTrunc|msgPeek|msgCmsgCloexec) != 0 {
		return invalid
	}
	var data [32768]byte
	var vec [1024][2]uint64
	total := 0
	for k := range count {
		v := p.words(vectors+16*k, 2, vm.Read)
		if v == nil {
			return badAddress
		}
		base, n := v[0], v[1]
		if n > uint64(len(data)-total) {
			if write && !p.network.Stream(id) {
				return ^uint64(89)
			}
			n = uint64(len(data) - total)
		}
		if n == 0 {
			continue
		}
		vec[k] = [2]uint64{base, n}
		if write {
			b := p.user(base, n, vm.Read)
			if b == nil {
				return badAddress
			}
			copy(data[total:], b)
		} else if p.user(base, n, vm.Write) == nil {
			return badAddress
		}
		total += int(n)
	}
	var n, errno int
	if write {
		n, errno = p.sendSocket(f, data[:total], &peer, files[:rights])
	} else {
		n, errno = p.receiveSocket(f, data[:total], &peer, flags&msgPeek != 0, true)
	}
	p.settle(f)
	if errno != 0 {
		return -uint64(errno)
	}
	if !write {
		if h != nil {
			h[5], h[6] = 0, flags&msgCmsgCloexec
			if n > total {
				h[6] |= msgTrunc
			}
			if h[0] == 0 {
				h[1] = 0
			} else {
				if err = p.putSource(f, h[0], header+8, &peer); err != 0 {
					p.receiveControl(f.unix, n, flags, nil, nil)
					return err
				}
			}
		}
		at := 0
		for _, v := range vec[:count] {
			if at == n {
				break
			}
			size := min(v[1], uint64(n-at))
			if size != 0 {
				dst := p.user(v[0], size, vm.Write)
				if dst == nil {
					p.receiveControl(f.unix, n, flags, nil, nil)
					return badAddress
				}
				at += copy(dst, data[at:at+int(size)])
			}
		}
		p.receiveControl(f.unix, n, flags, control, h)
		if flags&msgTrunc == 0 {
			n = at
		}
	}
	return uint64(n)
}

// Socket option values and socklen_t are four bytes on both targets.
func (p *process) socketOption(f *description, set bool, level, key, addr, length uint64) uint64 {
	id := f.id
	if level == 1 && key == 13 && f.unix == nil && p.network.Stream(id) { // SO_LINGER
		if set {
			if length < 8 {
				return invalid
			}
			b := p.user(addr, 8, vm.Read)
			if b == nil {
				return badAddress
			}
			opt := (*[2]int32)(unsafe.Pointer(&b[0]))
			if opt[0] != 0 && opt[1] != 0 {
				return noOption // a timed blocking close is unsupported
			}
			p.network.SetAbortive(id, opt[0] != 0)
			return 0
		}
		var out [8]byte
		if p.network.Abortive(id) {
			out[0] = 1
		}
		return p.optionResult(addr, length, out[:])
	}
	if f.unix != nil {
		if level != 1 {
			return noOption
		}
		if !set && key == 17 { // SO_PEERCRED
			cred := [3]uint32{uint32(f.unix.peerPID), 0, 0}
			if cred[0] == 0 {
				cred[1], cred[2] = ^uint32(0), ^uint32(0)
			}
			return p.optionResult(addr, length, unsafe.Slice((*byte)(unsafe.Pointer(&cred)), 12))
		}
	}
	var v int32
	if set {
		if length < 4 {
			return invalid
		}
		in := p.user(addr, 4, vm.Read)
		if in == nil {
			return badAddress
		}
		v = *(*int32)(unsafe.Pointer(&in[0]))
	}
	tcp := p.network.Protocol(id) == netstack.TCP
	switch {
	case f.unix != nil && level == 1 && key == 16: // SO_PASSCRED
		if set {
			f.unix.passCred = v != 0
		} else if f.unix.passCred {
			v = 1
		}
	case level == 1 && key == 3 && !set: // SO_TYPE
		v = sockDgram
		if f.unix != nil {
			v = int32(f.unix.kind)
		} else if tcp {
			v = sockStream
		}
	case level == 1 && key == 4 && !set: // SO_ERROR
		v = int32(p.network.Status(id))
	case level == 1 && (key == 7 || key == 8) && !set && tcp && f.unix == nil: // SO_SNDBUF, SO_RCVBUF
		send, receive := p.network.TCPBufferSizes(id)
		v = int32(send)
		if key == 8 {
			v = int32(receive)
		}
	case level == 1 && key == 30 && !set: // SO_ACCEPTCONN
		if p.network.Accepting(id) {
			v = 1
		}
	case level == 1 && key == 38 && !set: // SO_PROTOCOL
		if f.unix == nil {
			v = int32(p.network.Protocol(id))
		}
	case level == 1 && key == 39 && !set: // SO_DOMAIN
		v = afInet
		if f.unix != nil {
			v = afUnix
		}
	case level == 1 && key == 2: // SO_REUSEADDR
		// The stack allows immediate rebinding after a listener closes,
		// but always keeps live bindings exclusive.
		if set {
			f.reuseAddr = v != 0
		} else if f.reuseAddr {
			v = 1
		}
	case level == 1 && key == 6: // SO_BROADCAST
		if set {
			p.network.SetBroadcast(id, v != 0)
		} else if p.network.Broadcast(id) {
			v = 1
		}
	case tcp && level == netstack.TCP && key == 1: // TCP_NODELAY, data is always sent immediately
		v = 1
	case tcp && level == netstack.TCP && key == 9: // TCP_DEFER_ACCEPT
		if set {
			p.network.SetDeferAccept(id, v)
		} else {
			v = p.network.DeferAccept(id)
		}
	case tcp && level == netstack.TCP && key == 11 && !set: // TCP_INFO
		info := p.network.TCPInfo(id)
		return p.optionResult(addr, length, unsafe.Slice((*byte)(unsafe.Pointer(&info)), unsafe.Sizeof(info)))
	case tcp && f.unix == nil && (level == 1 && key == 9 || level == netstack.TCP && key >= 4 && key <= 6):
		opt := p.network.KeepAlive(id)
		switch key {
		case 9:
			if set {
				opt.Enabled = v != 0
			} else if opt.Enabled {
				v = 1
			}
		case 4:
			if set {
				opt.Idle = v
			} else {
				v = opt.Idle
			}
		case 5:
			if set {
				opt.Interval = v
			} else {
				v = opt.Interval
			}
		case 6:
			if set {
				opt.Count = v
			} else {
				v = opt.Count
			}
		}
		if set {
			return -uint64(p.network.SetKeepAlive(id, opt))
		}
	case set && level == 0 && key == 19 && p.network != &network: // IP_TRANSPARENT, a guest with its own address
		return -uint64(p.network.TakeRest(id))
	default:
		return noOption
	}
	if set {
		return 0
	}
	buf := [4]byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)}
	return p.optionResult(addr, length, buf[:])
}

func (p *process) ioctl(fd, request, arg uint64) uint64 {
	request = uint64(uint32(request)) // musl passes a sign-extended int
	f := p.file(fd)
	if f == nil || f.flags&pathOnly != 0 {
		return badFD
	}
	if request == 0x5421 { // FIONBIO
		in := p.user(arg, 4, vm.Read)
		if in == nil {
			return badAddress
		}
		f.flags &^= nonblock
		if *(*int32)(unsafe.Pointer(&in[0])) != 0 {
			f.flags |= nonblock
		}
		return 0
	}
	if request != 0x541b { // FIONREAD
		switch f.kind {
		case consoleFile:
			if p.native() {
				return p.terminalIOCTL(f, request, arg)
			}
		case ptyMaster, ptySlave:
			return p.ptyIOCTL(f, request, arg)
		case cardFile:
			return p.cardIOCTL(f, request, arg)
		case eventsFile:
			return p.eventsIOCTL(f, request, arg)
		}
		return notTTY
	}
	var count uint32
	switch f.kind {
	case pipeFile:
		count = uint32(f.pipe.used)
	case socketFile:
		count = uint32(p.network.Available(f.id))
	case consoleFile:
		count = uint32(p.terminal().input.Available())
	case ptySlave:
		count = uint32(p.line(f).input.Available())
	case ptyMaster:
		count = uint32(p.app.ptys[f.id].pending())
	default:
		return notTTY
	}
	out := p.user(arg, 4, vm.Write)
	if out == nil {
		return badAddress
	}
	*(*uint32)(unsafe.Pointer(&out[0])) = count
	return 0
}
