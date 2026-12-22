//go:build baremetal && arm

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/usb"
)

// BCM2836 DesignWare USB 2.0 in host DMA mode. The BCM2837 QEMU test machine
// has the same registers. Channels 0-3 own separate, uncached DMA pages at
// 18 MiB, above the stack/page tables and below the property buffer.
const (
	dwc       = 0x3f980000
	hprt      = dwc + 0x440
	powerPort = 1 << 12
	hfnum     = dwc + 0x408
	hfir      = dwc + 0x404
	fsPHY     = 1 << 6
	dmaBase   = 0x01200000
	dmaSize   = 2048
	hcEnable  = 1 << 31
	hcDisable = 1 << 30
	hcDone    = 1
	hcHalted  = 2
	hcNAK     = 1 << 4
	hcACK     = 1 << 5
	hcNYET    = 1 << 6
	hcOverrun = 1 << 9
	hcError   = 1<<2 | 1<<3 | 1<<7 | 1<<8 | 1<<10

	missedSlot = -3 // interrupt split missed its scheduling window
)

type dwcHost struct {
	receiving, fullSpeed bool
	lastFailure          uint32
}

var dwcUSB dwcHost

func (*dwcHost) Delay(ms uint32) { delayUS(ms * 1000) }

func dwcReset() bool {
	if !waitBits(dwc+0x10, 1<<31, 1<<31, 100000) {
		return false
	}
	write(dwc+0x10, 1)
	if !waitBits(dwc+0x10, 1, 0, 100000) {
		return false
	}
	delayUS(10000)
	return true
}

func initIO() {
	// SET_POWER_STATE, USB host controller, wait for power. The emulated
	// firmware may ignore this tag, so check the controller ID too.
	power := [...]uint32{0, 0, 0x28001, 8, 8, 3, 3, 0}
	property(power[:])
	if read(dwc+0x40)>>16 != 0x4f54 {
		return
	}
	// The Pi 2's LAN9514 hub carries both Ethernet and the keyboard.
	// Its high-speed transaction translator failed every interrupt read
	// from the Bolt receiver on a Pi 2 v1.1. Start at full speed so the
	// receiver works at boot and after hotplug, without resetting live
	// Ethernet DMA. The ARM64 raspi3b test machine keeps its normal PHY.
	const full = unsafe.Sizeof(uintptr(0)) == 4
	scanDWC(full)
	if full && devices.Ethernet == nil {
		text("USB full speed found no Ethernet adapter. Retrying at high speed.\n")
		write(hprt, 0)
		delayUS(100000)
		scanDWC(false)
	}
	printUSBHost = printDWC
}

func scanDWC(full bool) {
	devices = usb.Bus{}
	dwcUSB = dwcHost{fullSpeed: full}
	write(dwc+0x08, 0)
	write(dwc+0x18, 0)
	config := read(dwc+0x0c) &^ (1<<20 | 1<<22 | fsPHY)
	if full {
		config |= fsPHY
	}
	write(dwc+0x0c, config)
	if !dwcReset() {
		return
	}
	write(dwc+0x0c, read(dwc+0x0c)&^(1<<3|1<<4|1<<8|1<<9|1<<17|1<<19))
	if !dwcReset() {
		return
	}
	write(dwc+0x08, 1<<5|1<<22) // internal DMA, wait for AXI writes
	write(dwc+0xe00, 0)
	host := read(dwc+0x400) &^ 7 // high-speed UTMI+, 60 MHz
	if full {
		host |= 1<<2 | 1 // FS/LS only, 48 MHz
	}
	write(dwc+0x400, host)
	if read(dwc+0x48)&(1<<19) != 0 && read(dwc+0x4c)>>16 >= 3072 {
		write(dwc+0x24, 1024)
		write(dwc+0x28, 1024<<16|1024)
		write(dwc+0x100, 1024<<16|2048)
	}
	write(dwc+0x10, 16<<6|1<<5) // flush all TX FIFOs, then RX
	if !waitBits(dwc+0x10, 1<<5, 0, 100000) {
		return
	}
	write(dwc+0x10, 1<<4)
	if !waitBits(dwc+0x10, 1<<4, 0, 100000) {
		return
	}
	write(hprt, powerPort)
	waitBits(hprt, 1, 1, 550000)
	delayUS(100000)
	devices.Scan(&dwcUSB, 1)
}

func (*dwcHost) Connected(byte) (bool, bool) {
	s := read(hprt)
	return s&1 != 0, s&2 != 0
}

func (h *dwcHost) Reset(byte) usb.Speed {
	write(hprt, powerPort|1<<8|2) // reset and clear connect status change
	delayUS(50000)
	write(hprt, powerPort)
	delayUS(20000)
	if !waitBits(hprt, 5, 5, 100000) {
		return usb.Disconnected
	}
	switch read(hprt) >> 17 & 3 {
	case 1:
		if h.fullSpeed {
			write(hfir, 48000) // one 1 ms frame on the full-speed PHY
		}
		return usb.Full
	case 2:
		return usb.Low
	}
	return usb.High
}

func printDWC() {
	text("DWC2    ")
	switch read(hprt) >> 17 & 3 {
	case 0:
		text("high speed")
	case 1:
		text("full speed")
	default:
		text("low speed")
	}
	if d := devices.Keyboard; d != nil {
		if hub, port := d.Translator(); hub != nil {
			text("  split hub ")
			number(uint32(hub.Address))
			text(" port ")
			number(uint32(port))
		}
		if devices.HID.Errors > 0 {
			text("  last error HCINT ")
			hexDigits(dwcUSB.lastFailure, 4)
		}
	}
	put('\n')
}

// Keyboard transfers finish synchronously. The device owns no DMA here.
func (*dwcHost) Release(*usb.Device) {}

func (h *dwcHost) Address(d *usb.Device) bool {
	address := d.Address
	d.Address = 0
	n := h.Control(d, usb.Request{Code: 5, Value: uint16(address)}, nil)
	d.Address = address
	delayUS(5000)
	return n == 0
}

func (*dwcHost) Configure(*usb.Device) bool { return true }

func channel(ch uintptr) uintptr { return dwc + 0x500 + ch*32 }

func dmaBuffer(ch uintptr) []byte {
	return (*[dmaSize]byte)(unsafe.Pointer(uintptr(dmaBase) + ch*4096))[:]
}

func startChannel(ch uintptr, d *usb.Device, ep byte, kind byte, packet uint16, pid uint32, split uint32, size int, packets uint32) {
	r := channel(ch)
	flags := uint32(d.Address)<<22 | 1<<20 | uint32(kind)<<18 | uint32(ep&15)<<11 | uint32(packet)
	if ep&0x80 != 0 {
		flags |= 1 << 15
	}
	if d.Speed == usb.Low {
		flags |= 1 << 17
	}
	if split != 0 && kind == usb.Interrupt {
		flags |= 3 << 20 // immediate retries for periodic splits
	}
	write(r+8, 0x3fff)
	write(r+4, split)
	write(r+16, pid<<29|packets<<19|uint32(size))
	write(r+20, 0xc0000000|dmaBase|uint32(ch)<<12)
	barrier()
	if kind == usb.Interrupt && read(hfnum)&1 == 0 {
		flags |= 1 << 29
	}
	write(r, flags|hcEnable)
}

// Control, keyboard and TX operations have a finite deadline. Bulk RX has
// its own channel because DMA can retry NAKs indefinitely without halting.
func haltStatus(ch uintptr) uint32 {
	r := channel(ch)
	if !waitBits(r+8, hcHalted, hcHalted, 50000) {
		write(r, read(r)|hcEnable|hcDisable)
		waitBits(r, hcEnable, 0, 5000)
		return hcError
	}
	barrier()
	return read(r + 8)
}

func endChannel(ch uintptr, status uint32, size int, data []byte, in bool) int {
	if status&hcError != 0 {
		return usb.Failed
	}
	if status&hcDone == 0 {
		if status&(hcNAK|hcNYET|hcOverrun) != 0 {
			return usb.Again
		}
		return usb.Failed
	}
	if !in {
		return len(data)
	}
	n := size - int(read(channel(ch)+16)&0x7ffff)
	if n < 0 || n > len(data) {
		return usb.Failed
	}
	copy(data, dmaBuffer(ch)[:n])
	return n
}

// One USB packet, possibly through a high-speed hub's transaction translator.
// Start in an early microframe and leave the translator two microframes
// before collecting its result. A NYET repeats only the complete split.
func packet(ch uintptr, d *usb.Device, ep, kind byte, mps uint16, pid uint32, data []byte) int {
	in := ep&0x80 != 0
	size := len(data)
	if in {
		size = int(mps)
	} else {
		copy(dmaBuffer(ch), data)
	}
	hub, port := d.Translator()
	if hub == nil {
		startChannel(ch, d, ep, kind, mps, pid, 0, size, 1)
		return endChannel(ch, haltStatus(ch), size, data, in)
	}
	split := uint32(1<<31|3<<14) | uint32(hub.Address)<<7 | uint32(port)
	timeout := usb.Failed
	if kind == usb.Interrupt {
		timeout = missedSlot
	}
	if !waitBits(hfnum, 7, 0, 2000) {
		return timeout
	}
	startChannel(ch, d, ep, kind, mps, pid, split, size, 1)
	status := haltStatus(ch)
	if status&hcError != 0 {
		return usb.Failed
	}
	if status&hcACK == 0 {
		return usb.Again
	}
	frame := read(hfnum)
	if !in {
		size = 0
	}
	for offset := uint32(2); offset <= 5; offset++ {
		start := read(timer)
		for (read(hfnum)-frame)&0x3fff < offset {
			if read(timer)-start > 1000 {
				return timeout
			}
		}
		if kind == usb.Interrupt && (read(hfnum)-frame)&0x3fff > 5 {
			return missedSlot
		}
		startChannel(ch, d, ep, kind, mps, pid, split|1<<16, size, 1)
		status = haltStatus(ch)
		if status&hcDone == 0 && status&(hcACK|hcNYET) != 0 {
			continue
		}
		return endChannel(ch, status, size, data, in)
	}
	return usb.Again
}

func controlPacket(d *usb.Device, ep byte, pid uint32, data []byte) int {
	start := read(timer)
	for {
		n := packet(0, d, ep, 0, d.Packet, pid, data)
		if n != usb.Again {
			return n
		}
		if read(timer)-start > 100000 {
			return usb.Failed
		}
		delayUS(250)
	}
}

func (*dwcHost) Control(d *usb.Device, req usb.Request, data []byte) int {
	var setup [8]byte
	req.Encode(setup[:], len(data))
	if controlPacket(d, 0, 3, setup[:]) != 8 {
		return usb.Failed
	}
	ep, pid, total := req.Type&0x80, uint32(2), 0
	for total < len(data) {
		chunk := data[total:min(total+int(d.Packet), len(data))]
		n := controlPacket(d, ep, pid, chunk)
		if n < 0 {
			return usb.Failed
		}
		total += n
		if n < len(chunk) {
			break
		}
		pid ^= 2
	}
	if controlPacket(d, ep^0x80, 2, nil) != 0 {
		return usb.Failed
	}
	return total
}

func (h *dwcHost) Transfer(d *usb.Device, ep *usb.Endpoint, data []byte) int {
	pid := uint32(0)
	if ep.Toggle {
		pid = 2
	}
	if ep.Type == usb.Interrupt {
		n := packet(1, d, ep.Address, ep.Type, ep.Packet, pid, data)
		// Reissue a late split once in a fresh frame, with the same PID.
		// A NAK or device error still goes straight back to the caller.
		if n == missedSlot {
			n = packet(1, d, ep.Address, ep.Type, ep.Packet, pid, data)
			if n == missedSlot {
				return usb.Failed
			}
		}
		if n >= 0 {
			ep.Toggle = !ep.Toggle
		} else if n == usb.Failed {
			h.lastFailure = read(channel(1) + 8)
		}
		return n
	}
	if len(data) > dmaSize || ep.Packet == 0 {
		return usb.Failed
	}
	if ep.Address&0x80 == 0 {
		// An Ethernet frame can span 24 full-speed packets. Give each
		// packet its own deadline and advance DATA0/DATA1 on each ACK.
		// A single deadline for the frame could halt a progressing OUT
		// transfer mid-frame and leave the adapter waiting for the rest.
		sent := 0
		for {
			chunk := data[sent:min(sent+int(ep.Packet), len(data))]
			n := packet(3, d, ep.Address, ep.Type, ep.Packet, pid, chunk)
			if n < 0 {
				return n
			}
			ep.Toggle = !ep.Toggle
			pid ^= 2
			sent += n
			if sent == len(data) { // includes an explicit zero-length packet
				return sent
			}
		}
	}
	const ch = 2
	if !h.receiving {
		count := uint32(1)
		for n := int(ep.Packet); n < len(data); n += int(ep.Packet) {
			count++
		}
		startChannel(ch, d, ep.Address, ep.Type, ep.Packet, pid, 0, len(data), count)
	}
	status := read(channel(ch) + 8)
	h.receiving = status&hcHalted == 0
	if h.receiving {
		return usb.Again
	}
	barrier()
	n := endChannel(ch, status, len(data), data, true)
	if n >= 0 {
		// A short IN transfer ending on a packet boundary includes a ZLP.
		remaining := n
		for {
			ep.Toggle = !ep.Toggle
			remaining -= int(ep.Packet)
			if remaining < 0 || remaining == 0 && n == len(data) {
				break
			}
		}
	}
	return n
}
