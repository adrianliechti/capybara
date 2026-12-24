//go:build ignore

package main

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"

	"github.com/adrianliechti/roomette"
)

// A guest with an address of its own is reachable there at every port. In
// place of a listener for each, Capybara gives this program one socket that
// gets all connections, and one for all datagrams. See TakeRest in
// internal/netstack.
var allPorts = net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
	var err error
	if e := c.Control(func(fd uintptr) {
		err = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_TRANSPARENT, 1)
	}); e != nil {
		return e
	}
	return err
}}

func serveAllPorts(network *roomette.Network) error {
	connections, err := allPorts.Listen(context.Background(), "tcp4", ":0")
	if err != nil {
		return err
	}
	datagrams, err := allPorts.ListenPacket(context.Background(), "udp4", ":0")
	if err != nil {
		return err
	}
	go serveConnections(network, connections)
	go serveDatagrams(network, datagrams.(*net.UDPConn))
	return nil
}

func serveConnections(network *roomette.Network, ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go connect(network, c.(*net.TCPConn))
	}
}

// connect asks the guest first. Until then the other side has no answer, and
// if the guest refuses the connection, so does Capybara.
func connect(network *roomette.Network, c *net.TCPConn) {
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	guest, err := network.Dial(ctx, uint16(c.LocalAddr().(*net.TCPAddr).Port))
	cancel()
	if err != nil {
		return
	}
	defer guest.Close()
	done := make(chan struct{})
	go func() {
		pass(guest, c)
		close(done)
	}()
	pass(c, guest)
	<-done
}

// pass copies one direction to its end, and then ends it on the other side.
func pass(to, from net.Conn) {
	// Without the methods that would have Linux copy.
	if _, err := io.CopyBuffer(struct{ io.Writer }{to}, struct{ io.Reader }{from}, make([]byte, 64<<10)); err != nil {
		to.Close()
		from.Close()
		return
	}
	to.(interface{ CloseWrite() error }).CloseWrite()
}

const (
	udpPorts = 32               // of the guest that are in use at once
	udpFlows = 256              // of one port
	udpIdle  = 90 * time.Second // without a datagram, like Roomette
)

// udpPort is a port of the guest for which somebody has sent a datagram. It
// has a socket, which gets all others, until no flow is left.
type udpPort struct {
	socket *net.UDPConn
	mu     sync.Mutex
	flows  map[netip.AddrPort]net.Conn // to the guest, by who sends
	closed bool
}

func serveDatagrams(network *roomette.Network, first *net.UDPConn) {
	ports := map[uint16]*udpPort{}
	buf := make([]byte, 64<<10)
	for {
		n, from, err := first.ReadFromUDPAddrPort(buf)
		if err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if n < 2 {
			continue
		}
		number, data := binary.BigEndian.Uint16(buf), buf[2:n]
		if p := ports[number]; p != nil && p.send(network, number, from, data) {
			continue
		}
		for number, p := range ports {
			p.mu.Lock()
			if p.closed {
				delete(ports, number)
			}
			p.mu.Unlock()
		}
		if len(ports) == udpPorts {
			continue
		}
		socket, err := net.ListenUDP("udp4", &net.UDPAddr{Port: int(number)})
		if err != nil {
			continue
		}
		p := &udpPort{socket: socket, flows: map[netip.AddrPort]net.Conn{}}
		ports[number] = p
		p.send(network, number, from, data)
		go func() {
			buf := make([]byte, 64<<10)
			for {
				n, from, err := socket.ReadFromUDPAddrPort(buf)
				if err != nil {
					return
				}
				p.send(network, number, from, buf[:n])
			}
		}()
	}
}

// send passes a datagram to the guest, or says that the port is not in use
// any more.
func (p *udpPort) send(network *roomette.Network, number uint16, from netip.AddrPort, data []byte) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	guest := p.flows[from]
	if guest == nil && len(p.flows) < udpFlows {
		var err error
		if guest, err = network.DialUDP(number); err == nil {
			p.flows[from] = guest
			go p.answer(guest, from)
		}
	}
	if guest != nil {
		guest.Write(data)
	}
	p.closeUnused()
	return true
}

func (p *udpPort) closeUnused() {
	if len(p.flows) == 0 {
		p.closed = true
		p.socket.Close()
	}
}

// answer passes back what the guest sends. The flow ends when the guest
// refuses it, or after a while of silence.
func (p *udpPort) answer(guest net.Conn, to netip.AddrPort) {
	buf := make([]byte, 64<<10)
	for {
		guest.SetReadDeadline(time.Now().Add(udpIdle))
		n, err := guest.Read(buf)
		if err != nil {
			break
		}
		p.socket.WriteToUDPAddrPort(buf[:n], to)
	}
	guest.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.flows, to)
	p.closeUnused()
}
