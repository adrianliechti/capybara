//go:build baremetal && arm64 && !qemuvirt

package main

import "unsafe"

// Cadence GEM with 64-bit DMA descriptors. The Pi 5 RP1 and QEMU's
// ZynqMP have this controller with different PHY addresses and bus windows.
const (
	gemBase    = ramBase + 0x01400000
	rxRing     = gemBase
	txRing     = gemBase + 0x200
	dummyRing  = gemBase + 0x400
	rxData     = gemBase + 0x1000
	txData     = gemBase + 0x11000
	rxSlots    = 32
	txSlots    = 4
	bufferSize = 2048
	txUsed     = 1 << 31
	txWrap     = 1 << 30
)

type gemDevice struct {
	reg, bus        uintptr
	phy, head, tail uint32
	up              bool
	frame           [1514]byte
}

var gem gemDevice

func startGEM(reg, offset uintptr, phy uint32, mac [6]byte) {
	gem.reg, gem.bus, gem.phy = reg, offset, phy
	if mac == [6]byte{} || mac[0]&1 != 0 {
		lo, hi := read(reg+0x88), read(reg+0x8c)
		mac = [6]byte{byte(lo), byte(lo >> 8), byte(lo >> 16), byte(lo >> 24), byte(hi), byte(hi >> 8)}
	}
	if mac == [6]byte{} || mac[0]&1 != 0 || !gem.init(mac) {
		text("GEM Ethernet initialization failed\n")
		return
	}
	nic.ethernet, nic.mac = &gem, mac
}

// Clause 22 management transaction. Keep MPE set while Ethernet is active.
func (g *gemDevice) mdio(op, reg, data uint32) (uint32, bool) {
	if !waitBits(g.reg+8, 4, 4, 5000) {
		return 0, false
	}
	write(g.reg+0x34, 1<<30|op<<28|g.phy<<23|reg<<18|2<<16|data)
	if !waitBits(g.reg+8, 4, 4, 5000) {
		return 0, false
	}
	return read(g.reg+0x34) & 0xffff, true
}

func (g *gemDevice) init(mac [6]byte) bool {
	r := g.reg
	design := read(r + 0x294)
	if design == 0xffffffff || design&(1<<23) == 0 {
		return false
	}
	write(r+0x2c, 0xffffffff) // disable interrupts
	write(r, read(r)|1<<10)
	if !waitBits(r+0x14, 1<<3, 0, 50000) {
		return false
	}
	write(r, 1<<4) // management port only
	write(r+0x14, 0x1ff)
	write(r+0x20, 0xf)
	width := uint32(0)
	switch (read(r+0x280) >> 25) & 7 {
	case 2:
		width = 1
	case 4:
		width = 2
	}
	// Discard RX FCS, divide 200 MHz peripheral clock by 96 for MDIO.
	write(r+4, 1<<17|5<<18|width<<21)
	write(r+0xc, 1) // RGMII
	write(r+0x88, uint32(mac[0])|uint32(mac[1])<<8|uint32(mac[2])<<16|uint32(mac[3])<<24)
	write(r+0x8c, uint32(mac[4])|uint32(mac[5])<<8)
	if id, ok := g.mdio(2, 2, 0); !ok || id == 0 || id == 0xffff {
		return false
	}
	// Restart auto-negotiation. Recheck periodically so plugging in a
	// cable after the prompt also works.
	if _, ok := g.mdio(1, 0, 0x1200); !ok {
		return false
	}

	clear((*[0x500]byte)(unsafe.Pointer(uintptr(gemBase)))[:])
	for i := uintptr(0); i < rxSlots; i++ {
		addr := g.bus + rxData + i*bufferSize
		if i == rxSlots-1 {
			addr |= 2
		}
		write(rxRing+i*16, uint32(addr))
		write(rxRing+i*16+8, uint32(addr>>32))
	}
	for i := uintptr(0); i < txSlots; i++ {
		addr := g.bus + txData + i*bufferSize
		control := uint32(txUsed)
		if i == txSlots-1 {
			control |= txWrap
		}
		write(txRing+i*16, uint32(addr))
		write(txRing+i*16+4, control)
		write(txRing+i*16+8, uint32(addr>>32))
	}
	// Park unused priority queues on a CPU-owned wrapping descriptor.
	write(dummyRing, 3)
	write(dummyRing+4, txUsed|txWrap)
	barrier()
	write(r+0x10, 1<<30|(bufferSize/64)<<16|1<<10|3<<8|16)
	write(r+0x18, uint32(g.bus+rxRing))
	write(r+0x1c, uint32(g.bus+txRing))
	write(r+0x4d4, uint32((g.bus+rxRing)>>32))
	write(r+0x4c8, uint32((g.bus+txRing)>>32))
	for i := uintptr(1); i < 8; i++ {
		if design&(1<<i) != 0 {
			write(r+0x440+4*(i-1), uint32(g.bus+dummyRing))
			write(r+0x480+4*(i-1), uint32(g.bus+dummyRing))
		}
	}
	return true
}

func (g *gemDevice) LinkUp() bool {
	// BMSR link loss is latched until read. Use the second sample.
	g.mdio(2, 1, 0)
	state, ok := g.mdio(2, 1, 0)
	if !ok || state&0x24 != 0x24 || state == 0xffff {
		g.up = false
		return false
	}
	if g.up {
		return true
	}
	gig, okGig := g.mdio(2, 10, 0)
	ability, okAbility := g.mdio(2, 5, 0)
	if !okGig || !okAbility {
		return false
	}
	mode := read(g.reg+4) &^ (1<<10 | 3)
	switch {
	case gig&0xc00 != 0:
		mode |= 1 << 10
		if gig&0x800 != 0 {
			mode |= 2
		}
	case ability&0x180 != 0:
		mode |= 1
		if ability&0x100 != 0 {
			mode |= 2
		}
	case ability&0x40 != 0:
		mode |= 2
	}
	write(g.reg+4, mode)
	write(g.reg, 1<<4|1<<3|1<<2)
	g.up = true
	return true
}

func (g *gemDevice) Send(frame []byte) bool {
	if !g.up || len(frame) < 14 || len(frame) > 1514 {
		return false
	}
	p := uintptr(g.head)
	desc := txRing + p*16
	flags := read(desc + 4)
	if flags&txUsed == 0 {
		return false
	}
	copy((*[bufferSize]byte)(unsafe.Pointer(txData + p*bufferSize))[:], frame)
	barrier()
	write(desc+4, flags&txWrap|1<<15|uint32(len(frame)))
	barrier()
	write(g.reg, read(g.reg)|1<<9)
	g.head = (g.head + 1) % txSlots
	return waitBits(desc+4, txUsed, txUsed, 50000) && read(desc+4)&(7<<27) == 0
}

func (g *gemDevice) Receive() []byte {
	if !g.up {
		return nil
	}
	p := uintptr(g.tail)
	desc := rxRing + p*16
	addr := read(desc)
	if addr&1 == 0 {
		return nil
	}
	barrier()
	status := read(desc + 4)
	n := int(status & 0x1fff)
	if n < 14 || n > len(g.frame) || status&(3<<14) != 3<<14 {
		n = 0
	} else {
		copy(g.frame[:n], (*[bufferSize]byte)(unsafe.Pointer(rxData + p*bufferSize))[:n])
	}
	write(desc+4, 0)
	barrier()
	write(desc, addr&^1)
	g.tail = (g.tail + 1) % rxSlots
	return g.frame[:n]
}
