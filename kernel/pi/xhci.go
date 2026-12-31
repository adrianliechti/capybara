//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/usb"
)

// Polled xHCI, one 512 KiB arena per controller, which is uncached where
// devices do not see the caches. DMA pointers use the controller's view of
// memory, and the CPU's addresses are offset from that.
//
// 00000  DCBAA, ERST, scratchpad pointers and control transfer buffer
// 01000  command ring        02000  event ring     03000  input context
// 04000  output contexts     20000  per-slot rings/data
// 60000  scratchpads, to the end or as many as there is room for
//
// Larger requests go through other memory, with 64 KiB for each slot. It is
// cached where flushData does something, since the CPU copies all of it.
//
// Several CPUs use a controller. Its state belongs to the one with lockUSB, and
// nobody keeps that while it waits. The rings of commands and of control
// transfers have one user from the start of a request to its end, see take.
const (
	xSlots   = 16
	xStride  = 0x80000
	xEvents  = 256
	xEntries = 64
	xIOC     = 1 << 5
	xBulk    = 64 << 10 // the most in one request
	xSmall   = 2048     // the most without the other memory

	xStalled = 6 // completion codes
	xShort   = 13
)

var controllers [xControllers]xhci

type xhci struct {
	op, door, irq      uintptr
	mem, offset, ctx   uintptr
	cmd                xring
	cmdResult, cmdSlot uint32
	event, eventCycle  uint32
	slots              [xSlots + 1]xslot
	commanding         bool // see take
	offline            bool

	// Set before init.
	bulk    uintptr // memory for larger requests, or zero
	pads    uint32  // scratchpads that have room, or zero for 32
	careful bool    // the VL805 garbles bursts to a drive behind a hub
}

type xslot struct {
	ctrl, in, out xring  // out can also be for a second input, see usb.Device
	second        uint32 // number of that endpoint
	packet        uint16
	asking        bool // see take
}

type xring struct {
	base             uintptr
	next, cycle      uint32
	active           bool
	result, residual uint32
}

func (*xhci) Delay(ms uint32) { delayUS(ms * 1000) }

// take waits for something that one CPU uses at a time. It returns with the
// lock.
func take(used *bool) {
	lockUSB()
	for *used {
		breatheUSB()
	}
	*used = true
}

func store64(ptr, v uintptr) {
	write(ptr, uint32(v))
	write(ptr+4, uint32(v>>32))
}

func (x *xhci) pointer(ptr, physical uintptr) {
	store64(ptr, x.offset+physical)
}

func (x *xhci) init(base, mem, offset uintptr) bool {
	cap := read(base)
	if cap>>16 < 0x100 || cap>>24 > 1 || cap&255 < 0x20 {
		return false
	}
	x.mem, x.offset = mem, offset
	x.pads = max(x.pads, 32)
	x.op = base + uintptr(cap&255)
	x.door = base + uintptr(read(base+0x14)&^3)
	x.irq = base + uintptr(read(base+0x18)&^31) + 0x20
	hcs1, hcs2, hcc := read(base+4), read(base+8), read(base+16)
	slots, ports := min(hcs1&255, uint32(xSlots)), min(hcs1>>24, usb.MaxPorts)
	scratch := hcs2>>27 | (hcs2>>16)&0x3e0
	if slots == 0 || ports == 0 || scratch > min(x.pads, 448) || (offset+mem)>>32 != 0 && hcc&1 == 0 {
		return false
	}
	x.ctx = 32
	if hcc&4 != 0 {
		x.ctx = 64
	}
	// Quiesce firmware-owned rings before publishing any of our pointers.
	write(x.op, 0)
	if !waitBits(x.op+4, 1, 1, 100000) {
		return false
	}
	write(x.op, 2)
	x.Delay(1) // Intel's need a moment before the next access
	if !waitBits(x.op, 2, 0, 1000000) || !waitBits(x.op+4, 1<<11, 0, 1000000) || read(x.op+8)&1 == 0 {
		return false
	}
	clear(unsafe.Slice((*byte)(unsafe.Pointer(mem)), 0x60000+uintptr(x.pads)*4096))
	if scratch != 0 {
		x.pointer(mem, mem+0x200)
		for i := uintptr(0); i < uintptr(scratch); i++ {
			x.pointer(mem+0x200+i*8, mem+0x60000+i*4096)
		}
	}
	x.cmd = xring{base: mem + 0x1000, cycle: 1}
	x.eventCycle = 1
	x.pointer(mem+0x100, mem+0x2000)
	write(mem+0x108, xEvents)
	barrier()
	write(x.op+0x38, slots)
	x.pointer(x.op+0x30, mem)
	x.pointer(x.op+0x18, x.cmd.base|1)
	write(x.irq+8, 1)
	x.pointer(x.irq+0x18, mem+0x2000)
	// RP1's DWC3 can read the event ring table as soon as the low half is
	// written, other controllers once the high half is. Serve both.
	table := offset + mem + 0x100
	write(x.irq+0x14, uint32(table>>32))
	store64(x.irq+0x10, table)
	barrier()
	write(x.op, 1) // run, interrupts remain masked
	if !waitBits(x.op+4, 1, 0, 100000) {
		return false
	}
	for i := uint32(0); i < ports; i++ {
		p := x.op + 0x400 + uintptr(i)*16
		if read(p)&(1<<9) == 0 {
			write(p, 1<<9)
		}
	}
	x.Delay(120)
	devices.Scan(x, byte(ports))
	return !x.offline
}

func (x *xhci) Connected(port byte) (bool, bool) {
	if x.offline {
		return false, false
	}
	p := x.op + 0x400 + uintptr(port-1)*16
	s := read(p)
	if link := s >> 5 & 15; s>>10&15 >= 4 && (link == usb.LinkInactive || link == usb.LinkCompliance) {
		write(p, 1<<31|1<<9) // a warm reset
		return false, false
	}
	return s&1 != 0, s&(1<<17) != 0
}

func (x *xhci) Reset(port byte) usb.Speed {
	p := x.op + 0x400 + uintptr(port-1)*16
	write(p, 1<<9|1<<4) // power and reset
	if !waitBits(p, 0x13, 3, 250000) {
		return usb.Disconnected
	}
	x.Delay(20)
	status := read(p)
	write(p, 1<<9|status&0xfe0000) // acknowledge port changes
	return min(usb.Speed(status>>10&15), usb.Super)
}

// Publish the cycle bit last. One outstanding TD per endpoint means that
// a ring always has space for the complete request plus its Link TRB.
func (x *xhci) enqueue(r *xring, param uintptr, size, flags uint32) {
	ptr := r.base + uintptr(r.next)*16
	store64(ptr, param)
	write(ptr+8, size)
	barrier()
	write(ptr+12, flags|r.cycle)
	r.next++
	if r.next == xEntries-1 {
		x.pointer(ptr+16, r.base)
		barrier()
		write(ptr+28, 6<<10|2|r.cycle)
		r.next = 0
		r.cycle ^= 1
	}
}

func (s *xslot) endpoint(id uint32) *xring {
	if id == 1 {
		return &s.ctrl
	}
	if id == s.second {
		return &s.out
	}
	return &s.in
}

// Consume all ready events, including asynchronous bulk and keyboard input
// that may have completed while a command was running on another slot.
func (x *xhci) poll() {
	for i := 0; i < xEvents; i++ {
		ptr := x.mem + 0x2000 + uintptr(x.event)*16
		flags := read(ptr + 12)
		if flags&1 != x.eventCycle {
			return
		}
		barrier()
		status := read(ptr + 8)
		code, slot := status>>24, flags>>24
		switch (flags >> 10) & 63 {
		case 32: // transfer event
			id := flags >> 16 & 31
			if slot > 0 && slot <= xSlots && id != 0 {
				r := x.slots[slot].endpoint(id)
				if r.active {
					// A short control data stage precedes the final status event.
					if code == xShort {
						r.residual = status & 0xffffff
					}
					if code != xShort || id != 1 {
						r.result = code
					}
				}
			}
		case 33: // command completion
			x.cmdResult, x.cmdSlot = code, slot
		case 37: // host controller event
			x.offline = true
		}
		x.event++
		if x.event == xEvents {
			x.event = 0
			x.eventCycle ^= 1
		}
		x.pointer(x.irq+0x18, x.mem+0x2000+uintptr(x.event)*16|8)
	}
}

// command takes the number of a slot in the last byte of a word, and that of an
// endpoint in the byte before. The caller has taken the ring.
func (x *xhci) command(kind, target uint32, param uintptr) bool {
	if x.offline {
		return false
	}
	x.cmdResult = 0
	x.enqueue(&x.cmd, param, 0, kind<<10|target)
	barrier()
	write(x.door, 0)
	start := read(timer)
	for x.poll(); x.cmdResult == 0; x.poll() {
		// Linux waits as long, before it gives up the controller too.
		if x.offline || read(timer)-start >= 5000000 {
			x.offline = true
			return false
		}
		breatheUSB()
	}
	return x.cmdResult == 1
}

// done ends the use of the command ring, and gives back the lock.
func (x *xhci) done() {
	x.commanding = false
	unlockUSB()
}

func (x *xhci) ring(r *xring, slot byte, id uint32) {
	r.active, r.result, r.residual = true, 0, 0
	barrier()
	write(x.door+uintptr(slot)*4, id)
}

// finish waits for a request, or only looks at it, and gives back the lock.
func (x *xhci) finish(r *xring, data []byte, buf uintptr, in bool, timeout uint32) int {
	start := read(timer)
	for x.poll(); r.result == 0; x.poll() {
		if x.offline || timeout == 0 || read(timer)-start >= timeout {
			unlockUSB()
			if x.offline {
				return usb.Failed
			}
			return usb.Again
		}
		breatheUSB()
	}
	r.active = false
	result, residual := r.result, r.residual
	unlockUSB()
	switch {
	case result == xStalled:
		return usb.Stalled
	case result != 1 && result != xShort || residual > uint32(len(data)):
		return usb.Failed
	}
	n := len(data) - int(residual)
	if in && n != 0 {
		barrier()
		if len(data) > xSmall {
			flushData(buf, uintptr(n))
		}
		copy(data, (*[xBulk]byte)(unsafe.Pointer(buf))[:n])
	}
	return n
}

// restart has the controller let go of a ring, whether it waits for the device
// or has stopped after an error, and empties it.
func (x *xhci) restart(slot byte, id uint32) {
	r := x.slots[slot].endpoint(id)
	r.active = false
	target := uint32(slot)<<24 | id<<16
	if !x.command(15, target, 0) {
		x.command(14, target, 0)
	}
	clear((*[xEntries * 16]byte)(unsafe.Pointer(r.base))[:])
	*r = xring{base: r.base, cycle: 1}
}
