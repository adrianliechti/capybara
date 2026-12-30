//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/vm"
)

// Linux sockaddr_un has a two-byte family and 108 bytes of name. A
// pathname that filled the entire input gets an extra NUL on output.
// Abstract names include the leading zero and every byte after it.
type unixAddress struct {
	data [111]byte
	size int
}

func (a *unixAddress) bytes() []byte { return a.data[:a.size] }

type unixSocket struct {
	local, peer  unixAddress
	pid, peerPID uint64
	kind         byte
	bound        bool
	node         int // a pathname binding follows rename and holds an unlinked node
	listener     int // listener slot plus one, until accept
	passCred     bool
	read, sent   uint64 // bytes for streams, messages otherwise
	first, last  *unixControl
}

func (p *process) initUnix(fd uint64, kind byte) *unixSocket {
	f := p.file(fd)
	u := &p.app.unix[f.id]
	*u = unixSocket{kind: kind, pid: p.pid}
	u.local.data[0], u.local.size = afUnix, 2
	f.unix = u
	return u
}

// Only an open, bound endpoint is a candidate. Accepted sockets have a
// copy of the listener's name but do not keep its binding alive.
func (p *process) findUnix(kind byte, name *unixAddress, node int) *description {
	for i := range p.app.fileEnd {
		f := p.app.description(i)
		u := f.unix
		if f.refs == 0 || u == nil || !u.bound || u.node != node {
			continue
		}
		if node != 0 || u.kind == kind && string(u.local.bytes()) == string(name.bytes()) {
			return f
		}
	}
	return nil
}

func (p *process) unixEndpoint(f *description, addr, length uint64, bind bool) (*description, uint64) {
	if length < 2 || length > 110 || length == 2 && !bind {
		return nil, invalid
	}
	b := p.user(addr, length, vm.Read)
	if b == nil {
		return nil, badAddress
	}
	if b[0] != afUnix || b[1] != 0 {
		return nil, invalid
	}
	u := f.unix
	if bind && u.bound {
		return nil, invalid
	}
	var name unixAddress
	name.size = copy(name.data[:], b)
	if length == 2 { // Linux autobind uses five hexadecimal digits.
		name.size = 8
		for {
			p.app.auto++
			for i := range 5 {
				name.data[7-i] = "0123456789abcdef"[p.app.auto>>(4*i)&15]
			}
			if p.findUnix(u.kind, &name, 0) == nil {
				break
			}
		}
	}
	if name.data[2] == 0 {
		other := p.findUnix(u.kind, &name, 0)
		if bind {
			if other != nil {
				return nil, ^uint64(netstack.AddrInUse - 1)
			}
			u.local, u.bound = name, true
			return f, 0
		}
		if other == nil {
			return nil, ^uint64(netstack.Refused - 1)
		}
		return other, 0
	}
	// Host disks have no pathname Unix sockets. Leave abstract
	// sockets alone. A lookup must not create a private filesystem.
	if p.hostShell() {
		if bind {
			return nil, noOperation
		}
		return nil, noEntry
	}
	if !p.mountFiles() {
		return nil, noMemory
	}
	d := p.app.disk
	d.lock()
	other, err := p.unixPath(f, &name, bind)
	d.unlock()
	return other, err
}

func (p *process) unixPath(f *description, name *unixAddress, bind bool) (*description, uint64) {
	var raw, buf [fs.MaxPath]byte
	n := 0
	for name.data[n+2] != 0 {
		raw[n] = name.data[n+2]
		n++
	}
	name.size = n + 3
	path, err := p.walkPath(atCWD, raw[:], n, buf[:], !bind, false)
	if err != 0 {
		return nil, err
	}
	var entry description
	err = p.fileAtPath(path, &entry)
	u := f.unix
	if bind {
		if u.bound {
			return nil, invalid
		}
		if err == 0 || underFD(path) {
			return nil, ^uint64(netstack.AddrInUse - 1)
		}
		if err != noEntry {
			return nil, err
		}
		id, why := p.app.disk.Socket(path, p.maskMode(0777), fileTime())
		if why != fs.OK {
			return nil, fileError(why)
		}
		u.local, u.node, u.bound = *name, id, true
		return f, 0
	}
	if err != 0 {
		return nil, err
	}
	if entry.kind == socketNode {
		if other := p.findUnix(u.kind, name, entry.id); other != nil {
			if other.unix.kind != u.kind {
				return nil, ^uint64(90) // EPROTOTYPE
			}
			return other, 0
		}
	}
	return nil, ^uint64(netstack.Refused - 1)
}

func (p *process) unixCall(f *description, n, a, b uint64) uint64 {
	u := f.unix
	switch n {
	case 200, 203: // bind, connect
		other, err := p.unixEndpoint(f, a, b, n == 200)
		if err != 0 || n == 200 {
			return err
		}
		id, why := p.network.ConnectUnix(f.id, other.id)
		if why != 0 {
			return -uint64(why)
		}
		u.peer, u.peerPID = other.unix.local, other.unix.pid
		if u.kind != netstack.UnixGram {
			p.app.unix[id] = unixSocket{
				kind: u.kind, local: u.peer, peer: u.local,
				pid: u.peerPID, peerPID: p.pid, listener: other.id + 1, passCred: other.unix.passCred,
			}
		}
		return 0
	case 201: // listen
		if !u.bound {
			return invalid
		}
		if u.kind == netstack.UnixGram {
			return noOperation
		}
		if err := p.network.Listen(f.id, int(min(a, 16))); err != 0 {
			return -uint64(err)
		}
		u.pid = p.pid
		return 0
	case 204: // getsockname
		return p.socketResult(a, b, u.local.bytes())
	case 205: // getpeername
		if u.peer.size == 0 {
			return ^uint64(netstack.NotConnected - 1)
		}
		return p.socketResult(a, b, u.peer.bytes())
	}
	return unsupported
}
