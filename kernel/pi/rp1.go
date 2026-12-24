//go:build baremetal && arm64 && !qemuvirt && !qemugem

package main

import "github.com/adrianliechti/capybara/internal/piboot"

const (
	rc     = ioBase + 0x1000120000
	rcLine = 1 << 12
	rcCPU  = 0x1f00000000
)

func pcieRead(reg uintptr) uint32 { return read(rc + reg) }

var rp1 struct {
	looked    bool
	base, bus uintptr
}

// rp1Windows returns where the CPUs see the registers of RP1, and what it adds
// to the addresses of RAM.
func rp1Windows() (uintptr, uintptr) {
	if !rp1.looked {
		rp1.looked = true
		if rp1.base, rp1.bus = findRP1(); rp1.base == 0 {
			rp1.base, rp1.bus = startRP1()
		}
	}
	return rp1.base, rp1.bus
}

// findRP1 discovers the windows of a link that works already. With
// pciex4_reset=0 the EEPROM may leave it so.
func findRP1() (uintptr, uintptr) {
	if read(rc+linkState)&0xb0 != 0xb0 {
		return 0, 0
	}
	secondary := (read(rc+0x18) >> 8) & 255
	if secondary == 0 {
		return 0, 0
	}
	write(rc+linkIndex, secondary<<20)
	barrier()
	const cfg = rc + linkConfig
	if read(cfg) != 0x00011de4 {
		return 0, 0
	}
	base, dma := piboot.RP1Windows(read(cfg+0x14), pcieRead)
	if base == 0 {
		return 0, 0
	}
	write(cfg+4, read(cfg+4)&0xffff|6) // memory space and bus mastering
	barrier()
	return ioBase + uintptr(base), uintptr(dma)
}

// startRP1 brings up the link, like Linux always does.
func startRP1() (uintptr, uintptr) {
	calibrateLinks()
	if !startLink(rc, rcLine, rcCPU) {
		return 0, 0
	}
	write(rc+0x18, 0x010100)   // bus 1 is behind the bridge
	write(rc+0x20, 0x00f00000) // with the first 16 MiB
	change(rc+0x04, 0xffff0000, 6)
	write(rc+linkIndex, 1<<20)
	barrier()
	const cfg = rc + linkConfig
	for start := read(timer); read(cfg) != 0x00011de4; delayUS(10000) {
		if read(timer)-start > 1000000 {
			return 0, 0
		}
	}
	write(cfg+0x10, 0x410000) // its interrupts
	write(cfg+0x14, 0)        // the registers
	write(cfg+0x18, 0x400000) // its memory
	write(cfg+4, 1<<10|6)     // memory and bus master, no interrupt
	barrier()
	return ioBase + rcCPU, linkRAM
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
	id := read(at+0xc120) >> 16
	if id != 0x5533 && id != 0x3331 {
		return
	}
	write(at+0xc110, read(at+0xc110)&^(3<<12)|1<<12)
	if id == 0x5533 {
		// The settings that Linux has for RP1. Without parking, requests to
		// several devices do not hang the controller. The threshold has a
		// burst to a drive wait until its data is there, and a few more
		// requests to memory may be under way at once.
		write(at+0xc11c, read(at+0xc11c)|1<<19|7<<15)
		write(at+0xc108, read(at+0xc108)&^(0xf<<24|0xff<<16)|1<<29|2<<24|8<<16)
		write(at+0xc104, read(at+0xc104)&^(0xf<<8)|7<<8)
		// Receivers may look for a device at any time, and links may not sleep.
		write(at+0xc2c0, read(at+0xc2c0)&^(1<<27|1<<17)|1<<28)
	}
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
