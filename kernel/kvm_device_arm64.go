//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

const (
	vgicV3      = 7
	vgicITS     = 8
	vgicUnset   = ^uint64(0)
	noDevice    = ^uint64(18)
	noAttribute = ^uint64(5) // ENXIO
)

type kvmIOEvent struct {
	file       *description
	addr, data uint64
	size       uint32
	match      bool
}

type kvmIRQEvent struct {
	file  *description
	intid int
}

type kvmDevices struct {
	gic vgic
	io  [128]kvmIOEvent
	irq [64]kvmIRQEvent
}

func kvmDeviceExtension(cap uint64) uint64 {
	switch cap {
	case 0, 32, 89, 174: // IRQCHIP, IRQFD, DEVICE_CTRL, ARM_IRQ_LINE_LAYOUT_2
		return 1
	case 36, 100, 122: // IOEVENTFD, IOEVENTFD_NO_LENGTH, IOEVENTFD_ANY_LENGTH
		return 1
	case 77, 131: // SIGNAL_MSI, MSI_DEVID
		return 1
	case 144: // ARM_USER_IRQ
		return 1
	}
	return 0
}

func (k *kvmVM) closeEvents() {
	for _, e := range k.devices.io {
		if e.file != nil {
			k.owner.dropFile(e.file)
		}
	}
	for _, e := range k.devices.irq {
		if e.file != nil {
			k.owner.dropFile(e.file)
		}
	}
}

func (p *process) deviceIoctl(k *kvmVM, op uint32, arg uint64) uint64 {
	g := &k.devices.gic
	switch op {
	case kvmPreferredTarget:
		b := p.words(arg, 4, vm.Write)
		if b == nil {
			return badAddress
		}
		clear(b)
		b[0] = kvmGenericV8
		return 0
	case kvmCreateDevice:
		buf := p.user(arg, 12, vm.Write)
		if buf == nil {
			return badAddress
		}
		b := (*[3]uint32)(unsafe.Pointer(&buf[0]))
		kind, flags := int(b[0]), b[2]
		if kind != vgicV3 && kind != vgicITS {
			return noDevice
		}
		if flags == 1 { // KVM_CREATE_DEVICE_TEST
			return 0
		}
		if flags != 0 || kind == vgicITS && !g.created {
			return invalid
		}
		if kind == vgicV3 && g.created || kind == vgicITS && g.its.created {
			return exists
		}
		fd := p.kvmFD(k, kvmDeviceFile, kind)
		if int64(fd) < 0 {
			return fd
		}
		if kind == vgicV3 {
			g.created, g.count = true, 64
			g.dist, g.redist, g.its.base = vgicUnset, vgicUnset, vgicUnset
		} else {
			g.its.created = true
		}
		b[1] = uint32(fd)
		return 0
	case kvmSignalMSI:
		b := p.words(arg, 4, vm.Read)
		if b == nil {
			return badAddress
		}
		addr, pair, dev := b[0], b[1], uint64(uint32(b[2]))
		if !g.its.initialized || g.its.base == vgicUnset || addr != g.its.base+0x10040 || pair>>32 != 1 {
			return invalid
		}
		if g.its.enabled && k.itsCommand(3|dev<<32, uint64(uint32(pair)), 0, 0) {
			return 1
		}
		return 0
	case kvmIRQLine:
		b := p.words(arg, 1, vm.Read)
		if b == nil {
			return badAddress
		}
		irq := b[0]
		id, number, kind := int(irq>>16&255), int(irq&65535), int(irq>>24&15)
		if irq>>28&15 != 0 || id >= maxCPUs || irq>>32 > 1 {
			return invalid
		}
		high := irq>>32 != 0
		switch kind {
		case 0: // userspace interrupt controller
			if g.created || number > 1 || !k.cpu[id].ready {
				return invalid
			}
			line := uint64(2) >> number
			k.cpu[id].lines &^= line
			if high {
				k.cpu[id].lines |= line
				k.wake(id)
			}
		case 1: // SPI
			if !g.initialized || number < 32 || number >= min(g.count, firstSpecialIRQ) {
				return invalid
			}
			k.setIRQ(0, number, high)
		case 2: // PPI
			if !g.initialized || number < 16 || number >= 32 || !k.cpu[id].ready {
				return invalid
			}
			k.setIRQ(id, number, high)
		default:
			return invalid
		}
		return 0
	case kvmIOEventFD:
		b := p.words(arg, 8, vm.Read)
		if b == nil {
			return badAddress
		}
		data, addr, pair, flags := b[0], b[1], b[2], uint32(b[3])
		size, f := uint32(pair), p.file(pair>>32)
		if f == nil {
			return badFD
		}
		if f.kind != eventFile || flags&^5 != 0 || addr >= k.limit || uint64(size) > k.limit-addr ||
			size > 8 || size&(size-1) != 0 || size == 0 && flags&1 != 0 {
			return invalid
		}
		match, remove := flags&1 != 0, flags&4 != 0
		var free *kvmIOEvent
		for i := range k.devices.io {
			e := &k.devices.io[i]
			if e.file == nil {
				free = e
				continue
			}
			if e.addr != addr {
				continue
			}
			if remove {
				if e.file == f && size == e.size && match == e.match && (!match || e.data == data) {
					p.dropFile(f)
					*e = kvmIOEvent{}
					return 0
				}
			} else if size == 0 || e.size == 0 || size == e.size && (!match || !e.match || data == e.data) {
				return exists
			}
		}
		if remove {
			return noEntry
		}
		if free == nil {
			return noSpace
		}
		f.refs++
		*free = kvmIOEvent{file: f, addr: addr, data: data, size: size, match: match}
		return 0
	case kvmIRQFD:
		b := p.words(arg, 4, vm.Read)
		if b == nil {
			return badAddress
		}
		pair, flags := b[0], uint32(b[1])
		f, number := p.file(uint64(uint32(pair))), int(pair>>32)+32
		if f == nil {
			return badFD
		}
		if !g.initialized || number >= min(g.count, firstSpecialIRQ) || f.kind != eventFile || flags > 1 {
			return invalid
		}
		var free *kvmIRQEvent
		for i := range k.devices.irq {
			e := &k.devices.irq[i]
			if e.file == nil {
				free = e
				continue
			}
			if e.file == f {
				if flags == 0 {
					return busy
				}
				if e.intid == number {
					p.dropFile(f)
					*e = kvmIRQEvent{}
					return 0
				}
			}
		}
		if flags == 1 {
			return 0
		}
		if free == nil {
			return noSpace
		}
		f.refs++
		*free = kvmIRQEvent{file: f, intid: number}
		if f.pos != 0 {
			p.hyp.irqEvent(f)
			f.pos = 0
		}
		return 0
	}
	return kvmNotTTY
}

func (h *hypervisor) irqEvent(f *description) bool {
	triggered := false
	for _, k := range h.machines {
		if k == nil {
			continue
		}
		for i := range k.devices.irq {
			e := &k.devices.irq[i]
			if e.file == f {
				k.pendIRQ(0, e.intid)
				triggered = true
			}
		}
	}
	return triggered
}

// Addresses can be set before or after CTRL_INIT. Check again when the
// final vCPU count fixes the size of the redistributor region.
func (g *vgic) validLayout(limit uint64) bool {
	bases := [...]uint64{g.dist, g.redist, g.its.base}
	sizes := [...]uint64{0x10000, uint64(max(1, g.cpus)) * 0x20000, 0x20000}
	for i, base := range bases {
		if base == vgicUnset {
			continue
		}
		if base >= limit || sizes[i] > limit-base {
			return false
		}
		for j, other := range bases[:i] {
			if other != vgicUnset && base < other+sizes[j] && other < base+sizes[i] {
				return false
			}
		}
	}
	return true
}

func (p *process) deviceAttr(k *kvmVM, id int, op uint32, arg uint64) uint64 {
	if op != kvmGetDeviceAttr && op != kvmSetDeviceAttr && op != kvmHasDeviceAttr {
		return kvmNotTTY
	}
	b := p.words(arg, 3, vm.Read)
	if b == nil {
		return badAddress
	}
	pair, attr, addr := b[0], b[1], b[2]
	if uint32(pair) != 0 {
		return invalid
	}
	group := pair >> 32
	g := &k.devices.gic
	its := id == vgicITS
	access := uint64(vm.Read)
	if op == kvmGetDeviceAttr {
		access = vm.Write
	}
	switch {
	case group == 0 && (its && attr == 4 || !its && (attr == 2 || attr == 3)):
		if op == kvmHasDeviceAttr {
			return 0
		}
		value := p.words(addr, 1, access)
		if value == nil {
			return badAddress
		}
		base := &g.dist
		if attr == 3 {
			base = &g.redist
		} else if its {
			base = &g.its.base
		}
		if op == kvmSetDeviceAttr {
			at := value[0]
			if at&65535 != 0 {
				return invalid
			}
			if *base != vgicUnset {
				return exists
			}
			*base = at
			if !g.validLayout(k.limit) {
				*base = vgicUnset
				return invalid
			}
		} else {
			value[0] = *base
		}
	case its && group == 4 && (attr == 0 || attr == 4): // ITS INIT or RESET
		if op == kvmHasDeviceAttr {
			return 0
		}
		if op != kvmSetDeviceAttr {
			return invalid
		}
		if attr == 0 && g.its.initialized {
			return busy
		}
		g.its.reset()
	case !its && group == 3 && attr == 0: // NR_IRQS
		if op == kvmHasDeviceAttr {
			return 0
		}
		buf := p.user(addr, 4, access)
		if buf == nil {
			return badAddress
		}
		n := (*uint32)(unsafe.Pointer(&buf[0]))
		if op == kvmSetDeviceAttr {
			count := int(*n)
			if count < 64 || count > maxIRQs || count%32 != 0 {
				return invalid
			}
			if g.initialized {
				return busy
			}
			g.count = count
		} else {
			*n = uint32(g.count)
		}
	case !its && group == 4 && attr == 0: // CTRL_INIT
		if op == kvmHasDeviceAttr {
			return 0
		}
		if op != kvmSetDeviceAttr {
			return invalid
		}
		if g.initialized {
			return busy
		}
		for i := range k.cpu {
			if k.cpu[i].shared != nil {
				g.cpus = i + 1
			}
		}
		if g.cpus == 0 || !g.validLayout(k.limit) {
			return invalid
		}
		g.init()
	default:
		return noAttribute
	}
	return 0
}

func (p *process) kvmMMIO(k *kvmVM, id int, addr uint64, size uint32, write bool, data *uint64) bool {
	g := &k.devices.gic
	if g.initialized && k.gicMMIO(id, addr, size, write, data) {
		return true
	}
	if write {
		for i := range k.devices.io {
			e := &k.devices.io[i]
			if e.file != nil && e.addr == addr && (e.size == 0 || e.size == size) && (!e.match || e.data == *data) {
				if e.file.pos != ^uint64(0) {
					p.signalEvent(e.file, 1)
				}
				return true
			}
		}
	}
	return false
}

func (k *kvmVM) wake(id int) {
	v := &k.cpu[id]
	v.kick()
	k.owner.share()
}
