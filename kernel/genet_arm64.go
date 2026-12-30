//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/netstack"
)

// The Ethernet controller of the Raspberry Pi 4, Broadcom's GENET v5. Its
// descriptors are among its registers. Only the default ring, 16, is in use.
const (
	genetBase = directMap + 0xfd580000
	genetSPI  = 32 + 157

	genetPort     = 0x0004
	genetFlush    = 0x0008
	genetOOB      = 0x008c
	genetStatus   = 0x0200 // interrupts
	genetClear    = 0x0208
	genetMask     = 0x0210
	genetUnmask   = 0x0214
	genetRBuf     = 0x0300
	genetRBufSize = 0x03b4
	genetTBuf     = 0x0600
	genetCommand  = 0x0808
	genetMAC      = 0x080c
	genetMaxFrame = 0x0814
	genetTxFlush  = 0x0b34
	genetCounters = 0x0d80
	genetMDIO     = 0x0e14
	genetFilter   = 0x0e50 // which of the addresses behind it count
	genetFilters  = 17

	// Each direction has 256 descriptors of 12 bytes, 17 rings of 64 bytes
	// and then the registers for all of them.
	genetSlots   = 256
	genetRx      = 0x2000
	genetTx      = 0x4000
	genetRing    = genetSlots*12 + 16*64
	genetControl = genetSlots*12 + 17*64
	genetEntries = 12
	genetHeader  = 64 // status in front of each frame

	genetReceived = 1 << 13
)

type genet struct {
	in, out, sent uint32 // free running
	pending       bool
}

var pi4NIC genet

func genetRead(at uintptr) uint32         { return load32(genetBase + at) }
func genetWrite(at uintptr, value uint32) { store32(genetBase+at, value) }

func (d *genet) init() string {
	if genetRead(0)>>24&15 != 6 {
		return "no Ethernet controller"
	}
	address, ok := boardMAC()
	if !ok {
		return "the firmware does not tell the Ethernet address"
	}
	// Stop what a network boot left running, then reset the MAC.
	genetWrite(genetTx+genetControl+4, 0)
	genetWrite(genetRx+genetControl+4, 0)
	genetWrite(genetPort, 3) // external gigabit PHY
	genetWrite(genetFlush, 2)
	delayMicros(10)
	genetWrite(genetFlush, 0)
	delayMicros(10)
	genetWrite(genetCommand, 0)
	genetWrite(genetCommand, 1<<13|1<<15) // reset, with a loop for the clock
	delayMicros(2)
	genetWrite(genetCommand, 0)
	// The reset may have ended the masks. Those at 0x250 are for the rings
	// that are not in use.
	genetWrite(genetMask, 0xffffffff)
	genetWrite(genetMask+0x40, 0xffffffff)
	genetWrite(genetClear, 0xffffffff)
	genetWrite(genetTxFlush, 1)
	delayMicros(10)
	genetWrite(genetTxFlush, 0)
	genetWrite(genetCounters, 7)
	genetWrite(genetCounters, 0)
	genetWrite(genetMaxFrame, 1536)
	// A status of 64 bytes comes before each frame. Received ones have two
	// more, which align the IP header.
	genetWrite(genetRBuf, genetRead(genetRBuf)|3)
	genetWrite(genetRBufSize, 1)
	genetWrite(genetTBuf, genetRead(genetTBuf)|1)
	genetWrite(genetMAC, uint32(address[0])<<24|uint32(address[1])<<16|uint32(address[2])<<8|uint32(address[3]))
	genetWrite(genetMAC+4, uint32(address[4])<<8|uint32(address[5]))

	for i := range uint32(genetSlots) {
		at := uintptr(i) * genetEntries
		genetWrite(genetRx+at+4, uint32(etherFrame(etherIn, i)))
		genetWrite(genetRx+at+8, 0)
		genetWrite(genetRx+at, etherBuffer<<16|1<<15)
		genetWrite(genetTx+at+4, uint32(etherFrame(etherOut, i)))
		genetWrite(genetTx+at+8, 0)
	}
	// The indexes count on after a reset of the board's software.
	d.in = genetRead(genetRx+genetRing+8) & 0xffff
	d.out = genetRead(genetTx+genetRing+8) & 0xffff
	d.sent = d.out
	d.ring(genetRx, d.in, 0x2c, 0x00)
	genetWrite(genetRx+genetRing+0x0c, d.in)
	genetWrite(genetRx+genetRing+0x28, 5<<16|genetSlots>>4) // flow control
	d.ring(genetTx, d.out, 0x00, 0x2c)
	genetWrite(genetTx+genetRing+0x0c, d.out)
	genetWrite(genetTx+genetRing+0x28, 0)

	if msg := cable.start(d); msg != "" {
		return msg
	}
	if msg := attach(d, address); msg != "" {
		return msg
	}
	networkSPI = genetSPI
	enableSPI(genetSPI)
	genetWrite(genetUnmask, genetReceived)
	waitForAddress(5)
	return ""
}

// ring starts one direction at the descriptor that the index stands for.
func (d *genet) ring(base uintptr, index uint32, read, write uintptr) {
	r := base + genetRing
	first := index % genetSlots * (genetEntries / 4)
	genetWrite(base+genetControl+0x0c, 8) // burst
	genetWrite(r+0x10, genetSlots<<16|etherBuffer)
	genetWrite(r+0x14, 0)
	genetWrite(r+0x18, 0)
	genetWrite(r+0x1c, genetSlots*genetEntries/4-1)
	genetWrite(r+0x20, 0)
	genetWrite(r+0x24, 1) // interrupt for each frame
	genetWrite(r+read, first)
	genetWrite(r+read+4, 0)
	genetWrite(r+write, first)
	genetWrite(r+write+4, 0)
	genetWrite(base+genetControl, 1<<16)
	genetWrite(base+genetControl+4, 1<<17|1)
}

func (d *genet) mdio(write bool, reg, value uint32) (uint32, bool) {
	command := uint32(2<<26 | 1<<21 | reg<<16)
	if write {
		command = 1<<26 | 1<<21 | reg<<16 | value
	}
	genetWrite(genetMDIO, command)
	genetWrite(genetMDIO, command|1<<29)
	for start := counter(); ; {
		value := genetRead(genetMDIO)
		if value>>29&1 == 0 {
			return value & 0xffff, write || value>>28&1 == 0
		}
		if counter()-start > frequency()/100 {
			return 0, false
		}
	}
}

func (d *genet) setSpeed(mbps uint32, full bool) {
	speed := uint32(0)
	if mbps == 1000 {
		speed = 2
	} else if mbps == 100 {
		speed = 1
	}
	command := speed<<2 | 3
	if !full {
		command |= 1 << 10
	}
	genetWrite(genetOOB, genetRead(genetOOB)&^(1<<5)|1<<16|1<<6|1<<4)
	genetWrite(genetCommand, command)
}

func (*genet) flush() {} // every send starts transmission

func (d *genet) Send(frame []byte) bool {
	if !cable.up || len(frame) > etherLargest {
		return false
	}
	for start := counter(); d.out-d.sent >= genetSlots-1; {
		done := genetRead(genetTx + genetRing + 8)
		d.sent += (done - d.sent) & 0xffff
		if counter()-start > frequency()/100 {
			return false
		}
	}
	slot := d.out % genetSlots
	size := outgoing(slot, genetHeader, frame)
	at := uintptr(genetTx) + uintptr(slot)*genetEntries
	genetWrite(at, size<<16|1<<14|1<<13|0x3f<<7|1<<6) // whole, with a checksum
	barrier()
	d.out++
	genetWrite(genetTx+genetRing+0x0c, d.out&0xffff)
	return true
}

func (d *genet) printLink() { cable.printSpeed() }

// filter has the controller compare all addresses with a list, which then also
// needs the broadcast address and its own. Without guests it knows its own
// anyway. The highest bit is for the first entry.
func (d *genet) filter() {
	enabled := uint32(0)
	add := func(i int, mac netstack.MAC) {
		at := genetFilter + 4 + uintptr(i)*8
		genetWrite(at, uint32(mac[0])<<8|uint32(mac[1]))
		genetWrite(at+4, uint32(mac[2])<<24|uint32(mac[3])<<16|uint32(mac[4])<<8|uint32(mac[5]))
		enabled |= 1 << uint(genetFilters-1-i)
	}
	if lan.Hosts() > 1 {
		add(0, netstack.MAC{255, 255, 255, 255, 255, 255})
		for i := range netstack.MaxHosts {
			if h := lan.Host(i); h != nil {
				add(i+1, h.MAC)
			}
		}
	}
	genetWrite(genetFilter, enabled)
}

func (d *genet) acknowledge() {
	genetWrite(genetClear, genetReceived)
	d.pending = true
}

func (d *genet) receive() bool {
	cable.watch()
	if !d.pending {
		return false
	}
	// More frames than one pass takes, or new ones, need another look.
	waiting := (genetRead(genetRx+genetRing+8) - d.in) & 0xffff
	d.pending = waiting > 64
	if waiting == 0 {
		return false
	}
	barrier()
	for range min(waiting, 64) {
		at := direct(etherFrame(etherIn, d.in%genetSlots))
		flushData(at, genetHeader)
		status := *(*uint32)(unsafe.Pointer(at))
		size := uintptr(status >> 16 & 0xfff)
		if status&0x601f == 0x6000 && size > genetHeader+2 && size <= genetHeader+2+etherLargest {
			flushData(at+genetHeader, size-genetHeader)
			lan.Input(bytesOf(at+genetHeader+2, size-genetHeader-2))
		}
		d.in++
	}
	barrier()
	genetWrite(genetRx+genetRing+0x0c, d.in&0xffff)
	return true
}
