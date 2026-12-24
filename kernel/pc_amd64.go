//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/vm"
)

// A PC that starts through UEFI, as opposed to QEMU's microvm. The loader
// kernel/amd64/efi.c describes it in the page at bootInfo.
const (
	bootPlatform   = bootInfo + 28 // 1 for a PC
	bootRSDP       = bootInfo + 32
	bootTrampoline = bootInfo + 40 // where other CPUs start
	bootRegions    = bootInfo + 44
	bootRegion     = bootInfo + 64 // start and end of each
	maxRegions     = 240
)

func onPC() bool { return load32(bootPlatform) == 1 }

func inw(port uint16) uint16
func inl(port uint16) uint32
func outw(port uint16, value uint16)
func readMSR(register uint32) uint64
func hardwareRandom() (value uint64, ok bool)

func bootRAM(i int) (start, end uint64) {
	r := (*[2]uint64)(unsafe.Pointer(uintptr(bootRegion + 16*i)))
	return max(r[0], 2<<20), r[1]
}

// Devices of a PC are mapped here on demand, wherever their registers are.
// This is the last GiB of the direct map, far above any memory.
const deviceWindow = directMap + 511<<30

var windowUsed uintptr

// mapPC fills the direct map. The firmware's MTRRs keep the devices next to
// memory uncached, whatever the page tables say.
func mapPC() {
	for i := range min(int(load32(bootRegions)), maxRegions) {
		start, end := bootRAM(i)
		for gib := start >> 30; gib<<30 < end && gib < 510; gib++ {
			bootTable(directL1)[gib] = gib<<30 | largePage | present | writePage | noExec
		}
	}
	for gib := uint64(0); gib < 4; gib++ {
		if entry := &bootTable(directL1)[gib]; *entry == 0 {
			*entry = gib<<30 | largePage | uncached | present | writePage | noExec
		}
	}
	bootTable(directL1)[1] = kernelRAM | present | writePage
	bootTable(directL1)[511] = kernelIO | present | writePage
}

// mapDevice returns where the kernel sees a device's registers, or zero.
func mapDevice(addr uint64, size uintptr) uintptr {
	offset := uintptr(addr & blockMask)
	count := (offset + size + blockMask) / blockSize
	if addr == 0 || windowUsed+count > 512 {
		return 0
	}
	at := windowUsed
	windowUsed += count
	for i := range count {
		pageTable(kernelIO)[at+i] = addr&^blockMask + uint64(i)*blockSize |
			largePage | uncached | present | writePage | noExec
	}
	publishPage()
	return deviceWindow + at*blockSize + offset
}

func read16(addr uintptr) uint32 { return load32(addr&^3) >> (addr & 2 * 8) & 0xffff }

// acpi has what the kernel needs from the firmware's tables.
var acpi struct {
	ecam             uintptr // PCI configuration space
	buses            uint32
	cpus             int
	apicIDs          [maxCPUs]uint32
	timer            uint16 // port of the 3.579545 MHz timer
	event, eventOn   uint16 // PM1 ports of the power button, if it has them
	control, controB uint16 // PM1 control ports
	sleep, sleepB    uint16 // their values for power off
	command          uint16 // port that turns ACPI on
	enable           byte
	resetPort        uint16
	resetValue       byte
}

// acpiBytes is a table at a physical address, with its length, or nil.
func acpiBytes(addr uint64) []byte {
	if addr == 0 || addr>>30 >= 510 || pageTable(directL1)[addr>>30] == 0 {
		return nil
	}
	size := uint64(field32(physicalMemory(addr, 8), 4))
	if size < 36 || size > 16<<20 {
		return nil
	}
	return physicalMemory(addr, size)
}

func initACPI() {
	acpi.cpus = 1
	acpi.apicIDs[0] = load32(lapic+0x20) >> 24
	root := acpiBytes(field64(physicalMemory(uint64(load32(bootRSDP)), 36), 24))
	for at := 36; at+8 <= len(root); at += 8 {
		table := acpiBytes(field64(root, at))
		if table == nil {
			continue
		}
		switch string(table[:4]) {
		case "APIC":
			parseMADT(table)
		case "FACP":
			parseFADT(table)
		case "MCFG":
			acpi.buses = uint32(load8(table, 55)) + 1
			acpi.ecam = mapDevice(field64(table, 44), min(uintptr(acpi.buses)<<20, 256<<20))
		}
	}
}

func load8(b []byte, at int) byte {
	if at >= len(b) {
		return 0
	}
	return b[at]
}

func parseMADT(b []byte) {
	for at := 44; at+2 <= len(b); at += max(int(b[at+1]), 2) {
		id := uint32(load8(b, at+3))
		// Processors that are enabled, except for this one.
		if b[at] == 0 && field32(b, at+4)&1 != 0 && id != acpi.apicIDs[0] && acpi.cpus < maxCPUs {
			acpi.apicIDs[acpi.cpus] = id
			acpi.cpus++
		}
	}
}

func parseFADT(b []byte) {
	acpi.command, acpi.enable = uint16(field32(b, 48)), load8(b, 52)
	acpi.control, acpi.controB = uint16(field32(b, 64)), uint16(field32(b, 68))
	acpi.timer = uint16(field32(b, 76))
	if field32(b, 112)&(1<<4) == 0 {
		acpi.event = uint16(field32(b, 56))
		acpi.eventOn = acpi.event + uint16(load8(b, 88)/2)
	}
	if field32(b, 112)&(1<<10) != 0 && load8(b, 116) == 1 {
		acpi.resetPort, acpi.resetValue = uint16(field64(b, 120)), load8(b, 128)
	}
	code := acpiBytes(field64(b, 140))
	if code == nil {
		code = acpiBytes(uint64(field32(b, 40)))
	}
	// Name(_S5_, Package{type for PM1a, type for PM1b, ...}) without an
	// interpreter, like most small kernels.
	for i := 36; i+16 < len(code); i++ {
		if string(code[i:i+4]) != "_S5_" || code[i+4] != 0x12 {
			continue
		}
		at := i + 5
		at += int(code[at]>>6) + 2 // the package's length and count
		number := func() uint16 {
			value := load8(code, at)
			at++
			if value == 0x0a {
				value = load8(code, at)
				at++
			}
			return uint16(value & 7)
		}
		acpi.sleep = number()<<10 | 1<<13
		acpi.sleepB = number()<<10 | 1<<13
		return
	}
}

func pcPower(function uint32) {
	if function == systemOff {
		if acpi.command != 0 && inw(acpi.control)&1 == 0 {
			outb(acpi.command, acpi.enable)
			for start := counter(); inw(acpi.control)&1 == 0 && counter()-start < frequency(); {
			}
		}
		outw(acpi.control, acpi.sleep)
		if acpi.controB != 0 {
			outw(acpi.controB, acpi.sleepB)
		}
	} else {
		if acpi.resetPort != 0 {
			outb(acpi.resetPort, acpi.resetValue)
			delay(100000)
		}
		outb(0xcf9, 6)
		delay(100000)
		outb(0x64, 0xfe)
	}
	for {
	}
}

// PCI configuration space, as the firmware has set it up.
type pciDevice uintptr

func (d pciDevice) read(reg uintptr) uint32         { return load32(uintptr(d) + reg) }
func (d pciDevice) write(reg uintptr, value uint32) { store32(uintptr(d)+reg, value) }

// find looks for a device on a bus and those behind it, by its first word or
// by its class.
func pciFind(bus, id, class uint32) pciDevice {
	if acpi.ecam == 0 || bus >= acpi.buses {
		return 0
	}
	for slot := uint32(0); slot < 256; slot++ {
		d := pciDevice(acpi.ecam + uintptr(bus<<20|slot<<12))
		if d.read(0)&0xffff == 0xffff {
			if slot&7 == 0 {
				slot |= 7 // no device
			}
			continue
		}
		if id != 0 && d.read(0) == id || class != 0 && d.read(8)>>8 == class {
			return d
		}
		if next := d.read(0x18) >> 8 & 0xff; d.read(8)>>16 == 0x0604 && next > bus {
			if found := pciFind(next, id, class); found != 0 {
				return found
			}
		}
		if slot&7 == 0 && d.read(0xc)&(1<<23) == 0 {
			slot |= 7 // a single function
		}
	}
	return 0
}

// open lets the device access memory and returns its first registers.
func (d pciDevice) open(size uintptr) uintptr {
	bar := uint64(d.read(0x10))
	if bar&1 != 0 {
		return 0
	}
	if bar&6 == 4 {
		bar |= uint64(d.read(0x14)) << 32
	}
	// Memory and bus master, no legacy interrupt.
	d.write(4, d.read(4)&0xffff|1<<10|6)
	return mapDevice(bar&^15, size)
}

// interruptAt has the device send its interrupts (MSI) to CPU 0.
func (d pciDevice) interruptAt(vector uint32) bool {
	for at := uintptr(d.read(0x34) & 0xfc); at != 0; at = uintptr(d.read(at) >> 8 & 0xfc) {
		head := d.read(at)
		if head&0xff != 5 {
			continue
		}
		d.write(at+4, 0xfee00000|acpi.apicIDs[0]<<12)
		data := at + 8
		if head&(1<<23) != 0 {
			d.write(at+8, 0)
			data = at + 12
		}
		d.write(data, vector)
		d.write(at, head&^(7<<20)|1<<16)
		return true
	}
	return false
}

func initStorage() (block.Device, string) {
	if !onPC() {
		return &virtioBlock, virtioBlock.init()
	}
	pci := pciFind(0, 0, nvmeClass)
	if pci == 0 {
		return &drive, "no NVMe drive"
	}
	return &drive, drive.init(pci.open(16<<10), 0)
}

// flushData has nothing to do. The devices of a PC see its caches.
func flushData(addr, size uintptr) {}

func initLink() string {
	if !onPC() {
		return nic.init()
	}
	return intel.init()
}

// Everything else here has an interrupt, and cmd/disk formats the disk.
func pollDevices(uint64, *uint64) { superviseButton() }
func pollWaiting()                {}
func newCard() bool               { return false }

// startRandom prepares randomBytes.
func startRandom() {
	if !onPC() {
		rng.init(4, 0)
	}
}

func randomBytes(b []byte) bool {
	if !onPC() {
		return rng.read(b)
	}
	for len(b) > 0 {
		value, ok := hardwareRandom()
		if !ok {
			return false
		}
		n := min(len(b), 8)
		for i := range n {
			b[i] = byte(value >> (8 * uint(i)))
		}
		b = b[n:]
	}
	return true
}

func usesNVMe() bool { return onPC() }

// fixedDrive returns the name of a drive that is part of the machine. It has no
// sectors if it is not there.
func fixedDrive(i int) (string, block.Device) {
	switch {
	case i != 0:
		return "", nil
	case onPC():
		return "nvme", &drive
	}
	return "virtio", &virtioBlock
}

func diskName() string {
	if usesNVMe() {
		return "NVMe"
	}
	return "VirtIO block"
}

func describeDrive(block.Device) {}

func nicName() string {
	if onPC() {
		return "Intel 82574L"
	}
	return "VirtIO network"
}

var _ [vm.BlockSize - 1<<20]byte
