//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/buffer"
	"github.com/adrianliechti/capybara/internal/netstack"
)

// Intel's gigabit controllers. The 82574L, which QEMU calls e1000e, is the plain
// one. Those in chipsets are close to it. The others have several queues with
// descriptors of their own, of which the first queue is in use, and QEMU has one
// of them as igb.
const (
	intelPlain      = iota
	intelChipset    // I217, I218
	intelNewChipset // I219
	intelQueues
	intelNewQueues // I210, I225, I226: buffers that survive a reset
)

const (
	e1000Control     = 0x0000
	e1000Status      = 0x0008
	e1000PHY         = 0x0020
	e1000Cause       = 0x00c0 // of interrupts
	e1000Enable      = 0x00d0
	e1000Disable     = 0x00d8
	e1000RxControl   = 0x0100
	e1000TxControl   = 0x0400
	e1000TxGap       = 0x0410
	e1000RxBuffers   = 0x2404
	e1000TxBuffers   = 0x3404
	e1000Multicast   = 0x5200
	e1000Address     = 0x5400
	e1000Chipset     = 0x5bbc
	e1000TxThreshold = 0x28 // from the start of a ring's registers
	e1000RxFormat    = 0x0c

	e1000Done = 1 // descriptor status
	e1000On   = 1 << 25
)

type e1000 struct {
	nicRings
	kind   byte
	queues bool    // of the kinds with several
	rxAt   uintptr // registers of the rings
	txAt   uintptr
}

var intel e1000

func (d *e1000) mac() netstack.MAC {
	lo, hi := load32(d.base+e1000Address), load32(d.base+e1000Address+4)
	return netstack.MAC{byte(lo), byte(lo >> 8), byte(lo >> 16), byte(lo >> 24), byte(hi), byte(hi >> 8)}
}

func (d *e1000) start(kind byte, base uintptr, memory uint64) string {
	d.kind, d.queues = kind, kind >= intelQueues
	receive := 128
	if d.queues {
		receive = nicMaxRx
	}
	d.place(base, memory, receive)
	d.rxAt, d.txAt = 0x2800, 0x3800
	if d.queues {
		d.rxAt, d.txAt = 0xc000, 0xe000
	}
	before := d.mac()
	store32(base+e1000Disable, ^uint32(0))
	store32(base+e1000RxControl, 0)
	store32(base+e1000TxControl, 1<<3)
	load32(base + e1000Status)
	delay(10000)
	switch kind {
	case intelNewChipset:
		// Without this the next reset can stop it for good.
		store32(base+e1000Chipset, load32(base+e1000Chipset)|1<<13)
	case intelNewQueues:
		// Only a loss of power would undo what another system wrote.
		store32(base+e1000RxBuffers, 0xa2)
		store32(base+e1000TxBuffers, 0x04000014)
	}
	control := load32(base+e1000Control)&^(1<<31|1<<12|1<<11|1<<3) | 1<<6 // find the speed, link up
	store32(base+e1000Control, control|1<<26)                             // reset
	delay(20000)
	store32(base+e1000Control, control)
	delay(20000)
	if d.queues && load32(base+e1000Status)&2 == 0 {
		store32(base+e1000Control, control|1<<31|1<<26) // the PHY too
		delay(20000)
		store32(base+e1000Control, control)
		delay(20000)
		// Have the PHY look for a link. Not all of them start by themselves. Its
		// number is 1, or 0 in the I225 and I226. The wrong one has no effect.
		for phy := range uint32(2) {
			store32(base+e1000PHY, 1<<26|phy<<21|1<<12|1<<9)
			waitBits(base+e1000PHY, 1<<28, 1<<28, 10000)
		}
	}
	if load32(base+e1000Status) == ^uint32(0) {
		return "it does not answer"
	}
	store32(base+e1000Disable, ^uint32(0))
	load32(base + e1000Cause)
	for i := range uintptr(128) {
		store32(base+e1000Multicast+4*i, 0)
	}
	mac := d.mac()
	if !validMAC(mac) {
		mac = before
	}
	if !validMAC(mac) {
		return "it has no address"
	}
	store32(base+e1000Address, uint32(mac[0])|uint32(mac[1])<<8|uint32(mac[2])<<16|uint32(mac[3])<<24)
	store32(base+e1000Address+4, uint32(mac[4])|uint32(mac[5])<<8|1<<31)

	for i := range d.rx {
		d.give(i)
	}
	for i := range d.tx {
		d.tx[i][1] = e1000Done << 32
	}
	if d.queues {
		store32(base+d.rxAt+e1000TxThreshold, 0)
		store32(base+d.txAt+e1000TxThreshold, 0)
	}
	d.ring(d.rxAt, memory, len(d.rx))
	d.ring(d.txAt, memory+nicTx, len(d.tx))
	switch {
	case d.queues:
		store32(base+d.rxAt+e1000RxFormat, e1000On|nicBuffer>>10)
		for _, ring := range [...]uintptr{d.rxAt, d.txAt} {
			at := base + ring + e1000TxThreshold
			store32(at, load32(at)|e1000On)
			if !waitBits(at, e1000On, e1000On, 10000) {
				return "its queues do not start"
			}
		}
	case kind != intelPlain:
		// The threshold for sending, and to write back each descriptor.
		at := base + d.txAt + e1000TxThreshold
		store32(at, load32(at)&^0x3f3f3f|1<<24|1<<22|1<<16|0x1f)
	default:
		at := base + d.txAt + e1000TxThreshold
		store32(at, load32(at)|1<<22)
	}
	if !d.queues {
		store32(base+e1000TxGap, 0x00602008)
	}
	store32(base+e1000TxControl, load32(base+e1000TxControl)&^(0x3ff<<12|0xff<<4)|0x40<<12|0x0f<<4|1<<3|1<<1)
	store32(base+e1000RxControl, 1<<26|1<<15|1<<1) // no CRC, broadcast, on
	barrier()
	store32(base+d.rxAt+0x18, uint32(len(d.rx)-1))
	if msg := attach(d, mac); msg != "" {
		return msg
	}
	store32(base+e1000Enable, 1<<7|1<<6|1<<4|1<<2)
	return ""
}

func validMAC(m netstack.MAC) bool { return m != netstack.MAC{} && m[0]&1 == 0 }

// give has the controller fill a buffer. With queues, its answer replaces the
// address.
func (d *e1000) give(i int) {
	d.rx[i] = [2]uint64{d.memory + nicIn + uint64(i)*nicBuffer, 0}
}

func (d *e1000) printLink() {}

// filter fills the 15 receive addresses. The first stays as it is.
func (d *e1000) filter() {
	if d.kind == intelChipset || d.kind == intelNewChipset {
		// Few of theirs are free, and the firmware can lock them. The switch
		// drops what is for others.
		control := load32(d.base+e1000RxControl) &^ (1 << 3)
		for i := 1; i < netstack.MaxHosts; i++ {
			if lan.Host(i) != nil {
				control |= 1 << 3
			}
		}
		store32(d.base+e1000RxControl, control)
		return
	}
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

func (d *e1000) ring(reg uintptr, addr uint64, count int) {
	store32(d.base+reg, uint32(addr))
	store32(d.base+reg+4, uint32(addr>>32))
	store32(d.base+reg+8, uint32(count*16))
	store32(d.base+reg+0x10, 0)
	store32(d.base+reg+0x18, 0)
}

func ringStatus(entry *[2]uint64) uint32 {
	return load32(uintptr(unsafe.Pointer(entry)) + 12)
}

// Leave a slot free. A wrapped tail equal to the head means empty.
func (d *e1000) canSend(slot uint32) bool {
	next := (slot + 1) % nicTxFrames
	return ringStatus(&d.tx[next])&e1000Done != 0 && ringStatus(&d.tx[slot])&e1000Done != 0
}

func (d *e1000) Send(frame []byte) bool {
	slot := d.txi % nicTxFrames
	if len(frame) > nicBuffer {
		return false
	}
	if !d.canSend(slot) {
		d.flush()
		for start := counter(); !d.canSend(slot); {
			if counter()-start > frequency()/100 {
				return false // e.g. without a cable
			}
		}
	}
	// Observe completion before overwriting a buffer the device owned.
	barrier()
	n := buffer.Copy(d.out[slot][:], frame)
	command := uint64(n) | 0xb<<24 // end of packet, checksum, report the status
	if d.queues {
		command |= 0x23<<20 | uint64(n)<<46
	}
	d.tx[slot] = [2]uint64{d.memory + nicOut + uint64(slot)*nicBuffer, command}
	d.txi++
	d.pending++
	if !batchSends || d.pending >= nicBurst {
		d.flush()
	}
	return true
}

func (d *e1000) flush() {
	if d.pending != 0 {
		barrier()
		store32(d.base+d.txAt+0x18, d.txi%nicTxFrames)
		d.pending = 0
	}
}

// acknowledge reads the reasons. Not every controller forgets them with that.
func (d *e1000) acknowledge() {
	at := d.base + e1000Cause
	if cause := load32(at); d.queues {
		store32(at, cause)
	}
}

func (d *e1000) receive() bool {
	start := d.rxi
	for range d.rx {
		slot := d.rxi % uint32(len(d.rx))
		entry := &d.rx[slot]
		var status uint32
		if d.queues { // the two halves have changed places
			status = load32(uintptr(unsafe.Pointer(entry)) + 8)
		} else {
			status = ringStatus(entry)
		}
		if status&e1000Done == 0 {
			break
		}
		if d.rxi == start {
			lan.BeginInput()
		}
		barrier()
		size, bad := uint32(entry[1])&0xffff, status>>8&0xff
		if d.queues {
			size, bad = uint32(entry[1]>>32)&0xffff, status>>31
		}
		// One buffer has a whole frame. Skip those with errors.
		if status&2 != 0 && bad == 0 && size <= nicBuffer {
			lan.Input(d.in[slot][:size])
		}
		d.give(int(slot))
		d.rxi++
		// The controller may refill a descriptor only once it is
		// behind the tail. Publish small groups even on a busy ring.
		if (d.rxi-start)%nicBurst == 0 {
			barrier()
			store32(d.base+d.rxAt+0x18, slot)
		}
	}
	if (d.rxi-start)%nicBurst != 0 {
		barrier()
		store32(d.base+d.rxAt+0x18, (d.rxi-1)%uint32(len(d.rx)))
	}
	if start == d.rxi {
		return false
	}
	lan.EndInput()
	return true
}
