// Package sdhci has the decisions of the driver for the SD card of a
// Raspberry Pi. They need no hardware.
package sdhci

// Mode is how fast the card and the host talk. Both use these numbers: the
// card's CMD6, and the host in its second control register.
type Mode uint8

const (
	Default   Mode = iota // 3.3 V, as all others up to HighSpeed
	HighSpeed             // twice the clock
	SDR50                 // 1.8 V, as all from here on
	SDR104
	DDR50 // data on both edges of the clock
)

func (m Mode) String() string {
	switch m {
	case HighSpeed:
		return "High Speed"
	case SDR50:
		return "SDR50"
	case SDR104:
		return "SDR104"
	case DDR50:
		return "DDR50"
	}
	return "Default Speed"
}

// Hz is the fastest clock of a mode.
func (m Mode) Hz() uint32 {
	switch m {
	case HighSpeed, DDR50:
		return 50000000
	case SDR50:
		return 100000000
	case SDR104:
		return 208000000
	}
	return 25000000
}

// Modes is a set, with bit m for Mode m. The card's answer to CMD6 has one.
type Modes uint8

const LowVoltage Modes = 1<<SDR50 | 1<<SDR104 | 1<<DDR50

// HostModes reads the second word of a host's capabilities.
func HostModes(capabilities uint32) Modes {
	return Modes(capabilities&1)<<SDR50 | Modes(capabilities>>1&1)<<SDR104 | Modes(capabilities>>2&1)<<DDR50
}

// Fastest picks what both can do, in the order that Linux prefers. It returns
// Default if there is nothing.
func Fastest(host, card Modes) Mode {
	for _, m := range [...]Mode{SDR104, DDR50, SDR50} {
		if host&card>>m&1 != 0 {
			return m
		}
	}
	return Default
}

// Divider returns the value for the host's clock register. Zero stands for
// the clock itself, and n for a division by 2n.
func Divider(clock, hz uint32) uint32 {
	if clock <= hz {
		return 0
	}
	return min(uint32((uint64(clock)+2*uint64(hz)-1)/(2*uint64(hz))), 0x3ff)
}

// Divided returns the clock that a divider leads to.
func Divided(clock, divider uint32) uint32 { return clock / max(1, 2*divider) }

// RetunePeriod returns after how many seconds the host wants to be tuned
// again, or zero if it says so by itself.
func RetunePeriod(capabilities uint32) uint64 {
	mode, count := capabilities>>14&3, capabilities>>8&15
	if mode != 0 || count == 0 || count > 11 {
		return 0
	}
	return 1 << (count - 1)
}

// Window is the memory from address zero on that a host's DMA reaches. The
// host sees it at another address.
type Window struct{ base, size uint64 }

// Direct is for a host that reaches the first 4 GiB as the CPUs do.
func Direct() Window { return Window{0, 4 << 30} }

// BCM2711 is for the Pi 4's EMMC2. The first chips reach one GiB, at an
// offset. From revision C0 on it is all below the devices. The argument is
// the register with the revision.
func BCM2711(revision uint32) Window {
	if revision&0xff < 0x20 {
		return Window{0xc0000000, 1 << 30}
	}
	return Window{0, 0xfc000000}
}

// Map returns where the host finds a piece of memory.
func (w Window) Map(addr, size uint64) (uint32, bool) {
	if size > w.size || addr > w.size-size {
		return 0, false
	}
	return uint32(w.base + addr), true
}

const (
	valid    = 1 << 0
	last     = 1 << 1
	transfer = 2 << 4
	piece    = 32 << 10 // a length of 64 KiB does not fit, and some hosts misread it
)

// TableWords is enough for 64 KiB.
const TableWords = 6

// Describe fills the table of an ADMA2 transfer. A wide descriptor has a
// third word, for the upper half of the address.
func Describe(table []uint32, addr uint32, size int, wide bool) {
	for i := 0; size > 0; {
		n := min(size, piece)
		size -= n
		table[i] = uint32(n)<<16 | transfer | valid
		if size == 0 {
			table[i] |= last
		}
		table[i+1] = addr
		i += 2
		if wide {
			table[i] = 0
			i++
		}
		addr += uint32(n)
	}
}
