//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/usb"
)

func (x *xhci) input(add uint32) uintptr {
	base := x.mem + 0x3000
	clear((*[4096]byte)(unsafe.Pointer(base))[:])
	write(base+4, add)
	return base
}

func (x *xhci) output(slot byte) uintptr { return x.mem + 0x4000 + uintptr(slot-1)*2048 }

func (x *xhci) slotContext(p uintptr, d *usb.Device, entries uint32) {
	root := d
	var route uint32
	for root.Parent != nil {
		route = route<<4 | uint32(root.Port)
		root = root.Parent
	}
	flags := route&0xfffff | uint32(d.Speed)<<20 | entries<<27
	if d.Ports != 0 {
		flags |= 1 << 26
	}
	write(p, flags)
	write(p+4, uint32(root.Port)<<16|uint32(d.Ports)<<24)
	tt := uint32(d.Think) << 16
	if parent, port := d.Translator(); parent != nil {
		tt |= uint32(parent.Address) | uint32(port)<<8
	}
	write(p+8, tt)
}

// Enable a slot and let the xHC issue SET_ADDRESS. The USB layer uses the
// returned slot ID as its handle. The wire address is owned by the xHC.
func (x *xhci) Address(d *usb.Device) bool {
	d.Address = 0
	take(&x.commanding)
	ok := x.address(d)
	x.done()
	return ok
}

func (x *xhci) address(d *usb.Device) bool {
	if !x.command(9, 0, 0) || x.cmdSlot == 0 || x.cmdSlot > xSlots {
		return false
	}
	d.Address = byte(x.cmdSlot)
	base := x.mem + 0x20000 + uintptr(d.Address-1)*0x4000
	// A reconnected keyboard can reuse an old slot. Discard all old
	// TRBs and contexts before publishing its ring cycle bits again.
	clear((*[0x4000]byte)(unsafe.Pointer(base))[:])
	clear((*[2048]byte)(unsafe.Pointer(x.output(d.Address)))[:])
	s := &x.slots[d.Address]
	s.ctrl = xring{base: base, cycle: 1}
	s.in = xring{base: base + 0x1000, cycle: 1}
	s.out = xring{base: base + 0x2000, cycle: 1}
	s.packet = d.Packet
	x.pointer(x.mem+uintptr(d.Address)*8, x.output(d.Address))
	input := x.input(3)
	x.slotContext(input+x.ctx, d, 1)
	ctrl := input + 2*x.ctx
	write(ctrl+4, uint32(d.Packet)<<16|4<<3|3<<1)
	x.pointer(ctrl+8, s.ctrl.base|1)
	write(ctrl+16, 8)
	return x.command(11, uint32(d.Address)<<24, x.offset+input)
}

func (x *xhci) Release(d *usb.Device) {
	// Disable Slot cancels the outstanding interrupt transfer before
	// the controller can return this slot from the next Enable Slot.
	take(&x.commanding)
	if d.Address != 0 && x.command(10, uint32(d.Address)<<24, 0) {
		store64(x.mem+uintptr(d.Address)*8, 0)
		x.slots[d.Address] = xslot{}
	}
	x.done()
}

func endpointID(ep *usb.Endpoint) uint32 {
	return uint32(ep.Address&15)<<1 | uint32(ep.Address>>7)
}

func (x *xhci) Configure(d *usb.Device) bool {
	take(&x.commanding)
	ok := x.configure(d, nil)
	x.done()
	return ok
}

// Restart also has the numbers of the packets begin again, like the device does
// when it gets the request to clear an endpoint.
func (x *xhci) Restart(d *usb.Device, ep *usb.Endpoint) bool {
	take(&x.commanding)
	x.restart(d.Address, endpointID(ep))
	ok := x.configure(d, ep)
	x.done()
	return ok
}

// configure adds the endpoints of a device, or replaces one of them.
func (x *xhci) configure(d *usb.Device, again *usb.Endpoint) bool {
	input := x.input(1)
	add, highest := uint32(1), uint32(1)
	if d.Out.Packet != 0 {
		x.slots[d.Address].second = endpointID(&d.Out)
	}
	for i := 0; i < 2; i++ {
		ep := &d.In
		if i != 0 {
			ep = &d.Out
		}
		if ep.Packet == 0 {
			continue
		}
		id := endpointID(ep)
		highest = max(highest, id)
		if again != nil {
			if ep != again {
				continue
			}
			write(input, 1<<id) // drop it first
		}
		add |= 1 << id
		ctx := input + uintptr(id+1)*x.ctx
		kind := uint32(ep.Type)
		if id&1 != 0 {
			kind += 4
		}
		size, burst := uint32(ep.Packet), uint32(ep.Burst)
		avg := size
		if ep.Type == usb.Interrupt {
			interval := uint32(max(ep.Interval, 1))
			if d.Speed >= usb.High {
				interval = min(interval, 16) - 1
			} else {
				// USB 2 FS/LS specifies milliseconds, xHCI encodes
				// the base-2 logarithm of the number of microframes.
				n := uint32(3)
				for interval > 1 {
					n++
					interval >>= 1
				}
				interval = n
			}
			write(ctx, interval<<16)
			avg |= size << 16
		} else if x.careful && id&1 == 0 && d.Parent != nil {
			burst = 0
		}
		write(ctx+4, size<<16|burst<<8|kind<<3|3<<1)
		x.pointer(ctx+8, x.slots[d.Address].endpoint(id).base|1)
		write(ctx+16, avg)
	}
	write(input+4, add)
	x.slotContext(input+x.ctx, d, highest)
	return x.command(12, uint32(d.Address)<<24, x.offset+input)
}

func (x *xhci) Control(d *usb.Device, req usb.Request, data []byte) int {
	if x.offline || d.Address == 0 || len(data) > 1024 {
		return usb.Failed
	}
	s := &x.slots[d.Address]
	take(&s.asking)
	n := x.control(d, s, req, data)
	if n < 0 {
		// The endpoint has stopped after an error, or still waits.
		take(&x.commanding)
		x.restart(d.Address, 1)
		x.command(16, uint32(d.Address)<<24|1<<16, x.offset+s.ctrl.base|1)
		x.done()
	}
	lockUSB()
	s.asking = false
	unlockUSB()
	return max(n, usb.Failed)
}

// control gives back the lock.
func (x *xhci) control(d *usb.Device, s *xslot, req usb.Request, data []byte) int {
	if d.Packet != s.packet {
		// The first eight descriptor bytes revealed the actual full-speed
		// control packet size. Evaluate Context preserves the dequeue state.
		unlockUSB()
		take(&x.commanding)
		input := x.input(2)
		write(input+2*x.ctx+4, uint32(d.Packet)<<16)
		ok := x.command(13, uint32(d.Address)<<24, x.offset+input)
		x.done()
		if !ok {
			return usb.Failed
		}
		s.packet = d.Packet
		lockUSB()
	}
	in := req.Type&0x80 != 0 && len(data) > 0
	t := uint32(0)
	if len(data) > 0 {
		t = 2
		if in {
			t = 3
		}
	}
	var raw [8]byte
	req.Encode(raw[:], len(data))
	var setup uintptr
	for i, v := range raw {
		setup |= uintptr(v) << (8 * i)
	}
	r := &s.ctrl
	x.enqueue(r, setup, 8, 2<<10|1<<6|t<<16) // immediate setup
	buf := r.base + xEntries*16
	if len(data) > 0 {
		flags := uint32(3 << 10)
		if in {
			flags |= 1<<16 | 1<<2
		} else {
			copy((*[1024]byte)(unsafe.Pointer(buf))[:], data)
		}
		x.enqueue(r, x.offset+buf, uint32(len(data)), flags)
	}
	flags := uint32(4<<10 | xIOC)
	if !in {
		flags |= 1 << 16
	}
	x.enqueue(r, 0, 0, flags)
	x.ring(r, d.Address, 1)
	return x.finish(r, data, buf, in, 1000000)
}

func (x *xhci) Transfer(d *usb.Device, ep *usb.Endpoint, data []byte, wait bool) int {
	if x.offline || d.Address == 0 || len(data) > xSmall && (x.bulk == 0 || len(data) > xBulk) {
		return usb.Failed
	}
	id := endpointID(ep)
	s := &x.slots[d.Address]
	r := s.endpoint(id)
	in := id&1 != 0
	buf := s.ctrl.base + 0x3000
	if r == &s.out {
		buf += 0x800
	}
	if len(data) > xSmall {
		buf = x.bulk + uintptr(d.Address-1)*xBulk
	}
	if !r.active && !in && len(data) != 0 {
		copy((*[xBulk]byte)(unsafe.Pointer(buf))[:], data)
		if len(data) > xSmall {
			flushData(buf, uintptr(len(data)))
		}
	}
	timeout := uint32(0)
	if wait {
		timeout = 500000
	}
	lockUSB()
	if !r.active {
		flags := uint32(1<<10 | xIOC)
		if in {
			flags |= 1 << 2
		}
		x.enqueue(r, x.offset+buf, uint32(len(data)), flags)
		x.ring(r, d.Address, id)
	}
	return x.finish(r, data, buf, in, timeout)
}
