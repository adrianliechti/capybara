//go:build baremetal

package main

// The interrupts of PCI devices are messages (MSI) to CPU 0.

// networkInterrupt has the device send its interrupts (MSI) to CPU 0.
func (d pciDevice) networkInterrupt() bool {
	at := d.capability(pciMSI)
	if at == 0 {
		return false
	}
	head := d.read(at)
	d.write(at+4, 0xfee00000|acpi.apicIDs[0]<<12)
	data := at + 8
	if head&(1<<23) != 0 {
		d.write(at+8, 0)
		data = at + 12
	}
	d.write(data, networkVector)
	if head&(1<<24) != 0 {
		d.write(data+4, 0) // no mask
	}
	d.write(at, head&^(7<<20)|1<<16)
	return true
}

// interrupt has the first queue use a vector on CPU 0. It returns false if that
// is not possible.
func (v *virtioPCI) interrupt(d pciDevice) bool {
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
	store32(table+8, networkVector)
	store32(table+12, 0) // no mask
	v.vector = true
	return true
}
