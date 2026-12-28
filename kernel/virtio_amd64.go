//go:build baremetal

package main

// VirtIO devices behind PCI, as the servers of a cloud have them. Only the
// registers differ from those of the MMIO transport.
const (
	virtioVendor = 0x1af4

	pciVendor = 9 // capabilities
	pciMSIX   = 17

	// Kinds of registers, each with a capability that tells where they are.
	virtioCommon = 1
	virtioNotify = 2
	virtioConfig = 4

	virtioQueues = 4 // that a driver here uses at most
	noVector     = 0xffff
)

type virtioPCI struct {
	common, notify, config uintptr
	step                   uint32 // between the places to notify
	queue                  uint16
	places                 [virtioQueues]uintptr
	vector                 bool // the first queue has an interrupt
}

// find looks for the registers. A device from before VirtIO 1.0 has none.
func (v *virtioPCI) find(d pciDevice) bool {
	*v = virtioPCI{}
	if d.read(4)&(1<<20) == 0 {
		return false
	}
	at := uintptr(d.read(0x34) & 0xfc)
	for range 48 { // see capability
		if at < 0x40 {
			break
		}
		head := d.read(at)
		kind, bar := head>>24, uintptr(d.read(at+4)&0xff)
		var place *uintptr
		switch kind {
		case virtioCommon:
			place = &v.common
		case virtioNotify:
			place = &v.notify
		case virtioConfig:
			place = &v.config
		}
		if head&0xff == pciVendor && place != nil && *place == 0 && bar < 6 {
			offset, size := uintptr(d.read(at+8)), uintptr(d.read(at+12))
			if base := d.registers(0x10+bar*4, offset+size); base != 0 {
				*place = base + offset
				if kind == virtioNotify {
					v.step = d.read(at + 16)
				}
			}
		}
		at = uintptr(head >> 8 & 0xfc)
	}
	return v.common != 0 && v.notify != 0 && v.config != 0
}

// interrupt has the first queue use a vector on CPU 0. It returns false if that
// is not possible.
func (v *virtioPCI) interrupt(d pciDevice, vector uint32) bool {
	at := d.capability(pciMSIX)
	if at == 0 {
		return false
	}
	place := d.read(at + 4)
	if place&7 > 5 {
		return false
	}
	offset := uintptr(place &^ 7)
	table := d.registers(0x10+uintptr(place&7)*4, offset+16)
	if table == 0 {
		return false
	}
	table += offset
	d.write(at, d.read(at)&^(1<<30)|1<<31)
	store32(table, 0xfee00000|acpi.apicIDs[0]<<12)
	store32(table+4, 0)
	store32(table+8, vector)
	store32(table+12, 0) // no mask
	v.vector = true
	return true
}

func (v *virtioPCI) read(reg uintptr) uint32 {
	c := v.common
	switch reg {
	case deviceFeatures:
		return load32(c + 4)
	case deviceStatus:
		return uint32(load8at(c + 0x14))
	case configGeneration:
		return uint32(load8at(c + 0x15))
	case queueNumMax:
		return uint32(load16at(c + 0x18))
	case queueReady:
		return uint32(load16at(c + 0x1c))
	}
	if reg >= capacity {
		return load32(v.config + reg - capacity)
	}
	return 0 // no interruptStatus, since each interrupt is a message
}

func (v *virtioPCI) write(reg uintptr, value uint32) {
	c := v.common
	switch reg {
	case deviceFeaturesSel:
		store32(c, value)
	case driverFeaturesSel:
		store32(c+8, value)
	case driverFeatures:
		store32(c+0xc, value)
	case deviceStatus:
		store8(c+0x14, byte(value))
	case queueSel:
		v.queue = uint16(value)
		store16(c+0x16, v.queue)
	case queueNum:
		store16(c+0x18, uint16(value))
	case queueDesc, queueDesc + 4:
		store32(c+0x20+reg-queueDesc, value)
	case queueDriver, queueDriver + 4:
		store32(c+0x28+reg-queueDriver, value)
	case queueDevice, queueDevice + 4:
		store32(c+0x30+reg-queueDevice, value)
	case queueReady:
		vector := uint16(noVector)
		if v.vector && v.queue == 0 {
			vector = 0
		}
		store16(c+0x1a, vector)
		if vector == 0 && load16at(c+0x1a) != 0 {
			v.vector = false
		}
		v.places[v.queue%virtioQueues] = v.notify + uintptr(uint32(load16at(c+0x1e))*v.step)
		store16(c+0x1c, uint16(value))
	case queueNotify:
		store16(v.places[value%virtioQueues], uint16(value))
	}
}

// openVirtIO prepares a queue's device up to its features.
func (d *queue) openVirtIO(v *virtioPCI, p pciDevice, wanted uint32) string {
	if !v.find(p) {
		return "no registers of VirtIO 1.0"
	}
	p.master()
	d.base, d.far = v.common, v
	if !d.setup(wanted) {
		d.fail()
		return "VirtIO negotiation failed"
	}
	return ""
}

var nicPCI virtioPCI

func (d *virtioNet) open(p pciDevice) string {
	if msg := d.rx.openVirtIO(&nicPCI, p, netMAC); msg != "" {
		return msg
	}
	nicPolled = !nicPCI.interrupt(p, networkVector)
	msg := d.start()
	nicPolled = !nicPCI.vector
	return msg
}
