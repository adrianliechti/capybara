//go:build baremetal && arm64 && !qemuvirt && !qemugem

package main

import "github.com/adrianliechti/capybara/internal/piboot"

const rc = ioBase + 0x1000120000

func pcieRead(reg uintptr) uint32 { return read(rc + reg) }

// BCM2712 PCIe2 connects RP1 to the ARM. With pciex4_reset=0 the EEPROM
// leaves the link configured. Discover its CPU and DMA windows instead of
// assuming they match the addresses a Linux PCIe driver would assign.
func rp1Windows() (uintptr, uintptr) {
	if read(rc+0x4068)&0xb0 != 0xb0 {
		return 0, 0
	}
	secondary := (read(rc+0x18) >> 8) & 255
	if secondary == 0 {
		return 0, 0
	}
	write(rc+0x9000, secondary<<20)
	barrier()
	const cfg = rc + 0x8000
	if read(cfg) != 0x00011de4 {
		return 0, 0
	}
	base, dma := piboot.RP1Windows(read(cfg+0x14), pcieRead)
	if base != 0 {
		write(cfg+4, read(cfg+4)&0xffff|6) // memory space and bus mastering
		barrier()
	}
	if base == 0 {
		return 0, 0
	}
	return ioBase + uintptr(base), uintptr(dma)
}

// powerUSB turns on the ports.
func powerUSB(base uintptr) {
	// GPIO42 and GPIO43 select VBUS1 power and overcurrent sensing.
	// Keep the board's independent USB current limit unchanged.
	for pin := uintptr(8); pin <= 9; pin++ { // bank 2 starts at GPIO34
		ctrl := base + 0xd8004 + pin*8
		pad := base + 0xf8004 + pin*4
		write(pad, read(pad)&^0x80|0x40)
		write(ctrl, read(ctrl)&^0x3f01f|2)
	}
	barrier()
}

// hostUSB has a DWC3 controller act as a host. The firmware may not have used
// it when it starts from the SD card.
func hostUSB(at uintptr) {
	if id := read(at+0xc120) >> 16; id != 0x5533 && id != 0x3331 {
		return
	}
	write(at+0xc110, read(at+0xc110)&^(3<<12)|1<<12)
	barrier()
}

// startEthernetClock turns on the 125 MHz for sent frames, unless the
// firmware did. They come from the system PLL. The controller divides them
// for a slower network.
func startEthernetClock(base uintptr) {
	const enable = 1 << 11
	control := base + 0x18064
	if value := read(control); value&enable == 0 {
		write(control+4, 1)
		write(control, value&^0x3e0|enable)
		barrier()
	}
}

// RP1 GPIO 32 (bank 1, bit 4) is the active-low PHY reset line. Use
// atomic GPIO set/clear aliases so adjacent pins retain their state.
func resetPHY(base uintptr) {
	const mask = 1 << 4
	rio, ctrl, pad := base+0xe4000, base+0xd4024, base+0xf4014
	write(rio+0x3000, mask)
	write(rio+0x2004, mask)
	write(ctrl, read(ctrl)&^0xf01f|5)
	write(pad, read(pad)&^0x80)
	barrier()
	delayUS(5000)
	write(rio+0x2000, mask)
	barrier()
	delayUS(50000)
}
