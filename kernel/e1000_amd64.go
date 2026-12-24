//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/netstack"
)

// Intel's 82574L gigabit controller, which QEMU calls e1000e.
const (
	e1000ID     = 0x10d38086
	e1000Frames = 32
	e1000Buffer = 2048

	e1000Control     = 0x0000
	e1000Status      = 0x0008
	e1000Cause       = 0x00c0
	e1000Enable      = 0x00d0
	e1000Disable     = 0x00d8
	e1000RxControl   = 0x0100
	e1000TxControl   = 0x0400
	e1000TxGap       = 0x0410
	e1000Rx          = 0x2800 // address, length, head and tail of the ring
	e1000Tx          = 0x3800
	e1000TxThreshold = 0x3828
	e1000Multicast   = 0x5200
	e1000Address     = 0x5400

	e1000Done = 1 // descriptor status
)

type e1000 struct {
	base     uintptr
	memory   uint64
	rx, tx   *[e1000Frames][2]uint64
	in, out  *[e1000Frames][e1000Buffer]byte
	rxi, txi uint32
}

var intel e1000

func (d *e1000) init() string {
	pci := pciFind(0, e1000ID, 0)
	if pci == 0 {
		return "no supported network controller"
	}
	d.base = pci.open(128 << 10)
	d.memory = frames.Block()
	if d.base == 0 || d.memory == 0 {
		d.base = 0
		return "no memory for the network"
	}
	b := physicalMemory(d.memory, blockSize)
	clear(b)
	pages := unsafe.Pointer(&b[0])
	d.rx = (*[e1000Frames][2]uint64)(pages)
	d.tx = (*[e1000Frames][2]uint64)(unsafe.Add(pages, 0x1000))
	d.in = (*[e1000Frames][e1000Buffer]byte)(unsafe.Add(pages, 0x10000))
	d.out = (*[e1000Frames][e1000Buffer]byte)(unsafe.Add(pages, 0x20000))

	store32(d.base+e1000Disable, ^uint32(0))
	store32(d.base+e1000Control, load32(d.base+e1000Control)|1<<26) // reset
	delay(20000)
	store32(d.base+e1000Disable, ^uint32(0))
	load32(d.base + e1000Cause)
	store32(d.base+e1000Control, load32(d.base+e1000Control)&^(1<<3|1<<31)|1<<6) // link up
	for i := range uintptr(128) {
		store32(d.base+e1000Multicast+4*i, 0)
	}
	lo, hi := load32(d.base+e1000Address), load32(d.base+e1000Address+4)
	mac := netstack.MAC{byte(lo), byte(lo >> 8), byte(lo >> 16), byte(lo >> 24), byte(hi), byte(hi >> 8)}

	for i := range d.rx {
		d.rx[i][0] = d.memory + 0x10000 + uint64(i)*e1000Buffer
		d.tx[i][1] = e1000Done << 32
	}
	d.ring(e1000Rx, d.memory)
	d.ring(e1000Tx, d.memory+0x1000)
	store32(d.base+e1000TxThreshold, load32(d.base+e1000TxThreshold)|1<<22)
	store32(d.base+e1000TxGap, 0x00602008)
	store32(d.base+e1000TxControl, load32(d.base+e1000TxControl)&^(0x3ff<<12|0xff<<4)|0x40<<12|0x0f<<4|1<<3|1<<1)
	store32(d.base+e1000RxControl, 1<<26|1<<15|1<<1) // no CRC, broadcast, on
	barrier()
	store32(d.base+e1000Rx+0x18, e1000Frames-1)
	if !pci.interruptAt(networkVector) {
		return "the network controller has no MSI"
	}
	store32(d.base+e1000Enable, 1<<7|1<<6|1<<4|1<<2)

	if msg := attach(d, mac); msg != "" {
		d.base = 0
		return msg
	}
	findAddresses()
	waitForAddress(4)
	return ""
}

// filter fills the 15 receive addresses. The first stays as it is.
func (d *e1000) filter() {
	for i := 1; i < netstack.MaxHosts; i++ {
		lo, hi := uint32(0), uint32(0)
		if h := lan.Host(i); h != nil {
			lo = uint32(h.MAC[0]) | uint32(h.MAC[1])<<8 | uint32(h.MAC[2])<<16 | uint32(h.MAC[3])<<24
			hi = uint32(h.MAC[4]) | uint32(h.MAC[5])<<8 | 1<<31
		}
		// A bridge must not combine the two.
		at := d.base + e1000Address + uintptr(i)*8
		store32(at, lo)
		load32(d.base + e1000Status)
		store32(at+4, hi)
		load32(d.base + e1000Status)
	}
}

var _ [15 - netstack.MaxHosts]byte

func (d *e1000) ring(reg uintptr, addr uint64) {
	store32(d.base+reg, uint32(addr))
	store32(d.base+reg+4, uint32(addr>>32))
	store32(d.base+reg+8, e1000Frames*16)
	store32(d.base+reg+0x10, 0)
	store32(d.base+reg+0x18, 0)
}

func ringStatus(entry *[2]uint64) uint32 {
	return load32(uintptr(unsafe.Pointer(entry)) + 12)
}

func (d *e1000) Send(frame []byte) bool {
	slot := d.txi % e1000Frames
	if len(frame) > e1000Buffer {
		return false
	}
	for start := counter(); ringStatus(&d.tx[slot])&e1000Done == 0; {
		if counter()-start > frequency()/100 {
			return false // e.g. without a cable
		}
	}
	const command = 0xb // end of packet, checksum, report the status
	n := copy(d.out[slot][:], frame)
	d.tx[slot] = [2]uint64{d.memory + 0x20000 + uint64(slot)*e1000Buffer, uint64(n) | command<<24}
	d.txi++
	barrier()
	store32(d.base+e1000Tx+0x18, d.txi%e1000Frames)
	return true
}

func (d *e1000) acknowledge() { load32(d.base + e1000Cause) }

func (d *e1000) receive() bool {
	received := false
	for range e1000Frames {
		slot := d.rxi % e1000Frames
		entry := &d.rx[slot]
		status := ringStatus(entry)
		if status&e1000Done == 0 {
			break
		}
		barrier()
		// One buffer has a whole frame. Skip those with errors.
		size := uint32(entry[1]) & 0xffff
		if status&2 != 0 && status>>8&0xff == 0 && size <= e1000Buffer {
			lan.Input(d.in[slot][:size])
		}
		entry[1] = 0
		barrier()
		store32(d.base+e1000Rx+0x18, slot)
		d.rxi++
		received = true
	}
	return received
}
