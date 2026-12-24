//go:build baremetal

package main

// PCI configuration space, as the firmware has set it up.
type pciDevice uintptr

const (
	pciBridge   = 0x0604 // the upper half of a class
	pciSATA     = 0x010601
	pciRAID     = 0x010400
	pciIDE      = 0x0101
	pciEthernet = 0x020000
	pciEHCI     = 0x0c0320
	pciXHCI     = 0x0c0330
	pciISA      = 0x060100

	pciPower   = 1 // capabilities
	pciMSI     = 5
	pciExpress = 16
)

var pci struct {
	devices [128]pciDevice
	count   int
}

func (d pciDevice) read(reg uintptr) uint32         { return load32(uintptr(d) + reg) }
func (d pciDevice) write(reg uintptr, value uint32) { store32(uintptr(d)+reg, value) }
func (d pciDevice) vendor() uint32                  { return d.read(0) & 0xffff }
func (d pciDevice) class() uint32                   { return d.read(8) >> 8 }

// scanPCI lists the functions on all buses. A PC can have several root buses,
// and only the firmware's program code (AML) knows which.
func scanPCI() {
	for at := uint32(0); at < acpi.buses<<8 && pci.count < len(pci.devices); at++ {
		d := pciDevice(acpi.ecam + uintptr(at)<<12)
		if id := d.read(0) & 0xffff; id == 0xffff || id == 0 {
			if at&7 == 0 {
				at |= 7 // no device
			}
			continue
		}
		pci.devices[pci.count] = d
		pci.count++
		if at&7 == 0 && d.read(0xc)&(1<<23) == 0 {
			at |= 7 // a single function
		}
	}
}

func pciDevices() []pciDevice { return pci.devices[:pci.count] }

// pciFind returns the first device of a class, or zero.
func pciFind(class uint32) pciDevice {
	for _, d := range pciDevices() {
		if d.class() == class {
			return d
		}
	}
	return 0
}

// open lets the device access memory and returns its first registers.
func (d pciDevice) open(size uintptr) uintptr { return d.openAt(0x10, size) }

// openAt takes the place of the registers' address in the configuration space.
func (d pciDevice) openAt(bar, size uintptr) uintptr {
	base := d.registers(bar, size)
	d.master()
	return base
}

// master lets the device access memory.
func (d pciDevice) master() { d.write(4, d.read(4)&0xffff|4) }

// registers returns zero if the firmware has not given them an address.
func (d pciDevice) registers(bar, size uintptr) uintptr {
	d.wake()
	at := uint64(d.read(bar))
	if at&1 != 0 {
		return 0
	}
	if at&6 == 4 {
		at |= uint64(d.read(bar+4)) << 32
	}
	if at &^= 15; at == 0 {
		return 0
	}
	// The firmware can have left out the bridges to devices that it did not use.
	bus := uint32(uintptr(d)-acpi.ecam) >> 20
	for _, b := range pciDevices() {
		if buses := b.read(0x18); b.class()>>8 == pciBridge && buses>>8&0xff <= bus && bus <= buses>>16&0xff {
			b.write(4, b.read(4)&0xffff|6)
		}
	}
	d.write(4, d.read(4)&0xffff|1<<10|2) // and no legacy interrupt
	return mapDevice(at, size)
}

// wake ends the sleep in which a device forgets its addresses.
func (d pciDevice) wake() {
	at := d.capability(pciPower)
	if at == 0 || d.read(at+4)&3 == 0 {
		return
	}
	var bars [6]uint32
	for i := range bars {
		bars[i] = d.read(0x10 + uintptr(i)*4)
	}
	d.write(at+4, d.read(at+4)&^(0xffff8000|3))
	delay(10000)
	for i, bar := range bars {
		d.write(0x10+uintptr(i)*4, bar)
	}
}

// capability returns the place of one in the configuration space, or zero.
func (d pciDevice) capability(id uint32) uintptr {
	if d.read(4)&(1<<20) == 0 {
		return 0
	}
	at := uintptr(d.read(0x34) & 0xfc)
	for range 48 { // more do not fit, so the list is a circle
		if at < 0x40 {
			break
		}
		head := d.read(at)
		if head&0xff == id {
			return at
		}
		at = uintptr(head >> 8 & 0xfc)
	}
	return 0
}

// interruptAt has the device send its interrupts (MSI) to CPU 0.
func (d pciDevice) interruptAt(vector uint32) bool {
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
	d.write(data, vector)
	if head&(1<<24) != 0 {
		d.write(data+4, 0) // no mask
	}
	d.write(at, head&^(7<<20)|1<<16)
	return true
}
