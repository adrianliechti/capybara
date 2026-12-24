//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/netstack"
)

// What the Ethernet controllers of the Raspberry Pi 4 (GENET) and 5 (GEM)
// have in common: rings of 256 buffers and a gigabit PHY at address 1. The
// buffers are cached, because the kernel reads every byte for checksums.
// Devices do not see the caches. The kernel drops the lines of a received
// frame before it reads that, and never writes there.
const (
	etherRing    = 256
	etherBuffer  = 2048
	bufferMemory = ringMemory + 2<<20
	etherIn      = bufferMemory
	etherOut     = bufferMemory + etherRing*etherBuffer
	etherLargest = 14 + netstack.MTU
	etherLeast   = 60 // without the checksum

	phyControl = 0
	phyStatus  = 1
	phyAbility = 5
	phyGigabit = 10
)

type mac interface {
	mdio(write bool, reg, value uint32) (uint32, bool)
	setSpeed(mbps uint32, full bool)
}

// ethernet follows the cable.
type ethernet struct {
	mac
	link    netstack.Link // the same
	address netstack.MAC
	up      bool
	checked uint64
}

var cable ethernet

func etherFrame(base uintptr, slot uint32) uintptr {
	return base + uintptr(slot%etherRing)*etherBuffer
}

// boardMAC is the address on the board's label.
func boardMAC() (address netstack.MAC, ok bool) {
	values := [2]uint32{}
	if !property(0x10003, values[:]) {
		return
	}
	for i := range address {
		address[i] = byte(values[i/4] >> (uint(i) % 4 * 8))
	}
	return address, address != netstack.MAC{} && address[0]&1 == 0
}

// start waits a moment for the cable and an address. Both may come later.
func (e *ethernet) start(hardware mac, link netstack.Link, address netstack.MAC) string {
	flushData(direct(bufferMemory), blockSize)
	e.mac, e.link, e.address = hardware, link, address
	if id, ok := e.mdio(false, 2, 0); !ok || id == 0 || id == 0xffff {
		return "the Ethernet PHY does not answer"
	}
	e.setPHY()
	e.mdio(true, phyControl, 0x1200) // negotiate again
	return ""
}

// setPHY does what the device tree of each board asks for, rather than rely
// on what the PHY is wired to do. The clocks between it and the controller
// need a delay against the data. The PHY adds that of received frames, and on
// a Pi 5 (rgmii-id) that of sent ones too. A Pi 4's controller has its own
// (rgmii-rxid).
func (e *ethernet) setPHY() {
	if id, _ := e.mdio(false, 2, 0); id != 0x600d {
		return // not the Broadcom PHY of the boards
	}
	const auxiliary, shadow = 0x18, 0x1c
	e.mdio(true, auxiliary, 7<<12|7)
	value, ok := e.mdio(false, auxiliary, 0)
	if !ok {
		return
	}
	e.mdio(true, auxiliary, value|1<<15|1<<8|7)
	e.mdio(true, shadow, 3<<10)
	if value, ok = e.mdio(false, shadow, 0); !ok {
		return
	}
	value &= 0x3ff &^ (1 << 9)
	if board == pi5 {
		value |= 1 << 9
	}
	e.mdio(true, shadow, 1<<15|3<<10|value)
	if board == pi5 {
		// Energy-Efficient Ethernet does not work there. Do not offer it:
		// register 60 of device 7, behind the registers 13 and 14.
		e.mdio(true, 13, 7)
		e.mdio(true, 14, 60)
		e.mdio(true, 13, 1<<14|7)
		e.mdio(true, 14, 0)
	}
}

func (e *ethernet) waitForAddress() {
	for start := counter(); !network.Up() && counter()-start < 5*frequency(); {
		link.acknowledge() // interrupts are not served yet
		serviceNetwork()
	}
}

// watch looks at the cable twice a second. A short interruption keeps the
// address and the connections. DHCP itself notices another network.
func (e *ethernet) watch() {
	now := counter()
	if thisCPU().index != 0 || now-e.checked < frequency()/2 {
		return
	}
	e.checked = now
	// The status remembers that the link was lost until it is read.
	e.mdio(false, phyStatus, 0)
	status, ok := e.mdio(false, phyStatus, 0)
	if up := ok && status != 0xffff && status&0x24 == 0x24; up == e.up {
		return
	} else if e.up = up; !up {
		return
	}
	gigabit, _ := e.mdio(false, phyGigabit, 0)
	ability, _ := e.mdio(false, phyAbility, 0)
	switch {
	case gigabit&0xc00 != 0:
		e.setSpeed(1000, gigabit&0x800 != 0)
	case ability&0x180 != 0:
		e.setSpeed(100, ability&0x100 != 0)
	default:
		e.setSpeed(10, ability&0x40 != 0)
	}
	if !network.Up() {
		seed := uint32(now)
		randomBytes(unsafe.Slice((*byte)(unsafe.Pointer(&seed)), 4))
		network.StartDHCP(e.link, e.address, seed, milliseconds())
	}
}

// outgoing copies a frame to its buffer, behind a header, and has the
// device see it. Short frames get padding.
func outgoing(slot uint32, header uintptr, frame []byte) uint32 {
	at := direct(etherFrame(etherOut, slot))
	n := uintptr(copy(bytesOf(at+header, etherBuffer-header), frame))
	if n < etherLeast {
		clear(bytesOf(at+header+n, etherLeast-n))
		n = etherLeast
	}
	flushData(at, header+n)
	return uint32(header + n)
}
