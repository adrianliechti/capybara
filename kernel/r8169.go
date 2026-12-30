//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/buffer"
	"github.com/adrianliechti/capybara/internal/netstack"
)

// Realtek's RTL8111 and RTL8168, which are gigabit controllers. The emulator
// only has the older RTL8139, whose mode C+ has the same descriptors and most of
// the registers. No real controller has run this yet.
const realtekOld = 1

const (
	realtekFilter   = 0x08
	realtekTx       = 0x20 // address of the ring
	realtekCommand  = 0x37 // reset, receive, send
	realtekSend     = 0x38
	realtekMask     = 0x3c // of interrupts
	realtekCause    = 0x3e
	realtekTxConfig = 0x40
	realtekRxConfig = 0x44
	realtekMissed   = 0x4c // 24 bits on the RTL8139
	realtekLock     = 0x50
	realtekPHY      = 0x60
	realtekLink     = 0x6c
	realtekNewPHY   = 0xb8
	realtekOldSend  = 0xd9
	realtekMost     = 0xda // size of a frame
	realtekMode     = 0xe0
	realtekDelay    = 0xe2 // of interrupts
	realtekRx       = 0xe4
	realtekLargest  = 0xec // to send, in units of 128 bytes
	realtekMisc     = 0xf0

	// The first word of a descriptor.
	realtekOwn   = 1 << 31 // the controller has it
	realtekLast  = 1 << 30 // of the ring
	realtekWhole = 3 << 28 // a frame in one buffer
	realtekBad   = 1 << 21
)

type r8169 struct {
	nicRings
	old bool
}

var realtek r8169

func (d *r8169) start(kind byte, base uintptr, memory uint64) string {
	d.place(base, memory, 64) // the most the RTL8139 in C+ mode permits
	d.old = kind == realtekOld
	store16(base+realtekMask, 0)
	store8(base+realtekCommand, 0x10)
	for begin := counter(); load8at(base+realtekCommand)&0x10 != 0; {
		if counter()-begin > frequency()/10 {
			return "it does not come out of its reset"
		}
	}
	// Another system can have left the PHY behind a gate, which a reset does not
	// open.
	newer := false
	if !d.old {
		store32(base+realtekMisc, load32(base+realtekMisc)&^(1<<19))
		// The RTL8168G and later have an extra bus to the PHY.
		newer = load32(base+realtekTxConfig)>>20&0x7c0 >= 0x4c0 && load32(base+realtekTxConfig)>>20&0x700 != 0x700
	}
	lo, hi := load32(base), load32(base+4)
	mac := netstack.MAC{byte(lo), byte(lo >> 8), byte(lo >> 16), byte(lo >> 24), byte(hi), byte(hi >> 8)}
	if !validMAC(mac) {
		return "it has no address"
	}
	if !d.old && load8at(base+realtekLink)&2 == 0 {
		// Wake the PHY and have it look for a link.
		const again = 1<<12 | 1<<9
		if newer {
			store32(base+realtekNewPHY, 1<<31|0xa400<<15|again)
		} else {
			store32(base+realtekPHY, 1<<31|again)
		}
	}

	for i := range d.rx {
		d.give(i)
	}
	d.tx[nicTxFrames-1][0] = realtekLast
	store8(base+realtekLock, 0xc0)
	mode := load16at(base+realtekMode) &^ (1 << 6) // keep the tags of VLANs
	if d.old {
		mode |= 1<<3 | 3 // C+
	}
	store16(base+realtekMode, mode)
	if !d.old {
		store16(base+realtekDelay, 0)
		store8(base+realtekLargest, 0x3f)
	}
	store16(base+realtekMost, 1536)
	for reg, addr := range [...]uint64{memory + nicTx, memory} {
		at := base + [...]uintptr{realtekTx, realtekRx}[reg]
		store32(at+4, uint32(addr>>32))
		store32(at, uint32(addr))
	}
	store8(base+realtekLock, 0)
	barrier()
	store8(base+realtekCommand, 0xc)
	store32(base+realtekTxConfig, load32(base+realtekTxConfig)&^(7<<8)|3<<24|7<<8)
	config := uint32(7<<13 | 7<<8)
	if newer {
		config |= 1 << 11 // no early start, whose frames came in parts
	}
	store32(base+realtekRxConfig, config)
	store32(base+realtekFilter, 0)
	store32(base+realtekFilter+4, 0)
	if msg := attach(d, mac); msg != "" {
		return msg
	}
	if d.old {
		// Bursts of either data or ACKs from concurrent LAN connections
		// can exhaust the C+ ring before the next poll.
		lan.LocalTCPBudget = 64 << 10
	}
	d.filter()
	store16(base+realtekCause, 0xffff)
	store16(base+realtekMask, 1<<5|1<<4|1<<1|1<<0)
	return ""
}

func (d *r8169) give(i int) {
	flags := uint32(realtekOwn | nicBuffer - 8)
	if i == len(d.rx)-1 {
		flags |= realtekLast
	}
	at := uintptr(unsafe.Pointer(&d.rx[i]))
	d.rx[i][1] = d.memory + nicIn + uint64(i)*nicBuffer
	store32(at+4, 0)
	barrier()
	store32(at, flags)
}

func (d *r8169) printLink() {
	if d.old {
		if n := load32(d.base+realtekMissed) & 0xffffff; n != 0 {
			printText("lost  ")
			printNumber(uint64(n))
			printText(" missed by RTL8139\n")
		}
	}
}

// filter knows only one address, so it takes all for guests with their own. The
// switch drops what is for others.
func (d *r8169) filter() {
	config := load32(d.base+realtekRxConfig)&^0x3f | 1<<3 | 1<<1
	for i := 1; i < netstack.MaxHosts; i++ {
		if lan.Host(i) != nil {
			config |= 1
		}
	}
	store32(d.base+realtekRxConfig, config)
}

func (d *r8169) Send(frame []byte) bool {
	slot := d.txi % nicTxFrames
	if len(frame) > nicBuffer {
		return false
	}
	at := uintptr(unsafe.Pointer(&d.tx[slot]))
	if load32(at)&realtekOwn != 0 {
		d.flush()
		for start := counter(); load32(at)&realtekOwn != 0; {
			if counter()-start > frequency()/100 {
				return false // e.g. without a cable
			}
		}
	}
	// Observe completion before overwriting a buffer the device owned.
	barrier()
	n := buffer.Copy(d.out[slot][:], frame)
	if n < 60 {
		clear(d.out[slot][n:60]) // not all of them fill up short frames
		n = 60
	}
	flags := uint32(realtekOwn|realtekWhole) | uint32(n)
	if slot == nicTxFrames-1 {
		flags |= realtekLast
	}
	d.tx[slot][1] = d.memory + nicOut + uint64(slot)*nicBuffer
	barrier()
	store32(at, flags)
	d.txi++
	d.pending++
	if !batchSends || d.pending >= nicBurst {
		d.flush()
	}
	return true
}

func (d *r8169) flush() {
	if d.pending == 0 {
		return
	}
	d.pending = 0
	barrier()
	if d.old {
		store8(d.base+realtekOldSend, 1<<6)
	} else {
		store8(d.base+realtekSend, 1<<6)
	}
}

func (d *r8169) acknowledge() {
	store16(d.base+realtekCause, load16at(d.base+realtekCause))
}

func (d *r8169) receive() bool {
	received := false
	for range d.rx {
		slot := d.rxi % uint32(len(d.rx))
		status := load32(uintptr(unsafe.Pointer(&d.rx[slot])))
		if status&realtekOwn != 0 {
			break
		}
		if !received {
			lan.BeginInput()
		}
		barrier()
		size := status & 0x3fff // with the checksum
		if status&realtekWhole == realtekWhole && status&realtekBad == 0 && size > 4 && size <= nicBuffer {
			lan.Input(d.in[slot][:size-4])
		}
		d.give(int(slot))
		d.rxi++
		received = true
	}
	if received {
		lan.EndInput()
	}
	return received
}

// Accesses to registers that are smaller than 32 bits. The compiler must not
// leave them out or combine them.
