//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/sdhci"
)

// The SD card slot of a Raspberry Pi, a standard SDHCI host. This is what
// every card can do: 50 MHz at 3.3 V, with the CPU moving the data. The faster
// ways are in sdfast_arm64.go. The hosts only take accesses of 32 bits.
const (
	sdBlock    = 0x04 // size and count
	sdArgument = 0x08
	sdCommand  = 0x0c // transfer mode and command
	sdResponse = 0x10
	sdPort     = 0x20
	sdState    = 0x24
	sdControl  = 0x28 // bus width, high speed and power
	sdClock    = 0x2c // clock, timeout and reset
	sdStatus   = 0x30
	sdEnable   = 0x34
	sdSignals  = 0x38

	sdDone     = 1 << 0
	sdMoved    = 1 << 1
	sdWritable = 1 << 4
	sdReadable = 1 << 5
	sdErrors   = 0xffff8000

	// Kinds of response, and what a command does, in sdCommand's bits.
	sdNone   = 0
	sdLong   = 1<<16 | 1<<19
	sdShort  = 2<<16 | 1<<19 | 1<<20
	sdBare   = 2 << 16 // without a checksum
	sdBusy   = 3<<16 | 1<<19 | 1<<20
	sdData   = 1 << 21
	sdAbort  = 3 << 22
	sdRead   = 1 << 4
	sdDMA    = 1 << 0
	sdCount  = 1 << 1 // blocks
	sdStop   = 1 << 2 // with CMD12
	sdMany   = 1 << 5
	sdSector = block.SectorSize
)

type sdCard struct {
	base     uintptr
	clock    uint32 // of the host
	mode     uint32 // of sdControl
	address  uint32
	size     uint64 // of the card, in sectors
	bytes    bool   // an old card that counts bytes
	readOnly bool
	first    uint64 // of the partition for Capybara, behind the boot files
	sectors  uint64 // of the partition
	sdSpeed
}

var card sdCard

//go:noescape
func readPort(port uintptr, to *byte, words uintptr)

//go:noescape
func writePort(port uintptr, from *byte, words uintptr)

func delayMicros(n uint64) {
	for start := counter(); counter()-start < n*frequency()/1000000; {
	}
}

func (d *sdCard) reg(at uintptr) uint32 { return load32(d.base + at) }

// set writes a register. The Pi 4's host may lose the second of two writes to
// the same one within two periods of the card's clock, which are long only
// while the card is identified.
func (d *sdCard) set(at uintptr, value uint32) {
	store32(d.base+at, value)
	if d.hz <= 400000 {
		delayMicros(10)
	}
}

// init finds a card and Capybara's partition on it.
func (d *sdCard) init() string {
	const devices = directMap
	if board == pi5 {
		if !d.find(devices+0x1000fff000, 200000000) {
			return "no SD card"
		}
	} else if !d.find(devices+0xfe340000, clockRate(clockSD, 200000000)) && !d.find(devices+0xfe300000, 200000000) {
		// QEMU has the card at the second one, which a real board uses for
		// Wi-Fi.
		return "no SD card"
	}
	d.startDMA()
	return d.partition()
}

func (d *sdCard) find(base uintptr, clock uint32) bool {
	*d = sdCard{base: base, clock: clock}
	slowCard.low = ""
	d.gone = !d.start()
	return !d.gone
}

func (d *sdCard) wait(at uintptr, mask, want uint32, milliseconds uint64) bool {
	for start := counter(); d.reg(at)&mask != want; {
		if counter()-start > milliseconds*frequency()/1000 {
			return false
		}
	}
	return true
}

// setClock takes the fastest that is not above hz.
func (d *sdCard) setClock(hz uint32) bool {
	d.set(sdClock, d.reg(sdClock)&^0xffff)
	divider := sdhci.Divider(d.clock, hz)
	d.hz = sdhci.Divided(d.clock, divider)
	d.set(sdClock, 14<<16|(divider&0xff)<<8|(divider>>8)<<6|1)
	if !d.wait(sdClock, 2, 2, 100) {
		return false
	}
	d.set(sdClock, d.reg(sdClock)|4)
	delayMicros(100)
	return true
}

func (d *sdCard) identify() bool {
	d.kind, d.hz, d.tuned = sdhci.Default, 0, false
	d.set(sdClock, 1<<24)
	if !d.wait(sdClock, 7<<24, 0, 100) {
		return false
	}
	if board == pi5 {
		// Ignore the line that detects a card, and use the general mode
		// of the bus rather than the one that is limited to 50 MHz.
		const config = directMap + 0x1000fff400
		store32(config, load32(config)&^(1<<30)|1<<31)
		store32(config+0x1ac, load32(config+0x1ac)&^1|1<<31)
		store32(config+0x44, load32(config+0x44)&^3|2) // pins for SD, not eMMC
	}
	d.mode = d.reg(sdControl)&^0xffff | 0xf<<8 // 3.3 V
	d.set(sdControl, d.mode)
	d.set(sdEnable, 0xffffffff)
	d.set(sdSignals, 0)
	delayMicros(2000)
	if !d.setClock(400000) {
		return false
	}
	delayMicros(1000)
	d.command(0, 0, sdNone)
	var capacity uint32
	if d.command(8, 0x1aa, sdShort) && d.reg(sdResponse)&0xfff == 0x1aa {
		capacity = 1 << 30
	}
	if d.modes() != 0 {
		capacity |= 1 << 24
	}
	for start := counter(); ; delayMicros(5000) {
		if !d.command(55, 0, sdShort) || !d.command(41, capacity|0xff8000, sdBare) || counter()-start > 2*frequency() {
			return false
		}
		if d.reg(sdResponse)>>31 != 0 {
			break
		}
	}
	answer := d.reg(sdResponse)
	d.bytes = answer>>30&1 == 0
	if capacity&answer>>24&1 != 0 {
		if !d.lower() {
			return false
		}
	} else if capacity>>24&1 != 0 {
		slowCard.low = "the card offers no 1.8 V"
	}
	if !d.command(2, 0, sdLong) {
		return false
	}
	var id [4]uint32
	for i := range id {
		id[i] = d.reg(sdResponse + uintptr(i)*4)
	}
	if d.known && id != d.id {
		return false // another card
	}
	d.id, d.known = id, true
	if !d.command(3, 0, sdShort) {
		return false
	}
	d.address = d.reg(sdResponse) &^ 0xffff
	if !d.command(9, d.address, sdLong) {
		return false
	}
	// The host drops the last byte of the 128 bits, the checksum.
	r1, r2, r3 := d.reg(sdResponse+4), d.reg(sdResponse+8), d.reg(sdResponse+12)
	if r3>>22&3 == 0 {
		size := (r2&3)<<10 | r1>>22
		d.size = uint64(size+1) << (r1>>7&7 + 2) << (r2 >> 8 & 15) >> 9
	} else {
		d.size = (uint64(r1>>8&0x3fffff) + 1) << 10
	}
	if !d.command(7, d.address, sdBusy) || !d.command(16, sdSector, sdShort) {
		return false
	}
	if d.command(55, d.address, sdShort) && d.command(6, 2, sdShort) {
		d.mode |= 1 << 1 // four lines
		d.set(sdControl, d.mode)
	}
	if d.low {
		return d.speedUp()
	}
	// Every card above 2 GB has this.
	var status [64]byte
	if d.function(sdhci.HighSpeed, &status) && status[16]&15 == 1 {
		d.kind = sdhci.HighSpeed
		d.mode |= 1 << 2
		d.set(sdControl, d.mode)
	}
	return d.setClock(d.kind.Hz())
}

// function asks the card to run in a mode. With Default it only answers which
// ones there are.
func (d *sdCard) function(kind sdhci.Mode, status *[64]byte) bool {
	argument := 0x00fffff0 | uint32(kind)
	if kind != sdhci.Default {
		argument |= 1 << 31
	}
	d.set(sdBlock, 1<<16|64)
	if !d.command(6, argument, sdShort|sdData|sdRead) || !d.wait(sdStatus, sdReadable, sdReadable, 200) {
		d.recover()
		return false
	}
	readPort(d.base+sdPort, &status[0], 16)
	if !d.wait(sdStatus, sdMoved, sdMoved, 200) {
		d.recover()
		return false
	}
	return true
}

// command waits for the response, and with sdBusy until the card is ready.
func (d *sdCard) command(index, argument, flags uint32) bool {
	busy := uint32(1)
	if flags&sdData != 0 || flags&sdBusy == sdBusy {
		busy |= 2
	}
	if !d.wait(sdState, busy, 0, 1000) {
		d.recover()
		return false
	}
	d.set(sdStatus, 0xffffffff)
	d.set(sdArgument, argument)
	barrier()
	d.set(sdCommand, index<<24|flags)
	for start := counter(); ; {
		status := d.reg(sdStatus)
		if status&sdErrors != 0 || counter()-start > frequency() {
			d.recover()
			return false
		}
		if status&sdDone != 0 {
			break
		}
	}
	if flags&sdData == 0 {
		d.set(sdStatus, sdDone)
		if flags&sdBusy == sdBusy {
			return d.wait(sdState, 1<<20, 1<<20, 1000) // DAT0 is high again
		}
	}
	return true
}

// recover resets the host's command and data lines after an error.
func (d *sdCard) recover() {
	d.set(sdClock, d.reg(sdClock)|3<<25)
	d.wait(sdClock, 3<<25, 0, 100)
	d.set(sdStatus, 0xffffffff)
}

// stop ends a transfer that failed. The card may still wait for the rest.
func (d *sdCard) stop() {
	d.recover()
	d.command(12, 0, sdBusy|sdAbort)
}

func (d *sdCard) transfer(sector uint64, data []byte, write bool) bool {
	for !d.gone {
		for range 3 {
			working() // a failure can take seconds, and there are not many
			if d.drifted() && !d.tune() {
				break
			}
			if d.attempt(sector, data, write) {
				return true
			}
			d.errors++
			d.stop()
			// Checksums find most errors, but not all. So there may not be
			// many of them.
			if d.low && d.errors-d.spent > sdPatience || d.tuned && !d.tune() {
				break
			}
		}
		if !d.fallBack() {
			return false
		}
	}
	return false
}

func (d *sdCard) attempt(sector uint64, data []byte, write bool) bool {
	at := uint32(sector)
	if d.bytes {
		at *= sdSector
	}
	count := uint32(len(data) / sdSector)
	index, flags, ready := uint32(17), uint32(sdShort|sdData), uint32(sdReadable)
	if write {
		index, ready = 24, sdWritable
	} else {
		flags |= sdRead
	}
	if count > 1 {
		index++
		flags |= sdMany | sdCount
		if d.kind != sdhci.SDR104 {
			flags |= sdStop
		} else if !d.command(23, count, sdShort) {
			return false // too fast to stop in time, the card has to know the end
		}
	}
	dma := uint32(0)
	if d.dma {
		dma = d.prepareDMA(data, write)
		flags |= sdDMA | sdCount
	}
	d.set(sdControl, d.mode|dma)
	d.set(sdBlock, count<<16|sdSector)
	if !d.command(index, at, flags) {
		return false
	}
	if d.dma {
		if !d.moved(5) {
			return false
		}
		if write {
			return d.ready()
		}
		barrier()
		flushData(d.memory, uintptr(len(data))) // what the CPU read ahead
		copy(data, bytesOf(d.memory, uintptr(len(data))))
		return true
	}
	for i := 0; i < len(data); i += sdSector {
		for start := counter(); ; {
			status := d.reg(sdStatus)
			if status&sdErrors != 0 || counter()-start > frequency() {
				return false
			}
			if status&ready != 0 {
				break
			}
		}
		d.set(sdStatus, ready)
		if write {
			writePort(d.base+sdPort, &data[i], sdSector/4)
		} else {
			readPort(d.base+sdPort, &data[i], sdSector/4)
		}
	}
	return d.moved(2) && (!write || d.ready())
}

// moved waits for the end of a transfer.
func (d *sdCard) moved(seconds uint64) bool {
	for start := counter(); ; {
		status := d.reg(sdStatus)
		if status&sdErrors != 0 || counter()-start > seconds*frequency() {
			return false
		}
		if status&sdMoved != 0 {
			break
		}
	}
	d.set(sdStatus, sdMoved|sdDone)
	return true
}

// ready waits until the card has stored what it got.
func (d *sdCard) ready() bool {
	for start := counter(); counter()-start < 2*frequency(); {
		if !d.command(13, d.address, sdShort) {
			return false
		}
		if status := d.reg(sdResponse); status&(1<<8|15<<9) == 1<<8|4<<9 {
			return status&sdFailed == 0
		}
	}
	return false
}

func (d *sdCard) partition() string {
	var sector [sdSector]byte
	if !d.transfer(0, sector[:], false) {
		return "SD card I/O failed"
	}
	d.first = block.CardStart(sector[:])
	if d.first == 0 || d.first >= d.size {
		return "SD card without a partition for Capybara"
	}
	d.sectors = d.size - d.first
	return ""
}

func (d *sdCard) Sectors() uint64 { return d.sectors }
func (d *sdCard) ReadOnly() bool  { return d.readOnly }

func (d *sdCard) Read(sector uint64, dst []byte) bool {
	return block.Valid(d.sectors, sector, len(dst)) && d.transfer(d.first+sector, dst, false)
}

func (d *sdCard) Write(sector uint64, src []byte) bool {
	return block.Valid(d.sectors, sector, len(src)) && !d.readOnly && d.transfer(d.first+sector, src, true)
}

// Flush has nothing to do. Write returns once the card has the data.
func (d *sdCard) Flush() bool { return true }
