//go:build baremetal

package main

// The PCIe controller of the Raspberry Pi 4. Its only device is the USB
// controller, a VIA VL805. The firmware leaves both in reset.
const (
	pcieBase   = directMap + 0xfd500000
	pcieConfig = 0x8000 // of the device that the index selects
	pcieIndex  = 0x9000
	pcieReset  = 0x9210

	// The part of PCIe's memory that the CPUs reach, and where.
	pcieWindow = 0xc0000000
	pcieCPU    = 0x600000000
	pcieSize   = 64 << 20
)

func pcieRead32(at uintptr) uint32         { return load32(pcieBase + at) }
func pcieWrite32(at uintptr, value uint32) { store32(pcieBase+at, value) }
func pcieChange(at uintptr, clear, set uint32) {
	pcieWrite32(at, pcieRead32(at)&^clear|set)
}

// startPCIe returns where the USB controller's registers are, or zero.
func startPCIe() uintptr {
	pcieChange(pcieReset, 0, 3) // the bridge, and the device
	delayMicros(200)
	pcieChange(pcieReset, 2, 0)
	delayMicros(200)
	pcieChange(0x4204, 1<<27, 0) // power for the lanes
	delayMicros(200)
	// Devices see the first 4 GiB of memory at the same addresses.
	pcieChange(0x4008, 0x300000|0x1f<<27, 17<<27|1<<13|1<<12|1<<10|1<<7)
	pcieWrite32(0x4034, 17)
	pcieWrite32(0x4038, 0)
	pcieChange(0x402c, 0x1f, 0)
	pcieChange(0x403c, 0x1f, 0)
	pcieChange(0x043c, 0xffffff, 0x060400) // class of a bridge
	const first, last = pcieCPU >> 20, (pcieCPU + pcieSize - 1) >> 20
	pcieWrite32(0x400c, pcieWindow)
	pcieWrite32(0x4010, 0)
	pcieWrite32(0x4070, last&0xfff<<20|first&0xfff<<4)
	pcieWrite32(0x4080, first>>12)
	pcieWrite32(0x4084, last>>12)
	pcieChange(0x0188, 0xc, 0) // little endian
	pcieChange(pcieReset, 1, 0)
	delayMicros(100000)
	for start := counter(); pcieRead32(0x4068)&0x30 != 0x30; {
		if counter()-start > frequency()/5 {
			return 0
		}
	}
	pcieWrite32(0x18, 0x010100) // bus 1 is behind the bridge
	pcieWrite32(0x20, (pcieWindow+pcieSize-1)>>16&0xfff0<<16|pcieWindow>>16)
	pcieChange(0x04, 0xffff0000, 6)
	pcieWrite32(pcieIndex, 1<<20)
	barrier()
	if id := pcieRead32(pcieConfig); id == 0 || id == 0xffffffff {
		return 0
	}
	// Later boards have the VL805's own firmware in the GPU's.
	values := [1]uint32{1 << 20}
	property(0x30058, values[:])
	delayMicros(1000)
	if pcieRead32(pcieConfig+8)>>8 != 0x0c0330 { // xHCI
		return 0
	}
	pcieWrite32(pcieConfig+0x10, pcieWindow)
	pcieWrite32(pcieConfig+0x14, 0)
	pcieChange(pcieConfig+4, 0xffff0000, 6)
	barrier()
	return directMap + pcieCPU
}
