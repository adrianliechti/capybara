//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/vm"
)

// Linux nonblocking socket ABI used by Go's net package. IPv6, raw sockets
// and arbitrary socket options are unsupported. A process with Capybara's
// address may only listen on the ports that its configuration forwards.
const (
	socketBase  = 10
	socketFiles = 128 // of one process
	maxSockets  = 128 // of all
	afInet      = 2
	sockStream  = 1
	sockDgram   = 2
	noFamily    = ^uint64(96) // EAFNOSUPPORT
	noProtocol  = ^uint64(92) // EPROTONOSUPPORT
	noOption    = ^uint64(91) // ENOPROTOOPT
)

// net.FilePacketConn duplicates an ICMP socket before closing the
// original FD. Keep descriptor lifetime separate from socket lifetime.
type socketFile struct {
	socket int // one plus the socket number, zero when free
	watch  interest
}

func (p *process) socketID(fd uint64) int {
	if fd < socketBase || fd >= socketBase+uint64(len(p.sockets)) {
		return -1
	}
	return p.sockets[fd-socketBase].socket - 1
}

func (p *process) newFD(id int, minimum uint64) uint64 {
	for i := range p.sockets {
		fd := uint64(socketBase + i)
		if fd >= minimum && p.sockets[i].socket == 0 {
			p.sockets[i].socket = id + 1
			p.top = max(p.top, i+1)
			return fd
		}
	}
	return ^uint64(23) // EMFILE
}

func (p *process) closeSocket(fd uint64, id int) {
	p.sockets[fd-socketBase] = socketFile{}
	for i := range p.sockets[:p.top] {
		if p.sockets[i].socket == id+1 {
			return
		}
	}
	p.network.Close(id)
}

func (p *process) openSocket(family, kind, proto uint64) uint64 {
	if family != afInet {
		return noFamily
	}
	switch kind &^ (0x80000 | 0x800) { // CLOEXEC, NONBLOCK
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
	i, err := p.network.Open(byte(proto))
	if err != 0 {
		return -uint64(err)
	}
	fd := p.newFD(i, 0)
	if int64(fd) < 0 {
		p.network.Close(i)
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
	return netstack.Endpoint{
		IP:   netstack.IP(b[4])<<24 | netstack.IP(b[5])<<16 | netstack.IP(b[6])<<8 | netstack.IP(b[7]),
		Port: uint16(b[2])<<8 | uint16(b[3]),
	}, 0
}

// sockaddr and getsockopt both take an in/out socklen_t pointer.
func (p *process) socketResult(addr, length uint64, value []byte) uint64 {
	b := p.user(length, 4, vm.Write)
	if b == nil {
		return badAddress
	}
	size := (*uint32)(unsafe.Pointer(&b[0]))
	n := min(int(*size), len(value))
	if n > 0 {
		dst := p.user(addr, uint64(n), vm.Write)
		if dst == nil {
			return badAddress
		}
		copy(dst, value[:n])
	}
	*size = uint32(len(value))
	return 0
}

func (p *process) putEndpoint(addr, length uint64, ep netstack.Endpoint) uint64 {
	b := [16]byte{afInet, 0, byte(ep.Port >> 8), byte(ep.Port), byte(ep.IP >> 24), byte(ep.IP >> 16), byte(ep.IP >> 8), byte(ep.IP)}
	return p.socketResult(addr, length, b[:])
}

func (p *process) socketIO(i int, write bool, data, count, addr, length uint64) uint64 {
	var ep netstack.Endpoint
	var n, errno int
	if write {
		if addr != 0 {
			var err uint64
			ep, err = p.endpoint(addr, length)
			if err != 0 {
				return err
			}
		}
		src := p.user(data, count, vm.Read)
		if src == nil && count != 0 {
			return badAddress
		}
		n, errno = p.network.Write(i, src, ep)
	} else {
		dst := p.user(data, count, vm.Write)
		if dst == nil && count != 0 {
			return badAddress
		}
		n, ep, errno = p.network.Read(i, dst)
		if errno == 0 && addr != 0 {
			if err := p.putEndpoint(addr, length, ep); err != 0 {
				return err
			}
		}
	}
	p.settle(i)
	if errno != 0 {
		return -uint64(errno)
	}
	return uint64(n)
}

// settle records falling readiness edges, even when an entire buffer is
// drained and refilled between two epoll_pwait calls.
func (p *process) settle(i int) {
	for k := range p.sockets[:p.top] {
		f := &p.sockets[k]
		if f.socket == i+1 {
			f.watch.reported &= p.network.Events(i)
		}
	}
}

func (p *process) mayListen(port uint16) bool {
	if p.admin {
		return port == apiPort && !p.asks
	}
	if p.network != &network {
		return true
	}
	for _, f := range p.config.Forwards[:p.config.ForwardCount] {
		if f.Host == port {
			return true
		}
	}
	return false
}

func (p *process) accept(i int, addr, length uint64) uint64 {
	id, err := p.network.Accept(i)
	p.settle(i)
	if err != 0 {
		return -uint64(err)
	}
	fd := p.newFD(id, 0)
	if int64(fd) < 0 {
		p.network.Close(id)
		return fd
	}
	if addr != 0 {
		ep, _ := p.network.Peer(id)
		if err := p.putEndpoint(addr, length, ep); err != 0 {
			p.closeSocket(fd, id)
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
	i := p.socketID(fd)
	if i < 0 {
		return badFD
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
		return -uint64(p.network.Connect(i, ep))
	case 201: // listen
		if !p.mayListen(p.network.Local(i).Port) {
			return ^uint64(12) // EACCES
		}
		return -uint64(p.network.Listen(i, int(min(a, 16))))
	case 202, 242: // accept, accept4
		return p.accept(i, a, b)
	case 204: // getsockname
		return p.putEndpoint(a, b, p.network.Local(i))
	case 205: // getpeername
		ep, err := p.network.Peer(i)
		if err != 0 {
			return -uint64(err)
		}
		return p.putEndpoint(a, b, ep)
	case 206, 207: // sendto, recvfrom
		return p.socketIO(i, n == 206, a, b, d, e)
	case 208: // setsockopt
		if a == 1 && b == 6 { // SO_BROADCAST, requested on every Go UDP socket
			return 0
		}
		if a == 1 && b == 2 { // SO_REUSEADDR: connections never block a port
			return 0
		}
		if a == netstack.TCP && b == 1 { // TCP_NODELAY: already sent immediately
			return 0
		}
		// Linux has this for proxies, which also take what is for others. A
		// guest gets everything that is for its address and no other socket.
		if a == 0 && b == 19 && p.network != &network { // IP_TRANSPARENT
			return -uint64(p.network.TakeRest(i))
		}
		return noOption
	case 209: // getsockopt
		if a == 1 && b == 3 { // SO_TYPE
			v := [4]byte{sockDgram}
			if p.network.Protocol(i) == netstack.TCP {
				v[0] = sockStream
			}
			return p.socketResult(c, d, v[:])
		}
		if a == 1 && b == 4 { // SOL_SOCKET, SO_ERROR
			v := [4]byte{byte(p.network.Status(i))}
			return p.socketResult(c, d, v[:])
		}
		return noOption
	case 210: // shutdown
		if a != 1 && a != 2 {
			return invalid
		}
		return -uint64(p.network.Shutdown(i))
	}
	return unsupported
}
