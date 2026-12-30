//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/netstack"
)

// Capybara and the guests that have an address of their own are hosts at one
// switch, which has the network controller. A process gets the sockets of one
// host, and so can neither use nor see the address of another. The programs
// of all others share those of Capybara.

// host is the network of one guest.
type host struct {
	netstack.Stack
	sockets [127]netstack.Socket
	bulk    netstack.BulkBuffer
}

const hostBlocks = 10

var _ [hostBlocks*blockSize - unsafe.Sizeof(host{})]byte

// lan connects the hosts. Capybara is the first.
var lan netstack.Switch

// uplink leads from the switch to the controller. The kernel cannot convert
// one interface to another.
var uplink wire

type wire byte

func (*wire) Send(frame []byte) bool {
	if wifiCarries() {
		return sendWifi(frame)
	}
	return link.Send(frame)
}

// Allocate only for busy TCP streams on delayed paths. The switch
// bounds their combined storage. Keep a reserve for other kernel work.
func (*wire) AcquireTCP(size int) []byte {
	if frames.Free() < uint64(size)+32<<20 {
		return nil
	}
	p := kernelPages(size / pageSize)
	if p == nil {
		return nil
	}
	return unsafe.Slice((*byte)(p), size)
}

func (*wire) ReleaseTCP(b []byte) {
	freeKernelPages(unsafe.Pointer(&b[0]), len(b)/pageSize)
}

// attach makes a controller the link of the machine, and asks for an address.
func attach(d controller, address netstack.MAC) string {
	type buffers struct {
		sockets [maxSockets]netstack.Socket
		bulk    netstack.BulkBuffer
		queue   [netstack.SwitchFrames]netstack.Frame
	}
	const size = uint64(unsafe.Sizeof(buffers{}))
	// The larger send ring fits in the last block already reserved for networking.
	const _ = 11*blockSize - size
	memory := frames.Run(int((size + blockSize - 1) / blockSize))
	if memory == 0 {
		return "no memory for the network"
	}
	b := physicalMemory(memory, size)
	clear(b)
	own := (*buffers)(unsafe.Pointer(&b[0]))
	network.Attach(own.sockets[:])
	network.AttachBulk(&own.bulk)
	lan.Attach(own.queue[:])
	lan.Buffers = &uplink
	copy(network.Name[:], "capybara")
	network.MAC = address
	lan.Connect(&uplink)
	lan.Join(&network)
	link = d
	return ""
}

func randomSeed() uint32 {
	seed := uint32(counter())
	randomBytes(unsafe.Slice((*byte)(unsafe.Pointer(&seed)), 4))
	return seed
}

// findAddresses asks for one for each host that has none, at the start and
// when the cable is back.
func findAddresses() {
	for i := range netstack.MaxHosts {
		s := lan.Host(i)
		if s == nil || s.Up() {
			continue
		}
		for _, p := range processes {
			if p != nil && p.network == s && p.config.Address != 0 {
				p.takeAddress()
				s = nil
				break
			}
		}
		if s != nil {
			s.StartDHCP(&lan, s.MAC, randomSeed(), milliseconds())
		}
	}
}

// waitForAddress waits a moment. The address may come later.
func waitForAddress(seconds uint64) {
	for start := counter(); !network.Up() && counter()-start < seconds*frequency(); {
		link.acknowledge() // interrupts are not served yet
		serviceNetwork()
	}
}

// passFrames delivers what a system call sent from one host to another. The
// receiver need not wait until the sender's time is over.
func passFrames() {
	if !lan.Waiting() {
		return
	}
	lan.Exchange()
	c := thisCPU()
	for _, p := range processes {
		if p == nil || !p.wanted() {
			continue
		}
		if p.cpu == int(c.index) {
			c.yield = true
		} else {
			p.kick()
		}
	}
}

// joinNetwork makes a guest a host of its own, if it is to be one.
func (p *process) joinNetwork() string {
	if !p.config.Own || link == nil {
		return ""
	}
	if p.config.Address != 0 && lan.Has(p.config.Address, nil) {
		return "The address of the configuration is in use on this machine. See net."
	}
	// Private MAC addresses are limited by the controller's filter slots.
	if lan.Hosts() == netstack.MaxHosts {
		return "No private network addresses left."
	}
	memory := frames.Run(hostBlocks)
	if memory == 0 {
		return "Out of memory."
	}
	b := physicalMemory(memory, hostBlocks*blockSize)
	clear(b)
	h := (*host)(unsafe.Pointer(&b[0]))
	h.Attach(h.sockets[:])
	h.AttachBulk(&h.bulk)
	h.Name = p.name
	h.MAC = netstack.DeriveMAC(network.MAC, nameOf(&p.name))
	if !lan.Join(&h.Stack) {
		h.free()
		return "A guest with this name runs already, and has its network address."
	}
	p.network = &h.Stack
	link.filter()
	if p.config.Address != 0 {
		p.takeAddress()
	} else {
		h.StartDHCP(&lan, h.MAC, randomSeed(), milliseconds())
	}
	return ""
}

func (p *process) takeAddress() {
	c := &p.config.Network
	p.network.StartFixed(&lan, netstack.Config{MAC: p.network.MAC, Address: c.Address, Mask: c.Mask, Gateway: c.Gateway}, randomSeed(), milliseconds())
}

func (h *host) free() {
	at := uint64(uintptr(unsafe.Pointer(h)) - directMap)
	for i := range uint64(hostBlocks) {
		if !frames.ReleaseBlock(at + i*blockSize) {
			panicText("released a host that is not in use")
		}
	}
}

// leaveNetwork closes the sockets of a process. A host says goodbye to those
// that it talks to, and to the router.
func (p *process) leaveNetwork() {
	if p.network == &network {
		return
	}
	for _, q := range processes {
		if q != nil && q != p && q.network == p.network {
			p.network = &network
			return
		}
	}
	h := (*host)(unsafe.Pointer(p.network)) // whose first part it is
	h.Reset()
	h.Release()
	lan.Leave(&h.Stack)
	link.filter()
	p.network = &network
	h.free()
}

func printMAC(mac netstack.MAC) {
	for i, b := range mac {
		if i != 0 {
			put(':')
		}
		put("0123456789abcdef"[b>>4])
		put("0123456789abcdef"[b&15])
	}
}

// printAddress shows the address of a host, or why it has none.
func printAddress(s *netstack.Stack) {
	switch {
	case s.Up():
		printIP(s.Address)
		put('/')
		bits := uint64(0)
		for mask := s.Mask; mask != 0; mask <<= 1 {
			bits++
		}
		printNumber(bits)
		printText("  gateway ")
		printIP(s.Gateway)
	case s.Conflict != netstack.MAC{}:
		printText("the address is in use by ")
		printMAC(s.Conflict)
	case s.Fixed():
		printText("asking if the address is free")
	default:
		printText("waiting for DHCP")
	}
}

// printGuestAddresses lists the guests that are hosts of their own.
func printGuestAddresses() {
	for _, p := range processes {
		if p == nil || p.network == &network {
			continue
		}
		put('\n')
		printBytes(nameOf(&p.name))
		printText("  ")
		printMAC(p.network.MAC)
		printText("\nIPv4  ")
		printAddress(p.network)
		printText("\nRX ")
		printNumber(p.network.Received)
		printText("  TX ")
		printNumber(p.network.Sent)
		printText("  dropped ")
		printNumber(p.network.Dropped)
		printText("  TCP retransmits ")
		printNumber(p.network.Retransmits)
		put('\n')
	}
}

// Even without an Ethernet controller, an application can talk to its own
// servers. No MAC, routing table or DHCP client is needed for that.
func initLoopback() {
	const count = 32
	const size = uint64(unsafe.Sizeof(netstack.Socket{}))
	for blocks := int((count*size + blockSize - 1) / blockSize); blocks > 0; blocks-- {
		if memory := frames.Run(blocks); memory != 0 {
			n := min(count, uint64(blocks)*blockSize/size)
			b := physicalMemory(memory, n*size)
			clear(b)
			network.Attach(unsafe.Slice((*netstack.Socket)(unsafe.Pointer(&b[0])), n))
			return
		}
	}
}
