//go:build baremetal

package main

import "unsafe"

// The Ethernet controller of the Raspberry Pi 5, a Cadence GEM in RP1. The
// CPUs and the controller see each other through PCIe windows. Its interrupts
// would come as messages through two more controllers, so CPU 0 looks at the
// rings instead, see pollDevices.
const (
	gemSlots = 512
	gemIn    = ringMemory
	gemOut   = ringMemory + 0x2000
	gemEmpty = ringMemory + 0x4000

	gemControl  = 0x00
	gemConfig   = 0x04
	gemState    = 0x08
	gemDMA      = 0x10
	gemTxStatus = 0x14
	gemRxQueue  = 0x18
	gemTxQueue  = 0x1c
	gemRxStatus = 0x20
	gemDisable  = 0x2c
	gemPHY      = 0x34
	gemPipes    = 0x54
	gemAddress  = 0x88
	gemLosses   = 0x184

	gemUsed = 1 << 31
	gemWrap = 1 << 30
)

// gemEntry is a descriptor with a 64-bit address.
type gemEntry struct{ address, status, high, _ uint32 }

// Both descriptor rings and all buffers must fit their reserved areas.
var _ [gemOut - gemIn - gemSlots*unsafe.Sizeof(gemEntry{})]byte
var _ [gemEmpty - gemOut - gemSlots*unsafe.Sizeof(gemEntry{})]byte
var _ [blockSize/2 - gemSlots*etherBuffer]byte

type gem struct {
	base, bus uintptr // of the registers, and what a device adds to addresses
	rx, tx    *[gemSlots]gemEntry
	in        uint32
	out, sent uint32
	last      uint64 // when a frame came
	losses    [len(gemLoss)]uint32
}

// gemLoss names what the controller counts from gemLosses on.
var gemLoss = [...]string{"too short", "too long", "jabber", "damaged", "wrong length", "bad symbol", "misaligned", "no buffer", "overrun"}

var pi5NIC gem

func (d *gem) read(at uintptr) uint32         { return load32(d.base + at) }
func (d *gem) write(at uintptr, value uint32) { store32(d.base+at, value) }

func loadEntry(p *uint32) uint32     { return load32(uintptr(unsafe.Pointer(p))) }
func storeEntry(p *uint32, v uint32) { store32(uintptr(unsafe.Pointer(p)), v) }

func (d *gem) init(base, bus uintptr) string {
	d.base, d.bus = base, bus
	design := d.read(0x294)
	if design == 0xffffffff || design>>23&1 == 0 {
		return "no Ethernet controller"
	}
	address, ok := boardMAC()
	if !ok {
		return "the firmware does not tell the Ethernet address"
	}
	d.write(gemDisable, 0xffffffff)
	d.write(gemControl, d.read(gemControl)|1<<10)
	for start := counter(); d.read(gemTxStatus)>>3&1 != 0; {
		if counter()-start > frequency()/20 {
			return "the Ethernet controller does not stop"
		}
	}
	d.write(gemControl, 1<<4) // management of the PHY only
	d.write(gemTxStatus, 0x1ff)
	d.write(gemRxStatus, 0xf)
	width := uint32(0)
	switch d.read(0x280) >> 25 & 7 {
	case 2:
		width = 1
	case 4:
		width = 2
	}
	// Drop the checksums of frames. MDIO gets 200 MHz divided by 96.
	d.write(gemConfig, 1<<17|5<<18|width<<21)
	d.write(0x0c, 1) // RGMII
	d.write(gemAddress, uint32(address[0])|uint32(address[1])<<8|uint32(address[2])<<16|uint32(address[3])<<24)
	d.write(gemAddress+4, uint32(address[4])|uint32(address[5])<<8)

	d.rx = (*[gemSlots]gemEntry)(unsafe.Pointer(direct(gemIn)))
	d.tx = (*[gemSlots]gemEntry)(unsafe.Pointer(direct(gemOut)))
	for i := range uint32(gemSlots) {
		in, out := bus+etherFrame(etherIn, i), bus+etherFrame(etherOut, i)
		wrapIn, wrapOut := uint32(0), uint32(0)
		if i == gemSlots-1 {
			wrapIn, wrapOut = 2, gemWrap
		}
		d.rx[i] = gemEntry{address: uint32(in) | wrapIn, high: uint32(in >> 32)}
		d.tx[i] = gemEntry{address: uint32(out), status: gemUsed | wrapOut, high: uint32(out >> 32)}
	}
	// Queues that are not in use get a descriptor of the CPUs.
	empty := (*gemEntry)(unsafe.Pointer(direct(gemEmpty)))
	*empty = gemEntry{address: 3, status: gemUsed | gemWrap}
	barrier()
	d.write(gemDMA, 1<<30|(etherBuffer/64)<<16|1<<10|3<<8|16)
	// Allow eight transfers each way at once, as Linux does, because PCIe
	// takes a while to answer.
	d.write(gemPipes, 1<<16|8<<8|8)
	d.write(gemRxQueue, uint32(bus+gemIn))
	d.write(gemTxQueue, uint32(bus+gemOut))
	d.write(0x4d4, uint32((bus+gemIn)>>32))
	d.write(0x4c8, uint32((bus+gemOut)>>32))
	for i := uintptr(1); i < 8; i++ {
		if design>>i&1 != 0 {
			d.write(0x440+4*(i-1), uint32(bus+gemEmpty))
			d.write(0x480+4*(i-1), uint32(bus+gemEmpty))
		}
	}

	if msg := cable.start(d); msg != "" {
		return msg
	}
	if msg := attach(d, address); msg != "" {
		return msg
	}
	// Leave room for ACKs and short frames between LAN data bursts.
	lan.LocalTCPBudget = gemSlots << 10
	waitForAddress(5)
	return ""
}

func (d *gem) idle() bool {
	for start := counter(); d.read(gemState)>>2&1 == 0; {
		if counter()-start > frequency()/100 {
			return false
		}
	}
	return true
}

func (d *gem) mdio(write bool, reg, value uint32) (uint32, bool) {
	operation := uint32(2)
	if write {
		operation = 1
	}
	if !d.idle() {
		return 0, false
	}
	d.write(gemPHY, 1<<30|operation<<28|1<<23|reg<<18|2<<16|value)
	if !d.idle() {
		return 0, false
	}
	return d.read(gemPHY) & 0xffff, true
}

func (d *gem) setSpeed(mbps uint32, full bool) {
	mode := d.read(gemConfig) &^ (1<<10 | 3)
	if mbps == 1000 {
		mode |= 1 << 10
	} else if mbps == 100 {
		mode |= 1
	}
	if full {
		mode |= 2
	}
	d.write(gemConfig, mode)
	d.write(gemControl, 1<<4|1<<3|1<<2)
}

// collect counts the frames that the controller is done with.
func (d *gem) collect() {
	for d.sent != d.out && loadEntry(&d.tx[d.sent%gemSlots].status)&gemUsed != 0 {
		d.sent++
	}
}

func (*gem) flush() {} // every send starts transmission

func (d *gem) Send(frame []byte) bool {
	if !cable.up || len(frame) > etherLargest {
		return false
	}
	for start := counter(); d.out-d.sent >= gemSlots-1; d.collect() {
		if counter()-start > frequency()/100 {
			return false
		}
	}
	slot := d.out % gemSlots
	status := outgoing(slot, 0, frame) | 1<<15 // the whole frame
	if slot == gemSlots-1 {
		status |= gemWrap
	}
	barrier()
	storeEntry(&d.tx[slot].status, status)
	d.out++
	barrier()
	d.write(gemControl, 1<<4|1<<3|1<<2|1<<9)
	return true
}

func (d *gem) acknowledge() {}

// countLosses adds what the controller has counted, which it then forgets.
func (d *gem) countLosses() {
	for i := range d.losses {
		d.losses[i] += d.read(gemLosses + 4*uintptr(i))
	}
}

func (d *gem) printLink() {
	cable.printSpeed()
	d.countLosses()
	lost := false
	for i, n := range d.losses {
		if n == 0 {
			continue
		}
		if lost {
			printText(", ")
		} else {
			printText("lost  ")
		}
		lost = true
		printNumber(uint64(n))
		put(' ')
		printText(gemLoss[i])
	}
	if lost {
		put('\n')
	}
}

// filter has the controller take all frames as soon as a guest has a MAC of
// its own, as Linux does. It compares with four addresses at most, and a
// switch hardly sends it anything that is for others.
func (d *gem) filter() {
	mode := d.read(gemConfig) &^ (1 << 4)
	if lan.Hosts() > 1 {
		mode |= 1 << 4
	}
	d.write(gemConfig, mode)
}

func (d *gem) receive() bool {
	if thisCPU().index != 0 {
		return false
	}
	cable.watch()
	if d.sent != d.out {
		// A start that comes while the controller finishes is lost.
		if d.collect(); d.sent != d.out && d.read(gemTxStatus)>>3&1 == 0 {
			d.write(gemControl, 1<<4|1<<3|1<<2|1<<9)
		}
	}
	received := false
	// A single poll can find several full TCP windows queued. Drain
	// up to half the ring, then let the scheduler run other work.
	for range gemSlots / 2 {
		slot := d.in % gemSlots
		entry := &d.rx[slot]
		address := loadEntry(&entry.address)
		if address&1 == 0 {
			break
		}
		barrier()
		status := loadEntry(&entry.status)
		size := uintptr(status & 0x1fff)
		if status>>14&3 == 3 && size >= 14 && size <= etherLargest {
			at := direct(etherFrame(etherIn, slot))
			flushData(at, size)
			lan.Input(bytesOf(at, size))
		}
		storeEntry(&entry.status, 0)
		barrier()
		storeEntry(&entry.address, address&^1)
		d.in++
		received = true
	}
	if received {
		d.last = counter()
	}
	return received
}
