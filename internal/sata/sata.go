// Package sata knows the disks behind a SATA connector: how they start, what
// they say about themselves, and what to do when one fails. The kernel's driver
// for the controller is a Port.
package sata

import "github.com/adrianliechti/capybara/internal/block"

// A Port is one connector. It runs one command at a time.
type Port interface {
	// Reset starts a reset of the link and of the device, which then has to
	// show up again.
	Reset()
	// Linked tells whether something is connected and speaks SATA.
	Linked() bool
	// Kind returns the signature of the device, or zero while it is busy, as a
	// disk is that starts to turn.
	Kind() uint32
	// Run returns when the command has ended, in one of the ways below. For an
	// error, it has the port accept commands again.
	Run(c Command, data []byte) Status
	Release(ignore bool) // nobody uses the port. It may ignore what is there.
	Milliseconds() uint64
	Wait() // for a moment
}

const diskKind = 0x00000101 // a CD drive has another signature

type Command struct {
	Code    byte
	Sector  uint64
	Count   uint16
	Write   bool
	Seconds uint64 // until it has failed
}

const (
	identify  = 0xec
	readDMA   = 0x25 // with 48 bits for the sector
	writeDMA  = 0x35
	emptyIt   = 0xea // the cache
	standby   = 0xe0
	fisLength = 20
)

// Encode writes the frame that brings the command to the device.
func (c *Command) Encode(b *[fisLength]byte) {
	*b = [fisLength]byte{
		0x27, 0x80, c.Code, 0,
		byte(c.Sector), byte(c.Sector >> 8), byte(c.Sector >> 16), 0x40,
		byte(c.Sector >> 24), byte(c.Sector >> 32), byte(c.Sector >> 40), 0,
		byte(c.Count), byte(c.Count >> 8), 0, 0,
	}
}

// Status is how a command ended. The device can say why it refused one, with
// the bits of its error register.
type Status uint16

const (
	Done    Status = 0
	Refused Status = 0x100 // with the bits in the lower byte
	Broken  Status = 0x200 // an error between the two
	Silent  Status = 0x400 // no answer in time

	unreadable = 0x40
	notFound   = 0x10
)

// Disk is what a port has once a device shows up there. The caller has it do
// one thing at a time, on any CPU.
type Disk struct {
	Name [40]byte // model, with spaces

	port    Port
	since   uint64 // when the last reset was, or when a ready disk was last there
	resets  int
	problem problem
	other   bool // no disk
	gone    bool
	ready   bool
	first   uint64 // sector of the part that is in use
	total   uint64 // sectors
	buffer  [block.SectorSize]byte
}

// Why a disk cannot be used.
type problem byte

const (
	none problem = iota
	silent
	lost
	otherSectors
	old
	locked
)

// Problem tells why the disk cannot be used, or nothing.
func (k *Disk) Problem() string {
	switch k.problem {
	case silent:
		return "it does not answer"
	case lost:
		return "it does not answer any more"
	case otherSectors:
		return "it does not have sectors of 512 bytes"
	case old:
		return "it is too old, without addresses of 48 bits"
	case locked:
		return "it is locked with a password"
	}
	return ""
}

const (
	linkTime  = 2000  // milliseconds for a device to show up after a reset
	startTime = 30000 // and for a disk to turn
)

// Open takes a port with a device that the caller has just reset. Start has to
// follow.
func (k *Disk) Open(p Port) { *k = Disk{port: p, since: p.Milliseconds()} }

func (k *Disk) Close() {
	k.port.Release(k.other)
	k.port = nil
}

// Gone tells that nothing is connected any more, or no disk.
func (k *Disk) Gone() bool { return k.port == nil || k.gone }

func (k *Disk) Ready() bool   { return k.ready && !k.Gone() }
func (k *Disk) Model() []byte { return k.Name[:] }

// Start gets to know the disk. It returns false for one that cannot be used,
// with a problem, or for one that needs more time. After that, it finds out
// whether the disk is still there.
func (k *Disk) Start() bool {
	if k.Gone() {
		return false
	}
	if k.ready || k.problem != none {
		if now := k.port.Milliseconds(); k.port.Linked() {
			k.since = now
		} else if now-k.since > linkTime {
			k.gone = true
		}
		return k.problem == none && !k.gone
	}
	kind := k.port.Kind()
	switch waited := k.port.Milliseconds() - k.since; {
	case !k.port.Linked():
		k.gone = waited > linkTime
		return false
	case kind == 0:
		if waited > startTime {
			k.retry()
		}
		return false
	case kind != diskKind:
		k.other, k.gone = true, true
		return false
	}
	b := k.buffer[:]
	if k.port.Run(Command{Code: identify, Seconds: 10}, b) != Done {
		k.retry()
		return false
	}
	k.problem = k.meet(b)
	k.ready = k.problem == none
	return k.ready
}

// retry resets a disk that does not start, but not for good.
func (k *Disk) retry() {
	if k.resets++; k.resets == 3 {
		k.problem = silent
		return
	}
	k.port.Reset()
	k.since = k.port.Milliseconds()
}

// meet reads what the disk says about itself, in words of 16 bits.
func (k *Disk) meet(b []byte) problem {
	word := func(i int) uint64 { return uint64(b[2*i]) | uint64(b[2*i+1])<<8 }
	for i := range k.Name {
		c := b[2*27+i^1]
		if c < ' ' || c >= 127 {
			c = ' '
		}
		k.Name[i] = c
	}
	switch {
	case word(83)>>14 != 1 || word(83)>>10&1 == 0:
		return old
	case word(106)>>14 == 1 && word(106)>>12&1 != 0 && word(117)|word(118)<<16 != block.SectorSize/2:
		return otherSectors
	case word(128)&4 != 0:
		return locked
	}
	if k.total = word(100) | word(101)<<16 | word(102)<<32 | word(103)<<48; k.total == 0 {
		return old
	}
	return none
}

// Narrow leaves out what is before a sector.
func (k *Disk) Narrow(first uint64) { k.first = first }

func (k *Disk) Sectors() uint64 { return k.total - k.first }
func (k *Disk) ReadOnly() bool  { return false }

func (k *Disk) Read(sector uint64, dst []byte) bool {
	return block.Valid(k.Sectors(), sector, len(dst)) && k.move(readDMA, k.first+sector, dst)
}

func (k *Disk) Write(sector uint64, src []byte) bool {
	return block.Valid(k.Sectors(), sector, len(src)) && k.move(writeDMA, k.first+sector, src)
}

// Size and Whole also have what Narrow leaves out.
func (k *Disk) Size() uint64 { return k.total }

func (k *Disk) Whole(sector uint64, data []byte, write bool) bool {
	code := byte(readDMA)
	if write {
		code = writeDMA
	}
	return block.Valid(k.total, sector, len(data)) && k.move(code, sector, data)
}

// Flush empties the disk's cache, which can have many megabytes.
func (k *Disk) Flush() bool {
	return k.run(Command{Code: emptyIt, Seconds: 60}, nil)
}

// Park prepares the disk for the end of its power.
func (k *Disk) Park() {
	if k.Flush() {
		k.port.Run(Command{Code: standby, Seconds: 10}, nil)
	}
}

func (k *Disk) move(code byte, sector uint64, data []byte) bool {
	return k.run(Command{
		Code: code, Sector: sector, Count: uint16(len(data) / block.SectorSize),
		Write: code == writeDMA, Seconds: 30,
	}, data)
}

// run repeats a command that may work the next time. A sector that the disk
// cannot read is not worth it, because the disk has tried hard by itself. A
// second try to empty the cache could hide what the first one lost.
func (k *Disk) run(c Command, data []byte) bool {
	for try := 0; try < 3 && k.ready && k.problem == none && !k.gone; try++ {
		status := k.port.Run(c, data)
		if status == Done {
			return true
		}
		if status&Refused != 0 {
			if c.Code == emptyIt || status&(unreadable|notFound) != 0 {
				break
			}
			continue
		}
		if status == Silent && try == 1 || !k.recover() {
			if !k.gone {
				k.problem = lost
			}
			break
		}
		if status == Silent {
			c.Seconds = min(c.Seconds, 10) // it has had its time
		}
	}
	return false
}

// recover resets a disk that has worked, and waits until it does so again.
func (k *Disk) recover() bool {
	k.port.Reset()
	for start := k.port.Milliseconds(); ; k.port.Wait() {
		waited := k.port.Milliseconds() - start
		if k.port.Linked() {
			if k.port.Kind() == diskKind {
				k.since = start + waited
				return true
			}
			if waited > startTime {
				return false
			}
		} else if waited > linkTime {
			k.gone = true
			return false
		}
	}
}
