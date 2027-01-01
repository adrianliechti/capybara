//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/buffer"
	"github.com/adrianliechti/capybara/internal/netstack"
)

// Realtek's RTL8111 and RTL8168, which are gigabit controllers. The emulator
// only has the older RTL8139, whose mode C+ has the same descriptors and most of
// the registers. Of the real ones, only the RTL8111EP of a ThinkCentre M75q has
// run this.
const realtekOld = 1

const (
	realtekFilter   = 0x08
	realtekCounts   = 0x10 // address for the controller's own counters
	realtekTx       = 0x20 // address of the ring
	realtekCommand  = 0x37 // reset, receive, send
	realtekSend     = 0x38
	realtekMask     = 0x3c // of interrupts
	realtekCause    = 0x3e
	realtekTxConfig = 0x40
	realtekRxConfig = 0x44
	realtekMissed   = 0x4c // 24 bits on the RTL8139
	realtekLock     = 0x50
	realtekClock    = 0x53 // whether the controller may stop that of the bus
	realtekReady    = 0x54 // for the bus to lose its power, among others
	realtekASPM     = 0x56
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

	// Only the RTL8168G and later.
	realtekValue  = 0x70 // for the registers behind realtekInner
	realtekInner  = 0x74
	realtekBus    = 0x80 // the electrical side of PCI Express
	realtekMAC    = 0xb0 // a bus to parts of the controller
	realtekSaving = 0xd0 // of power
	realtekOwner  = 0xd3 // the firmware or a driver, and the state of the queues
	realtekSleep  = 0xf2
	realtekBMC    = 0xf8 // the path of a management processor

	// The first word of a descriptor.
	realtekOwn   = 1 << 31 // the controller has it
	realtekLast  = 1 << 30 // of the ring
	realtekWhole = 3 << 28 // a frame in one buffer
	realtekBad   = 1 << 21

	realtekFull = 1 << 4 // an event: no descriptor was left for a frame

	nicCounts = 0x3000 // behind the rings
)

var _ [nicCounts - (nicTx + nicTxFrames*16)]byte

type r8169 struct {
	nicRings
	old      bool
	newer    bool   // the RTL8168G and later
	ep       bool   // the RTL8111EP
	chip     uint32 // its number, as Linux shows it (XID)
	dash     bool   // its management processor is in use
	done     uint32 // frames that have left the ring to send
	moved    uint64 // when the last one did, or none was there
	began    uint64 // the last reset
	starved  uint32 // events without a descriptor since the last frame came in
	restarts uint64
}

var realtek r8169

func (d *r8169) start(kind byte, base uintptr, memory uint64) string {
	receive := 256
	if kind == realtekOld {
		receive = 64 // the most the RTL8139 in C+ mode permits
	}
	d.place(base, memory, receive)
	d.old = kind == realtekOld
	d.chip = load32(base+realtekTxConfig) >> 20 & 0xfcf
	d.newer = !d.old && d.chip&0x7c0 >= 0x4c0 && d.chip&0x700 != 0x700
	d.ep = d.newer && d.chip&0x7cf == 0x502
	store16(base+realtekMask, 0)
	if d.managed() {
		d.announce()
	}
	if msg := d.run(); msg != "" {
		return msg
	}
	if msg := attach(d, d.address()); msg != "" {
		return msg
	}
	if d.old {
		// Bursts of either data or ACKs from concurrent LAN connections
		// can exhaust the C+ ring before the next poll.
		lan.LocalTCPBudget = 64 << 10
	} else {
		d.count(1)
	}
	d.listen()
	return ""
}

func (d *r8169) address() netstack.MAC {
	lo, hi := load32(d.base), load32(d.base+4)
	return netstack.MAC{byte(lo), byte(lo >> 8), byte(lo >> 16), byte(lo >> 24), byte(hi), byte(hi >> 8)}
}

// rxConfig leaves the address filter closed until listen. Bits 13 to 15
// are a threshold on the RTL8139 and RTL8169. Later chips use them to
// fetch descriptors. On the RTL8111EP bit 13 stopped the ring after one lap.
func (d *r8169) rxConfig() uint32 {
	switch {
	case d.newer:
		return 1<<15 | 1<<14 | 1<<11 | 7<<8 // disable early receive
	case d.old:
		return 7<<13 | 7<<8
	default:
		return 1<<15 | 7<<8
	}
}

// run resets the controller and gives it empty rings. It takes no frames from
// the cable until listen.
func (d *r8169) run() string {
	base, memory := d.base, d.memory
	d.began = counter()
	config := d.rxConfig()
	store16(base+realtekMask, 0)
	if d.ep {
		// Set receive mode before reset, as Linux does. With only the
		// later write the M75q reported frames with empty headers.
		store32(base+realtekRxConfig, config)
		store16(base+realtekCause, 0xffff)
		load8at(base + realtekCommand) // drain posted PCI writes
	}
	if d.newer {
		d.takeOver()
	}
	store8(base+realtekCommand, 0x10)
	for begin := counter(); load8at(base+realtekCommand)&0x10 != 0; {
		if counter()-begin > frequency()/10 {
			return "it does not come out of its reset"
		}
	}
	// Another system can have left the PHY behind a gate, which a reset does not
	// open.
	if !d.old && !d.newer {
		store32(base+realtekMisc, load32(base+realtekMisc)&^(1<<19))
	}
	if !validMAC(d.address()) {
		return "it has no address"
	}
	if !d.old && load8at(base+realtekLink)&2 == 0 {
		// Wake the PHY and have it look for a link.
		const again = 1<<12 | 1<<9
		if d.newer {
			// These have an extra bus to the PHY.
			store32(base+realtekNewPHY, 1<<31|0xa400<<15|again)
		} else {
			store32(base+realtekPHY, 1<<31|again)
		}
	}

	d.rxi, d.txi, d.pending = 0, 0, 0
	d.done, d.moved, d.starved = 0, counter(), 0
	for i := range d.rx {
		if d.ep {
			// Clean each header line once while the receiver is stopped.
			writeBack(uintptr(unsafe.Pointer(&d.in[i][0])), 64)
		}
		d.give(i)
	}
	clear(d.tx[:])
	d.tx[nicTxFrames-1][0] = realtekLast
	store8(base+realtekLock, 0xc0)
	mode := load16at(base+realtekMode) &^ (1 << 6) // keep the tags of VLANs
	if d.old {
		mode |= 1<<3 | 3 // C+
	} else {
		mode &= 1<<13 | 1<<5 | 3 // nothing that the firmware wanted for itself
	}
	store16(base+realtekMode, mode)
	if !d.old {
		store16(base+realtekDelay, 0)
		store8(base+realtekLargest, 0x3f)
	}
	if d.newer {
		store8(base+realtekLargest, 0x27)
		// Have the filter take the address, and the bus stay awake.
		lo, hi := load32(base), load32(base+4)
		store32(base+4, hi&0xffff)
		store32(base, lo)
		store8(base+realtekASPM, load8at(base+realtekASPM)&^1)
		store8(base+realtekClock, load8at(base+realtekClock)&^0x80)
		store8(base+realtekReady, load8at(base+realtekReady)&^2)
		d.changeMAC(0xc0ac, 0, 0x1f80) // or wake up for frames
		if d.ep {
			d.changeBus(0x00, 0, 0x80)
			d.changeBus(0x0d, 0x100, 0x200)
			d.changeBus(0x19, 0x8021, 0)
			d.changeBus(0x1e, 0, 0x2000)
		}
		d.prepare()
	}
	store16(base+realtekMost, 1536)
	d.ring(realtekTx, memory+nicTx)
	d.ring(realtekRx, memory)
	store8(base+realtekLock, 0)
	barrier()
	if d.ep {
		load8at(base + realtekCommand) // commit both ring addresses before enable
	}
	store8(base+realtekCommand, 0xc)
	sending := load32(base+realtekTxConfig)&^(7<<8) | 3<<24 | 7<<8
	if d.newer {
		sending = 3<<24 | 7<<8 | 1<<7 // it divides its memory by itself
	}
	store32(base+realtekTxConfig, sending)
	store32(base+realtekRxConfig, config)
	store32(base+realtekFilter, 0)
	store32(base+realtekFilter+4, 0)
	return ""
}

// Write the high half of each ring address first, as in Linux r8169.
func (d *r8169) ring(reg uintptr, address uint64) {
	store32(d.base+reg+4, uint32(address>>32))
	store32(d.base+reg, uint32(address))
}

func (d *r8169) listen() {
	d.filter()
	store16(d.base+realtekCause, 0xffff)
	store16(d.base+realtekMask, 1<<5|1<<4|1<<1|1<<0)
}

// stuck says whether the controller has stopped although it has something to do.
// With a cable, no frame waits for seconds. And it cannot be without a descriptor
// time and again while it has them all. A reset takes up to a third of a second,
// in which nothing else runs, so there is time between two of them.
func (d *r8169) stuck() bool {
	now := counter()
	if now-d.began < 2*frequency() {
		return false
	}
	if d.starved >= 10 {
		return true
	}
	for d.done != d.txi && load32(uintptr(unsafe.Pointer(&d.tx[d.done%nicTxFrames])))&realtekOwn == 0 {
		d.done++
		d.moved = now
	}
	if d.done == d.txi {
		d.moved = now
	}
	if now-d.moved < 2*frequency() {
		return false
	}
	d.moved = now
	return load8at(d.base+realtekLink)&2 != 0
}

// restart loses the frames in the rings, which their senders repeat.
func (d *r8169) restart() {
	d.restarts++
	if d.run() == "" {
		d.listen()
	}
}

// managed says whether the controller has a management processor (DASH), which
// shares the cable: the RTL8111EP, RTL8111FP and RTL8117.
func (d *r8169) managed() bool {
	return d.ep || d.newer && d.chip&0x7ce == 0x54a
}

// wait gives the controller a moment to set some bits, or to clear them.
func (d *r8169) wait(reg uintptr, bits byte, set bool, us uint64) {
	for begin := counter(); (load8at(d.base+reg)&bits == bits) != set; {
		if counter()-begin > frequency()/1000000*us {
			return
		}
	}
}

// announce tells the management processor that a driver is there, and waits until
// it leaves the frames of the machine alone. Even one that is not in use has a
// program that wants to be told.
func (d *r8169) announce() {
	at := uint32(2 << 16)
	if !d.ep {
		at |= 0xf70 << 18
	}
	d.inner(at|0x180, 1, 5)
	d.inner(at|0x30, 1, d.innerValue(at|0x30)|1)
	d.dash = d.innerValue(at|0x128)&1 != 0
	for i := 0; d.dash && i < 30 && d.innerValue(at|0x124)&1 == 0; i++ {
		delay(10000)
	}
}

// part takes the way between the management processor and the cable.
func (d *r8169) part() {
	base := d.base
	store8(base+realtekBMC+1, load8at(base+realtekBMC+1)&^1)
	d.wait(realtekBMC+3, 0x20, true, 100000) // as long as Realtek's driver does
	store8(base+realtekBMC+3, load8at(base+realtekBMC+3)|0x20)
	store8(base+realtekBMC, load8at(base+realtekBMC)&^1)
}

// takeOver ends the mode in which the firmware of a PC leaves the controller to
// manage or wake the machine. The link is up in it, but no frame gets to the
// rings or from them.
func (d *r8169) takeOver() {
	base := d.base
	if d.managed() {
		d.part()
	}
	store32(base+realtekMisc, load32(base+realtekMisc)|1<<19) // nothing comes in
	delay(2000)
	if d.ep {
		d.wait(realtekTxConfig+1, 1<<3, true, 4200) // TxConfig bit 11, transmit queue empty
	}
	d.wait(realtekOwner, 0x30, true, 4200) // the queues are empty
	store8(base+realtekCommand, load8at(base+realtekCommand)&^0xc)
	delay(1000)
	store8(base+realtekOwner, load8at(base+realtekOwner)&^0x80)
	d.changeMAC(0xe8de, 1<<14, 0)
	d.wait(realtekOwner, 2, true, 4200)
	d.changeMAC(0xe8de, 0, 1<<15)
	d.wait(realtekOwner, 2, true, 4200)
}

func (d *r8169) changeMAC(reg, clear, set uint32) {
	store32(d.base+realtekMAC, reg<<15)
	value := load32(d.base+realtekMAC) & 0xffff
	store32(d.base+realtekMAC, 1<<31|reg<<15|value&^clear|set)
}

func (d *r8169) changeBus(reg, clear, set uint32) {
	at := d.base + realtekBus
	store32(at, reg<<16)
	for begin := counter(); load32(at)>>31 == 0; {
		if counter()-begin > frequency()/1000 {
			return // rather than write what was not read
		}
	}
	store32(at, 1<<31|reg<<16|load32(at)&0xffff&^clear|set)
	for begin := counter(); load32(at)>>31 != 0 && counter()-begin < frequency()/1000; {
	}
	delay(10)
}

// count has the controller write its own counters to memory, or clear them.
func (d *r8169) count(command uint32) *[8]uint64 {
	at := d.memory + nicCounts
	store32(d.base+realtekCounts+4, uint32(at>>32))
	store32(d.base+realtekCounts, uint32(at))
	store32(d.base+realtekCounts, uint32(at)|command)
	for begin := counter(); load32(d.base+realtekCounts)&command != 0 && counter()-begin < frequency()/100; {
	}
	barrier()
	return (*[8]uint64)(unsafe.Pointer(direct(uintptr(at))))
}

// inner changes a register that is not among those of the PCI device. A bit of
// lanes stands for each byte that changes.
func (d *r8169) inner(reg, lanes, value uint32) {
	store32(d.base+realtekValue, value)
	store32(d.base+realtekInner, 1<<31|lanes<<12|reg)
	for begin := counter(); load32(d.base+realtekInner)>>31 != 0 && counter()-begin < frequency()/100; {
	}
}

func (d *r8169) innerValue(reg uint32) uint32 {
	store32(d.base+realtekInner, 0xf<<12|reg)
	for begin := counter(); load32(d.base+realtekInner)>>31 == 0 && counter()-begin < frequency()/100; {
	}
	return load32(d.base + realtekValue)
}

// prepare divides the memory for frames, and starts the filter of addresses.
func (d *r8169) prepare() {
	low, high := uint32(0x38), uint32(0x48)
	if d.managed() {
		low, high = 0x2f, 0x5f
		d.part() // the reset has connected it again
	}
	d.inner(0xc8, 0xf, 0x08<<16|0x02)
	d.inner(0xe8, 0xf, 0x10<<16|0x06)
	d.inner(0xcc, 1, low)
	d.inner(0xd0, 1, high)
	filter := d.innerValue(0xdc)
	d.inner(0xdc, 0xf, filter&^1)
	d.inner(0xdc, 0xf, filter|1)
	if d.chip&0x7c0 >= 0x500 {
		d.inner(0x5f0, 3, 0x4f87)
	}
	store32(d.base+realtekMisc, load32(d.base+realtekMisc)&^(1<<19)) // frames may come in
	d.inner(0xc0, 3, 0)
	d.inner(0xb8, 3, 0)
	store8(d.base+realtekSaving, load8at(d.base+realtekSaving)&^0xc0)
	store8(d.base+realtekSleep, load8at(d.base+realtekSleep)&^0x40)
	if d.ep {
		// Nobody but Realtek knows what these are, but Linux has them as well.
		d.inner(0x2fc, 0xf, d.innerValue(0x2fc)&^6|1)
		d.changeMAC(0xd3e2, 0xfff, 0x271)
		d.changeMAC(0xd3e4, 0xff, 0)
		d.changeMAC(0xe860, 0, 0x80)
	}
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
		return
	}
	printText("link  ")
	switch state := load8at(d.base + realtekLink); {
	case state&2 == 0:
		printText("no cable")
	case state&0x10 != 0:
		printText("1000 Mbit/s")
	case state&8 != 0:
		printText("100 Mbit/s")
	default:
		printText("10 Mbit/s")
	}
	printText("  chip ")
	printID(d.chip)
	if d.ep {
		if d.memory>>32 != 0 {
			printText("  DMA >4G yes")
		} else {
			printText("  DMA >4G no")
		}
	}
	printText("  restarts ")
	printNumber(d.restarts)
	if d.managed() {
		if d.dash {
			printText("  management on")
		} else {
			printText("  management off")
		}
	}
	n := d.count(8)
	printText("\nwire  sent ")
	printNumber(n[0])
	printText("  failed ")
	printNumber(n[2])
	printText("  received ")
	printNumber(n[1])
	printText("  bad ")
	printNumber(n[3] & 0xffffffff)
	printText("  missed ")
	printNumber(n[3] >> 32 & 0xffff)
	put('\n')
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
	if d.txi-d.done == nicTxFrames {
		d.done++ // the frame that was in this slot
		d.moved = counter()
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
	events := load16at(d.base + realtekCause)
	if !d.old {
		events &^= realtekFull // see receive
	}
	store16(d.base+realtekCause, events)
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
	if d.old {
		return received
	}
	if received {
		d.starved = 0
	}
	// After it ran out of descriptors, the controller only goes on once this
	// event is cleared, and it has to find descriptors then.
	if load16at(d.base+realtekCause)&realtekFull != 0 {
		store16(d.base+realtekCause, realtekFull)
		if !received {
			d.starved++
		}
	}
	if d.stuck() {
		d.restart()
	}
	return received
}

// Accesses to registers that are smaller than 32 bits. The compiler must not
// leave them out or combine them.
