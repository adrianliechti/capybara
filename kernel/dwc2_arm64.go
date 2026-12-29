//go:build baremetal && piusbc

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/usb"
)

// startTypeC looks for a device at the USB-C port.
func startTypeC() bool {
	if !typeC.start() {
		return false
	}
	devices.Scan(&typeC, 1)
	return true
}

// describeTypeC helps to find out why a device at the USB-C port is missing.
func describeTypeC() {
	if !onPi() || typeC.base == 0 {
		return
	}
	printText("USB-C  /  ")
	if typeC.channels == 0 {
		printText("no controller, ")
		printHex4(uint16(typeC.reg(gsnpsid) >> 16))
		printHex4(uint16(typeC.reg(gsnpsid)))
	} else {
		printText("port ")
		printHex4(uint16(typeC.reg(hprt) >> 16))
		printHex4(uint16(typeC.reg(hprt)))
	}
	put('\n')
}

// The DWC2 is the USB controller in the chip of a Raspberry Pi 4 and 5, behind
// the USB-C port. Cases such as the PocketTerm35 have their keyboard there. It
// is a host with one port here, that takes no power from the board.
//
// Each endpoint has one of the controller's channels, and all control transfers
// share the first. The controller moves data by itself, repeats bulk and control
// transactions that a device is not ready for, and stops an interrupt channel
// at each such answer. There are no split transactions, so a slow device has to
// be connected directly and not through a fast hub.
//
// The names of registers are those of FreeBSD's dwc_otgreg.h.
const (
	dwcMemory   = 0x01600000 // uncached, 64 KiB for each channel
	dwcChannels = 8
	dwcBuffer   = 64 << 10

	gotgctl  = 0x000
	gahbcfg  = 0x008
	gusbcfg  = 0x00c
	grstctl  = 0x010
	gintsts  = 0x014
	grxfsiz  = 0x024
	gnptxfs  = 0x028
	gsnpsid  = 0x040
	ghwcfg2  = 0x048
	ghwcfg3  = 0x04c
	ghwcfg4  = 0x050
	gdfifo   = 0x05c
	hptxfsiz = 0x100
	hcfg     = 0x400
	hfir     = 0x404
	hfnum    = 0x408
	hprt     = 0x440
	pcgcctl  = 0xe00

	// Of a channel.
	hcchar  = 0x500
	hcsplt  = 0x504
	hcint   = 0x508
	hcintm  = 0x50c
	hctsiz  = 0x510
	hcdma   = 0x514
	hcSpace = 0x20

	dwcConnected = 1 << 0
	dwcChanged   = 1 << 1
	dwcEnabled   = 1 << 2 // a one disables it
	dwcReset     = 1 << 8
	dwcPower     = 1 << 12
	dwcEvents    = dwcChanged | dwcEnabled | 1<<3 | 1<<5 // that a one clears

	chanEnable  = 1 << 31
	chanDisable = 1 << 30

	chanComplete = 1 << 0
	chanHalted   = 1 << 1
	chanFatal    = 1<<2 | 1<<8 // a bad address, or a device that does not stop
	chanStall    = 1 << 3
	chanNak      = 1 << 4
	chanLate     = 1<<9 | 1<<10 // a missed frame, or data that came already

	pidData1 = 2
	pidSetup = 3

	dwcPackets = 511 // the most at once
)

type dwcChannel struct {
	active   bool
	tries    byte
	odd      bool // the next packet is a DATA1
	packets  uint32
	at, size int // what is done, and what the channel does now
}

type dwc2 struct {
	base     uintptr
	bus      uint32 // where it sees memory
	clock    uint32 // MHz of the PHY
	channels int
	asking   bool // see take
	used     [dwcChannels]bool
	channel  [dwcChannels]dwcChannel
}

var typeC dwc2

func (h *dwc2) reg(at uintptr) uint32       { return load32(h.base + at) }
func (h *dwc2) set(at uintptr, v uint32)    { store32(h.base+at, v) }
func (h *dwc2) port(clear, set uint32)      { h.set(hprt, h.reg(hprt)&^(dwcEvents|clear)|set) }
func (h *dwc2) buffer(n int) uintptr        { return directMap + dwcMemory + uintptr(n)*dwcBuffer }
func (*dwc2) Delay(ms uint32)               { delayUS(ms * 1000) }
func (h *dwc2) of(n int, r uintptr) uintptr { return r + uintptr(n)*hcSpace }

// start returns false if there is no such controller.
func (h *dwc2) start() bool {
	h.base = directMap + 0x1000480000
	if board == pi4 {
		h.base, h.bus = directMap+0xfe980000, 0xc0000000
	}
	power := [2]uint32{3, 3} // USB: on, and wait for it
	property(0x28001, power[:])
	if h.reg(gsnpsid)>>16 != 0x4f54 || h.reg(ghwcfg2)>>3&3 != 2 {
		return false // another one, or without DMA of its own
	}
	h.set(gahbcfg, 0)
	if !h.reset() {
		return false
	}
	// The PHY in the chip has UTMI+, with 8 bits unless there is no choice.
	config := h.reg(gusbcfg)&^(1<<30|1<<9|1<<8|1<<6|1<<4|1<<3) | 1<<29 | 7 // the longest wait for an answer
	h.clock = 60
	if h.reg(ghwcfg4)>>14&3 == 1 {
		config |= 1 << 3
		h.clock = 30
	}
	h.set(gusbcfg, config)
	h.set(gotgctl, h.reg(gotgctl)|1<<3|1<<2) // there is power, whatever the pin says
	if !h.reset() || !waitBits(h.base+gintsts, 1, 1, 200000) {
		return false // it does not become a host
	}
	h.set(pcgcctl, 0)
	h.set(hcfg, h.reg(hcfg)&^7)
	part := min(h.reg(ghwcfg3)>>16/4, 1024) // words
	h.set(grxfsiz, part)
	h.set(gnptxfs, part<<16|part)
	h.set(hptxfsiz, part<<16|2*part)
	if h.reg(ghwcfg4)>>25&1 != 0 && h.reg(gsnpsid)&0xffff >= 0x291a {
		h.set(gdfifo, h.reg(gdfifo)&0xffff|3*part<<16)
	}
	h.set(grstctl, 16<<6|1<<5)
	if !waitBits(h.base+grstctl, 1<<5, 0, 10000) {
		return false
	}
	h.set(grstctl, 1<<4)
	if !waitBits(h.base+grstctl, 1<<4, 0, 10000) {
		return false
	}
	h.channels = min(int(h.reg(ghwcfg2)>>14&15)+1, dwcChannels)
	for n := range h.channels {
		h.set(h.of(n, hcintm), 0)
		if !h.halt(n) {
			return false
		}
	}
	h.set(gahbcfg, 1<<5|1<<4) // DMA, which waits for its writes
	h.port(0, dwcPower)
	for range 20 {
		h.Delay(10)
		if h.reg(hprt)&dwcConnected != 0 {
			h.Delay(100) // until the contacts are quiet
			break
		}
	}
	return true
}

func (h *dwc2) reset() bool {
	if !waitBits(h.base+grstctl, 1<<31, 1<<31, 100000) {
		return false
	}
	h.set(grstctl, 1)
	// Newer ones say that they are done in another bit, and clear neither.
	for start := read(timer); ; serve() {
		v := h.reg(grstctl)
		if v>>29&1 != 0 {
			h.set(grstctl, v&^1)
			break
		}
		if v&1 == 0 {
			break
		}
		if read(timer)-start > 100000 {
			return false
		}
	}
	delayUS(100)
	return waitBits(h.base+grstctl, 1<<31, 1<<31, 100000)
}

func (h *dwc2) Connected(byte) (present, changed bool) {
	v := h.reg(hprt)
	return v&dwcConnected != 0, v&dwcChanged != 0 || v&dwcEnabled == 0
}

func (h *dwc2) Reset(byte) usb.Speed {
	h.port(0, dwcChanged)
	h.port(0, dwcReset)
	h.Delay(60)
	h.port(dwcReset, 0)
	if !waitBits(h.base+hprt, dwcEnabled, dwcEnabled, 100000) {
		return usb.Disconnected
	}
	speed, frame := usb.High, uint32(125)
	if v := h.reg(hprt) >> 17 & 3; v != 0 {
		speed, frame = usb.Full, 1000
		if v == 2 {
			speed = usb.Low
		}
	}
	h.set(hfir, h.reg(hfir)&^0xffff|(frame*h.clock-1))
	h.Delay(20)
	return speed
}

// Only the bus on CPU 0 assigns and releases channels. The device holds
// them until its last user lets go. Never wait for DMA under the USB lock.
func (h *dwc2) Release(d *usb.Device) {
	for _, ep := range [2]*usb.Endpoint{&d.In, &d.Out} {
		if n := int(ep.Channel); n != 0 {
			h.used[n] = !h.halt(n) // never reuse a buffer with DMA still active
			ep.Channel = 0
		}
	}
}

func (h *dwc2) Address(d *usb.Device) bool {
	if hub, _ := d.Translator(); hub != nil {
		return false
	}
	if h.request(d, 0, usb.Request{Code: 5, Value: uint16(d.Address)}, nil) != 0 {
		return false
	}
	h.Delay(10)
	return true
}

func (h *dwc2) Configure(d *usb.Device) bool {
	for _, ep := range [2]*usb.Endpoint{&d.In, &d.Out} {
		if ep.Packet == 0 {
			continue
		}
		n := 1
		for n < h.channels && h.used[n] {
			n++
		}
		if n >= h.channels {
			h.Release(d)
			return false
		}
		h.channel[n], h.used[n], ep.Channel = dwcChannel{}, true, byte(n)
	}
	return true
}

func (h *dwc2) Restart(_ *usb.Device, ep *usb.Endpoint) bool {
	n := int(ep.Channel)
	if n == 0 || !h.halt(n) {
		return false
	}
	h.channel[n] = dwcChannel{}
	return true
}

func (h *dwc2) halt(n int) bool {
	v := h.reg(h.of(n, hcchar))
	if v&chanEnable == 0 {
		return true
	}
	h.set(h.of(n, hcchar), v|chanEnable|chanDisable)
	return waitBits(h.base+h.of(n, hcchar), chanEnable, 0, 10000)
}

// begin has a channel move up to size bytes from an offset in its buffer, and
// returns the number of packets.
func (h *dwc2) begin(n int, d *usb.Device, address, endpoint, kind byte, packet uint16, pid uint32, at, size int) uint32 {
	packets := uint32(max((size+int(packet)-1)/int(packet), 1))
	in := endpoint&0x80 != 0
	if in && size != 0 {
		size = int(packets) * int(packet)
	}
	v := uint32(packet) | uint32(endpoint&15)<<11 | uint32(kind)<<18 | 1<<20 | uint32(address)<<22
	if in {
		v |= 1 << 15
	}
	if d.Speed == usb.Low {
		v |= 1 << 17
	}
	if kind == usb.Interrupt && h.reg(hfnum)&1 == 0 {
		v |= 1 << 29 // in the next frame, which is an odd one
	}
	h.set(h.of(n, hcsplt), 0)
	h.set(h.of(n, hcint), 0x3fff)
	h.set(h.of(n, hctsiz), pid<<29|packets<<19|uint32(size))
	h.set(h.of(n, hcdma), h.bus|uint32(dwcMemory+n*dwcBuffer+at))
	barrier()
	h.set(h.of(n, hcchar), v|chanEnable)
	return packets
}

// ended returns why a channel has stopped, or zero while it has not.
func (h *dwc2) ended(n int) uint32 {
	if v := h.reg(h.of(n, hcint)); v&chanHalted != 0 {
		barrier()
		return v
	}
	return 0
}

func (h *dwc2) Control(d *usb.Device, r usb.Request, data []byte) int {
	return h.request(d, d.Address, r, data)
}

func (h *dwc2) request(d *usb.Device, address byte, r usb.Request, data []byte) int {
	if len(data) > 1024 {
		return usb.Failed
	}
	take(&h.asking)
	unlockUSB()
	n := h.stages(d, address, r, data)
	lockUSB()
	h.asking = false
	unlockUSB()
	return n
}

func (h *dwc2) stages(d *usb.Device, address byte, r usb.Request, data []byte) int {
	if !h.halt(0) {
		return usb.Failed
	}
	buffer := (*[1024]byte)(unsafe.Pointer(h.buffer(0)))
	r.Encode(buffer[:8], len(data))
	if n := h.stage(d, address, 0, pidSetup, 8); n < 0 {
		return n
	}
	in, status, n := byte(0), byte(0x80), 0
	if r.Type&0x80 != 0 && len(data) != 0 {
		in, status = 0x80, 0
	}
	if len(data) != 0 {
		if in == 0 {
			copy(buffer[:], data)
		}
		if n = h.stage(d, address, in, pidData1, len(data)); n < 0 {
			return n
		}
		if in != 0 {
			n = copy(data, buffer[:n])
		}
	}
	if s := h.stage(d, address, status, pidData1, 0); s < 0 {
		return s
	}
	return n
}

// stage is one of the up to three parts of a control transfer.
func (h *dwc2) stage(d *usb.Device, address, direction byte, pid uint32, size int) int {
	start, at := read(timer), 0
	for try := 0; try < 3; {
		packets := h.begin(0, d, address, direction, 0, d.Packet, pid, at, size-at)
		why := h.ended(0)
		for ; why == 0; why = h.ended(0) {
			if read(timer)-start > 1000000 {
				h.halt(0)
				return usb.Failed
			}
			serve()
		}
		left := h.reg(h.of(0, hctsiz))
		switch {
		case why&chanComplete != 0:
			if direction == 0 {
				return size
			}
			return min(at+int(packets)*int(d.Packet)-int(left&0x7ffff), size)
		case why&chanStall != 0:
			return usb.Stalled
		case why&chanFatal != 0:
			return usb.Failed
		}
		if done := packets - left>>19&0x3ff; done != 0 && size != 0 {
			at += int(done) * int(d.Packet)
			if done&1 != 0 {
				pid ^= pidData1
			}
			try = 0
		}
		if why&chanNak == 0 {
			try++
		} else if read(timer)-start > 1000000 {
			break
		} else {
			delayUS(100)
		}
	}
	return usb.Failed
}

func (h *dwc2) Transfer(d *usb.Device, ep *usb.Endpoint, data []byte, wait bool) int {
	n, packet := int(ep.Channel), int(ep.Packet)
	in := ep.Address&0x80 != 0
	if n == 0 || packet == 0 || len(data) > dwcBuffer || in && (len(data)+packet-1)/packet > dwcBuffer/packet {
		return usb.Failed
	}
	c := &h.channel[n]
	buffer := (*[dwcBuffer]byte)(unsafe.Pointer(h.buffer(n)))
	if !c.active {
		c.active, c.tries, c.at = true, 0, 0
		if !in {
			copy(buffer[:], data)
		}
		h.next(n, d, ep, len(data))
	}
	for start := read(timer); ; serve() {
		if why := h.ended(n); why != 0 {
			left := h.reg(h.of(n, hctsiz))
			done := int(c.packets - left>>19&0x3ff)
			c.odd = c.odd != (done&1 != 0)
			switch {
			case why&chanComplete != 0:
				got := c.size
				if in {
					got = int(c.packets)*packet - int(left&0x7ffff)
				}
				c.at += got
				if c.at >= len(data) || in && got < c.size {
					c.active = false
					got = min(c.at, len(data))
					if in {
						copy(data, buffer[:got])
					}
					return got
				}
				c.tries = 0
			case why&chanStall != 0:
				c.active = false
				return usb.Stalled
			case why&chanFatal != 0 || c.tries == 3:
				c.active = false
				return usb.Failed
			default:
				c.at += done * packet
				c.tries++
				if done != 0 || why&(chanNak|chanLate) != 0 {
					c.tries = 0
				}
			}
			h.next(n, d, ep, len(data))
		}
		if !wait || read(timer)-start >= 500000 {
			return usb.Again
		}
	}
}

// next moves on with a request, or repeats what the device did not take.
func (h *dwc2) next(n int, d *usb.Device, ep *usb.Endpoint, size int) {
	c := &h.channel[n]
	pid := uint32(0)
	if c.odd {
		pid = pidData1
	}
	c.size = min(size-c.at, dwcPackets*int(ep.Packet))
	c.packets = h.begin(n, d, d.Address, ep.Address, ep.Type, ep.Packet, pid, c.at, c.size)
}
