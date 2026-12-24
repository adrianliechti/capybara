//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/sata"
)

// SATA disks behind controllers that follow AHCI, one request at a time for
// each. The controller stays as the firmware has set it up, and only its ports
// start again. What a disk does is in internal/sata.
const (
	maxUnits = usbUnits + 5

	ahciPorts  = 16
	ahciMemory = blockSize / ahciPorts // for each: the lists below and a buffer
	ahciFIS    = 0x400                 // what the disk sends
	ahciTable  = 0x800                 // the command
	ahciBuffer = 0x10000

	// Registers of a port.
	portList      = 0x00
	portFIS       = 0x08
	portInterrupt = 0x10
	portEnable    = 0x14
	portCommand   = 0x18
	portTask      = 0x20
	portSignature = 0x24
	portStatus    = 0x28
	portControl   = 0x2c
	portError     = 0x30
	portIssue     = 0x38

	// Bits of its command register.
	portStart     = 1 << 0
	portSpin      = 1<<1 | 1<<2 // and power
	portReceive   = 1 << 4
	portReceives  = 1 << 14
	portRuns      = 1 << 15
	portActive    = 1 << 28 // no sleep of the link
	portStates    = 0xf << 28
	portRefused   = 1 << 30 // interrupts
	portFailed    = 1<<29 | 1<<28 | 1<<27 | 1<<24 | 1<<4
	portNotReady  = 0x88
	portConnected = 3
)

type ahciPort struct {
	base   uintptr // of its registers
	memory uintptr
	disk   sata.Disk
	taken  bool // by a unit
	ignore bool // what is there is no disk
}

type ahciState struct {
	ports  [ahciPorts]ahciPort
	count  int
	memory uint64
	next   uint64
}

var ahci ahciState

func (a *ahciState) found() bool {
	for i := range a.ports {
		if p := &a.ports[i]; p.taken && !p.disk.Gone() {
			return true
		}
	}
	return false
}

func usesSATA() bool { return mainUnit >= usbUnits }

func startSATA() {
	for _, d := range pciDevices() {
		// Intel's controllers have the class RAID if the firmware's setup says
		// so. They work the same, but can hide NVMe drives.
		raid := d.class() == pciRAID && d.vendor() == 0x8086
		switch {
		case raid && d.read(0x20)&7 == 4:
			printText("NVMe drives may be behind Intel VMD, which is not supported. Turn it off in the firmware's setup.\n")
		case raid || d.class() == pciSATA:
			if msg := startAHCI(d, raid); msg != "" {
				printText("SATA controller: ")
				printText(msg)
				put('\n')
			}
		case d.class()>>8 == pciIDE:
			printText("SATA disks may be behind an IDE controller, which is not supported. Choose AHCI in the firmware's setup.\n")
		}
	}
}

func startAHCI(d pciDevice, raid bool) string {
	base := d.openAt(0x24, 0x1100)
	if base == 0 {
		return "no address for its registers"
	}
	// The firmware can still use it, and lets go if it is asked to.
	if load32(base+0x24)&1 != 0 && load32(base+0x28)&1 != 0 {
		store32(base+0x28, load32(base+0x28)|2)
		if !waitBits(base+0x28, 1, 0, 25000) {
			waitBits(base+0x28, 1<<4|1, 0, 2000000)
		}
	}
	store32(base+4, load32(base+4)&^2|1<<31) // no interrupts
	can, ports, version := load32(base), load32(base+0xc), load32(base+0x10)
	if load32(base+4)>>31 == 0 || version>>16 > 1 || version == 0 || ports == 0 {
		return "it does not follow AHCI"
	}
	if raid && load32(base+0xa4)&1 != 0 && load32(base+0xa4) != 0xffffffff && load32(base+0x800)&7 != 0 {
		printText("An NVMe drive is hidden behind the SATA controller. Choose AHCI instead of RAID in the firmware's setup.\n")
	}
	if ahci.memory == 0 {
		// The first free block is below 4 GiB, which some controllers need.
		if ahci.memory = frames.Run(1); ahci.memory == 0 {
			return "no memory"
		}
		clear(physicalMemory(ahci.memory, blockSize))
	}
	if can>>31 == 0 && ahci.memory>>32 != 0 {
		return "it needs memory below 4 GiB"
	}
	for i := range uintptr(32) {
		if ports>>i&1 == 0 {
			continue
		}
		if ahci.count == ahciPorts {
			return "it has too many ports"
		}
		p := &ahci.ports[ahci.count]
		p.base = base + 0x100 + i*0x80
		p.memory = direct(uintptr(ahci.memory)) + uintptr(ahci.count)*ahciMemory
		ahci.count++
		p.start()
	}
	return ""
}

func (p *ahciPort) read(reg uintptr) uint32         { return load32(p.base + reg) }
func (p *ahciPort) write(reg uintptr, value uint32) { store32(p.base+reg, value) }

func (p *ahciPort) address(reg uintptr, addr uintptr) {
	p.write(reg, uint32(addr-directMap))
	p.write(reg+4, uint32((addr-directMap)>>32))
}

// start leaves alone what the firmware has found, and has the others look.
func (p *ahciPort) start() {
	p.write(portEnable, 0)
	p.stop()
	p.address(portList, p.memory)
	p.address(portFIS, p.memory+ahciFIS)
	p.write(portCommand, p.read(portCommand)&^portStates|portActive|portSpin)
	if !p.Linked() {
		p.Reset()
	}
}

// stop ends all commands, and then what the port receives.
func (p *ahciPort) stop() {
	p.halt()
	p.write(portCommand, p.read(portCommand)&^portReceive)
	waitBits(p.base+portCommand, portReceives, 0, 500000)
}

func (p *ahciPort) halt() {
	p.write(portCommand, p.read(portCommand)&^portStart)
	waitBits(p.base+portCommand, portRuns, 0, 500000)
}

func (p *ahciPort) Reset() {
	p.halt()
	p.write(portCommand, p.read(portCommand)|portReceive)
	control := p.read(portControl)&^0xfff | 0x300 // any speed, and no sleep
	p.write(portControl, control|1)
	delayUS(2000)
	p.write(portControl, control)
	p.write(portError, 0xffffffff)
	p.write(portInterrupt, 0xffffffff)
}

func (p *ahciPort) Linked() bool { return p.read(portStatus)&15 == portConnected }

func (p *ahciPort) Kind() uint32 {
	kind := p.read(portSignature)
	if p.read(portTask)&portNotReady != 0 || kind == 0xffffffff {
		return 0
	}
	return kind
}

func (p *ahciPort) Release(ignore bool) {
	p.stop()
	p.taken, p.ignore = false, ignore
}

func (*ahciPort) Milliseconds() uint64 { return milliseconds() }
func (*ahciPort) Wait()                { delayUS(1000) }

func (p *ahciPort) Run(c sata.Command, data []byte) sata.Status {
	buffer := bytesOf(p.memory+ahciBuffer, block.MaxTransfer)
	flags := uint32(5) // words of the frame
	if c.Write {
		flags |= 1 << 6
		copy(buffer, data)
	}
	table := p.memory + ahciTable
	c.Encode((*[20]byte)(unsafe.Pointer(table)))
	if len(data) != 0 {
		flags |= 1 << 16
		at := p.memory + ahciBuffer - directMap
		*(*[4]uint32)(unsafe.Pointer(table + 0x80)) = [4]uint32{uint32(at), uint32(at >> 32), 0, uint32(len(data) - 1)}
	}
	table -= directMap
	*(*[4]uint32)(unsafe.Pointer(p.memory)) = [4]uint32{flags, 0, uint32(table), uint32(table >> 32)}
	p.write(portError, 0xffffffff)
	p.write(portInterrupt, 0xffffffff)
	if p.read(portCommand)&portStart == 0 {
		p.write(portCommand, p.read(portCommand)|portStart)
	}
	barrier()
	p.write(portIssue, 1)
	for start := counter(); ; serve() {
		busy := p.read(portIssue)&1 != 0
		problems := p.read(portInterrupt) & (portRefused | portFailed)
		status := sata.Done
		switch {
		case problems&portRefused != 0:
			status = sata.Refused | sata.Status(p.read(portTask)>>8&0xff)
		case problems != 0 || !p.Linked():
			status = sata.Broken
		case !busy:
			barrier()
			if !c.Write {
				copy(data, buffer)
			}
			return sata.Done
		case counter()-start > c.Seconds*frequency():
			status = sata.Silent
		default:
			continue
		}
		p.halt()
		if status&sata.Refused != 0 && p.read(portTask)&portNotReady != 0 {
			status = sata.Broken // only a reset helps
		}
		return status
	}
}

// takeSATA has units for what is connected.
func takeSATA() {
	for i := range ahci.ports[:ahci.count] {
		p := &ahci.ports[i]
		linked := p.Linked()
		if p.ignore = p.ignore && linked; p.taken || p.ignore || !linked {
			continue
		}
		for j := usbUnits; j < len(units); j++ {
			if u := &units[j]; u.Device == nil {
				p.taken = true
				p.Reset()
				p.disk.Open(p)
				u.disk, u.Device, u.slow = &p.disk, &p.disk, true
				break
			}
		}
		p.ignore = !p.taken // there are too many
	}
}

func findSATADisk() bool {
	return ahci.count != 0 && findMain(usbUnits, len(units), 300, takeSATA)
}

// share returns what the CPUs take turns with.
func (u *unit) share() *sharedDisk {
	if u.main {
		return &drives
	}
	return &u.sharedDisk
}

// pollSATA runs on CPU 0. Others can have the kernel while it waits for disks.
func pollSATA(now uint64) {
	if ahci.count == 0 || now < ahci.next {
		return
	}
	letGo()
	takeSATA()
	takeBack()
	for i := usbUnits; i < len(units); i++ {
		// A disk that is busy is there, or its request finds out.
		if u := &units[i]; u.Device != nil && !u.share().busy {
			u.share().begin()
			u.disk.Start()
			u.share().end()
		}
	}
	ahci.next = counter() + frequency()/2
	if pollUnits() {
		redraw()
	}
}

// parkSATA prepares the disks for the end of their power. After a crash nobody
// touches them.
func parkSATA() {
	for i := range units {
		u := &units[i]
		if disk, ok := u.Device.(*sata.Disk); ok && disk.Ready() && dying == 0 {
			u.share().begin()
			disk.Park()
			u.share().end()
		}
	}
}
