//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/sdhci"
)

// What makes the SD card fast: DMA, and the modes that need 1.8 V. Each is
// optional. If one fails, now or later, the card loses its power for a moment
// and goes on without it, see fallBack.
const (
	sdTiming     = 0x3c // the upper half: mode, voltage, strength, tuning
	sdCan        = 0x40
	sdCanTiming  = 0x44
	sdPresets    = 0x66
	sdDescriptor = 0x58

	sdLow    = 1 << 19 // 1.8 V
	sdTuning = 1 << 22
	sdTuned  = 1 << 23

	sdFailed   = 0xfdf90000 // the errors in a card's status
	sdPatience = 10         // errors until a faster mode has to go
	sdStarts   = 3          // with failed tuning, until a mode has to do that needs none

	chipRevision = directMap + 0xfc404000 // Pi 4
)

type sdSpeed struct {
	kind   sdhci.Mode
	hz     uint32
	low    bool // the card is at 1.8 V, until it loses its power
	slow   bool // it has to stay at 3.3 V
	tuned  bool
	missed uint8  // starts with failed tuning, or with too many errors later
	spent  uint64 // errors of the modes before this one
	at     uint64 // of the last tuning
	period uint64

	// DMA goes through memory that the host reaches and nobody else uses. It
	// is cached, and the host does not see the caches.
	dma    bool
	wide   bool // descriptors with 64-bit addresses, as Linux has them there
	memory uintptr
	bus    uint32

	id     [4]uint32
	known  bool
	gone   bool
	errors uint64
	notice bool // for the console
}

// Why the card is not faster. Strings are not in sdCard, since the type of a
// block.Device with one would need more of Go's runtime.
var slowCard struct{ low, dma string }

// In sdSpeed's memory.
const (
	sdTable  = block.MaxTransfer
	sdSample = 2 * block.MaxTransfer
	sdCopy   = 3 * block.MaxTransfer
)

// start gets the card ready, whatever state it is in.
func (d *sdCard) start() bool {
	off := uint64(20000)
	for failed := 0; failed < 3; {
		missed := d.missed
		d.cycle(off)
		if d.identify() {
			return true
		}
		off = min(4*off, 320000)
		if d.missed != missed {
			continue // the card is fine, see speedUp
		}
		if failed++; failed == 2 && !d.slow {
			d.noUHS("it did not start")
		}
	}
	return false
}

// cycle takes the card's power away for a moment. Only that ends 1.8 V, which
// the firmware may have left it at.
func (d *sdCard) cycle(off uint64) {
	if d.known {
		d.wait(sdState, 1<<20, 1<<20, 1000) // it may still store something
	}
	d.set(sdClock, 1<<24)
	d.wait(sdClock, 7<<24, 0, 100)
	cardPower(false)
	cardVoltage(false)
	delayMicros(off)
	cardPower(true)
	delayMicros(10000)
	d.low = false
}

// The Pi 5 has the lines of both in its always-on bank, the Pi 4 asks the
// firmware.
func cardPower(on bool) {
	if board == pi5 {
		setAlwaysOn(4, on)
	} else {
		expander(6, on)
	}
}

func cardVoltage(low bool) {
	if board == pi5 {
		setAlwaysOn(3, low)
	} else {
		expander(4, low)
	}
}

// park leaves the card at 3.3 V for the firmware, which starts next.
func (d *sdCard) park() {
	if d.base != 0 && d.low {
		if dying == 0 {
			acquire(&drives.turn) // and nobody gets it again
		}
		d.cycle(20000)
	}
}

// modes says what the board allows. The Pi 5's device tree overrides its host.
func (d *sdCard) modes() sdhci.Modes {
	if d.slow {
		return 0
	}
	modes := sdhci.LowVoltage
	if board != pi5 {
		modes = sdhci.HostModes(d.reg(sdCanTiming))
	}
	if d.missed >= sdStarts {
		modes &= 1 << sdhci.DDR50
	}
	return modes
}

func (d *sdCard) noUHS(why string) bool {
	d.slow, slowCard.low = true, why
	return false
}

// lower goes to 1.8 V while the clock stands still.
func (d *sdCard) lower() bool {
	if !d.command(11, 0, sdShort) || d.reg(sdResponse)&sdFailed != 0 {
		return d.noUHS("the card refused 1.8 V")
	}
	d.low = true
	delayMicros(1000)
	if d.reg(sdState)>>20&1 != 0 { // the card pulls its lines down
		return d.noUHS("no answer to 1.8 V")
	}
	d.set(sdClock, d.reg(sdClock)&^4)
	cardVoltage(true)
	delayMicros(5000)
	d.set(sdTiming, sdLow)
	delayMicros(10000)
	d.set(sdClock, d.reg(sdClock)|4)
	delayMicros(1000)
	if d.reg(sdTiming)&sdLow == 0 || !d.wait(sdState, 1<<20, 1<<20, 10) {
		return d.noUHS("no signal at 1.8 V")
	}
	return true
}

// speedUp picks the fastest mode at 1.8 V.
func (d *sdCard) speedUp() bool {
	var status [64]byte
	if !d.function(0, &status) {
		return d.noUHS("no list of modes")
	}
	kind := sdhci.Fastest(d.modes(), sdhci.Modes(status[13]))
	if kind == sdhci.Default && d.missed >= sdStarts {
		return d.noUHS(slowCard.low)
	}
	if kind == sdhci.Default {
		return d.noUHS("no mode in common")
	}
	if !d.function(kind, &status) || sdhci.Mode(status[16]&15) != kind {
		return d.noUHS("the card refused its mode")
	}
	d.set(sdClock, d.reg(sdClock)&^4)
	d.mode |= 1 << 2
	d.set(sdControl, d.mode)
	// The host knows how strong its signals have to be on this board.
	at := sdPresets + 2*uintptr(kind)
	strength := d.reg(at&^3) >> (8*(at&3) + 14) & 3
	d.set(sdTiming, sdLow|uint32(kind)<<16|strength<<20)
	if !d.setClock(kind.Hz()) {
		return d.noUHS("no clock")
	}
	d.kind = kind
	can := d.reg(sdCanTiming)
	switch {
	case kind == sdhci.DDR50:
		d.tuned = d.tune() // not every card can, and few need it
	case kind == sdhci.SDR104 || can>>13&1 != 0:
		for range 3 {
			if d.tuned = d.tune(); d.tuned {
				break
			}
		}
		if !d.tuned {
			// Some cards fail now and then, and not after another start.
			if d.missed++; d.missed == sdStarts {
				slowCard.low = "tuning failed"
			}
			return false
		}
	}
	d.period = sdhci.RetunePeriod(can) * frequency()
	return true
}

// tune has the host find the moment to sample the data. The card sends a
// known pattern up to 40 times, which the host compares by itself.
func (d *sdCard) tune() bool {
	d.at = counter()
	d.set(sdControl, d.mode)
	d.set(sdEnable, sdReadable) // nothing else is meaningful meanwhile
	d.set(sdTiming, d.reg(sdTiming)&0xffff0000|sdTuning)
	state := uint32(sdTuning)
	for range 40 {
		if !d.wait(sdState, 1, 0, 50) {
			break
		}
		d.set(sdStatus, 0xffffffff)
		d.set(sdBlock, 1<<16|64)
		d.set(sdArgument, 0)
		barrier()
		d.set(sdCommand, 19<<24|sdShort|sdData|sdRead)
		if !d.wait(sdStatus, sdReadable, sdReadable, 50) {
			break
		}
		if state = d.reg(sdTiming); state&sdTuning == 0 {
			break
		}
		delayMicros(1000)
	}
	ok := state&(sdTuning|sdTuned) == sdTuned
	if !ok {
		d.set(sdTiming, d.reg(sdTiming)&0xffff0000&^(sdTuning|sdTuned))
		d.recover()
	}
	d.set(sdEnable, 0xffffffff)
	d.set(sdStatus, 0xffffffff)
	return ok
}

// drifted says whether it is time to tune again, by the clock or because the
// host asks for it.
func (d *sdCard) drifted() bool {
	age := counter() - d.at
	return d.tuned && (d.period != 0 && age > d.period || age > frequency() && d.reg(sdState)>>3&1 != 0)
}

// fallBack gives up what is most likely to cause errors.
func (d *sdCard) fallBack() bool {
	switch {
	case d.low && d.kind != sdhci.DDR50 && d.missed < sdStarts:
		d.missed, d.spent, slowCard.low = sdStarts, d.errors, "errors at full speed"
	case d.low:
		d.noUHS("errors at 1.8 V")
	case d.dma:
		d.dma, slowCard.dma = false, "errors"
	default:
		return false
	}
	d.notice = true
	d.gone = !d.start()
	return !d.gone
}

// startDMA compares what DMA brings with what the CPU reads.
func (d *sdCard) startDMA() {
	can := d.reg(sdCan)
	if can>>19&1 == 0 {
		slowCard.dma = "the host has none"
		return
	}
	window := sdhci.Direct()
	if board == pi4 {
		window = sdhci.BCM2711(load32(chipRevision))
	}
	memory := frames.Run(1) // the first that is free, below 1 GiB
	bus, ok := window.Map(memory, blockSize)
	if memory == 0 || !ok {
		slowCard.dma = "no memory in reach"
		return
	}
	d.memory, d.bus, d.wide = direct(uintptr(memory)), bus, can>>28&1 != 0
	buffer := bytesOf(d.memory, block.MaxTransfer)
	sample := bytesOf(d.memory+sdSample, block.MaxTransfer)
	got := bytesOf(d.memory+sdCopy, block.MaxTransfer)
	if !d.transfer(0, sample, false) {
		return
	}
	for i := range buffer {
		buffer[i] = ^sample[i]
	}
	d.dma = true
	if !d.attempt(0, got, false) {
		d.dma, slowCard.dma = false, "its test failed"
		d.stop()
	} else if string(got) != string(sample) {
		d.dma, slowCard.dma = false, "its test read other data"
	}
}

// prepareDMA returns how the host finds the descriptors.
func (d *sdCard) prepareDMA(data []byte, write bool) uint32 {
	if write {
		copy(bytesOf(d.memory, uintptr(len(data))), data)
	}
	table := (*[sdhci.TableWords]uint32)(unsafe.Pointer(d.memory + sdTable))
	sdhci.Describe(table[:], d.bus, len(data), d.wide)
	flushData(d.memory, uintptr(len(data)))
	flushData(d.memory+sdTable, unsafe.Sizeof(*table))
	d.set(sdDescriptor, d.bus+sdTable)
	if d.wide {
		d.set(sdDescriptor+4, 0)
		return 3 << 3
	}
	return 2 << 3
}

// watch tells the console about a card that became slower. It runs with the
// kernel's lock.
func (d *sdCard) watch() {
	if !d.notice {
		return
	}
	d.notice = false
	printText("\nSD card: ")
	d.describe()
	if attached == nil && foreground == nil {
		console.Redraw()
	}
}

func (d *sdCard) describe() {
	if d.gone {
		printText("the card does not answer\n")
		return
	}
	printText(d.kind.String())
	printText(", ")
	printNumber(uint64(d.hz) / 1000000)
	printText(" MHz, ")
	if !d.dma {
		printText("no ")
	}
	printText("DMA")
	if slowCard.dma != "" {
		printText(" (")
		printText(slowCard.dma)
		put(')')
	}
	if slowCard.low != "" {
		printText(", not faster: ")
		printText(slowCard.low)
	}
	if d.errors != 0 {
		printText(", errors ")
		printNumber(d.errors)
	}
	put('\n')
}

// details are for a report about a board.
func (d *sdCard) details() {
	printText("host ")
	printHex(uint64(d.reg(sdCanTiming))<<32 | uint64(d.reg(sdCan)))
	printText(", timing ")
	printHex(uint64(d.reg(sdTiming)))
	printText(", clock ")
	printNumber(uint64(d.clock) / 1000000)
	printText(" MHz")
	if d.missed != 0 {
		printText(", missed ")
		printNumber(uint64(d.missed))
	}
	if board == pi4 && d.memory != 0 {
		printText(", chip ")
		printHex(uint64(load32(chipRevision)))
	}
	put('\n')
}
