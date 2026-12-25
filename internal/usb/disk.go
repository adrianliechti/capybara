package usb

import "github.com/adrianliechti/capybara/internal/block"

// Disk is a stick or a drive in an enclosure. It takes SCSI commands over the
// bulk-only transport: a wrapper with the command, then its data, then a wrapper
// with the status. The caller has it do one thing at a time, on any CPU.
type Disk struct {
	Name [24]byte // vendor and model, with spaces

	device   *Device
	problem  problem
	tag      uint32
	first    uint64 // sector of the part that is in use
	total    uint64 // in units of block.SectorSize
	logical  uint64 // bytes per SCSI sector
	readOnly bool
	patience int  // seconds until a transfer has failed
	greeted  bool // it has told its name
	ready    bool
	uncached bool // see Flush
	noRest   bool // it miscounts the bytes that are missing

	sense   uint32     // key, code and qualifier of the last refusal
	partial [4096]byte // one logical sector for unaligned requests
	buffer  [192]byte
	wrapper [31]byte
	port    [4]byte
}

// Why a disk cannot be used.
type problem byte

const (
	none problem = iota
	onlyUAS
	silent
	otherKind
	noSize
	otherSectors
)

// Problem tells why the disk cannot be used, or nothing.
func (k *Disk) Problem() string {
	switch k.problem {
	case onlyUAS:
		return "it only knows the protocol UAS, which is not supported"
	case silent:
		return "it does not answer"
	case otherKind:
		return "it is something else than a disk"
	case noSize:
		return "it does not tell its size"
	case otherSectors:
		return "it has an unsupported sector size"
	}
	return ""
}

// How a command ended. The first three are in the wrapper with the status.
const (
	passed  = 0
	refused = 1 // the disk can say why
	broken  = 2 // the two do not understand each other any more
	delayed = 3 // it may work the next time
)

// Keys of a refusal, and codes.
const (
	recovered = 1
	notReady  = 2
	attention = 6

	starting = 0x04
	changed  = 0x28
	empty    = 0x3a
)

func dword(b []byte) uint32 { return uint32(word(b)) | uint32(word(b[2:]))<<16 }

func putDword(b []byte, v uint32) {
	b[0], b[1], b[2], b[3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
}

// bigEndian is how SCSI has its numbers.
func bigEndian(b []byte) (v uint64) {
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v
}

// NextDisk returns a disk that nobody has opened yet, or nil.
func (b *Bus) NextDisk() *Device {
	for i := range b.devices {
		if d := &b.devices[i]; d.kind == storage && !d.held && !d.Gone {
			return d
		}
	}
	return nil
}

// Open reserves the device. It stays, although useless, when it is gone, until
// Close. Start has to follow.
func (k *Disk) Open(d *Device) {
	*k = Disk{device: d, patience: 5}
	d.held = true
}

func (k *Disk) Close() {
	k.device.held = false
	k.device = nil
}

// Gone tells that the disk was pulled, or has failed so badly that it has to
// start from the beginning, like one that was plugged in.
func (k *Disk) Gone() bool { return k.device == nil || k.device.Gone }

// Model returns the name.
func (k *Disk) Model() []byte { return k.Name[:] }

// Ready tells whether the disk can be used.
func (k *Disk) Ready() bool { return k.ready && !k.Gone() }

// Start gets to know the disk. It returns false for one that cannot be used,
// with a problem, or for one that needs more time. A drive takes many seconds to
// turn, and a reader for cards may have none.
func (k *Disk) Start() bool {
	b := k.buffer[:]
	switch {
	case k.ready || k.problem != none || k.Gone():
		return k.ready
	case k.device.Out.Packet == 0:
		k.problem = onlyUAS
		return false
	case !k.greeted:
		if !k.command([16]byte{0x12, 4: 36}, b[:36], true, 36) { // INQUIRY
			k.problem = silent
			return false
		}
		copy(k.Name[:], b[8:32])
		for i, c := range k.Name {
			if c < ' ' || c >= 127 {
				k.Name[i] = ' '
			}
		}
		if b[0]&0x1f != 0 {
			k.problem = otherKind
			return false
		}
		k.greeted = true
	}
	if !k.command([16]byte{}, nil, false, 0) { // TEST UNIT READY
		k.turn()
		return false
	}
	if !k.command([16]byte{0x25}, b[:8], true, 8) { // READ CAPACITY(10)
		return false
	}
	last, size := bigEndian(b[:4]), bigEndian(b[4:8])
	if last == 0xffffffff {
		if !k.command([16]byte{0x9e, 0x10, 13: 32}, b[:32], true, 12) { // READ CAPACITY(16)
			k.problem = noSize
			return false
		}
		last, size = bigEndian(b[:8]), bigEndian(b[8:12])
	}
	if size < block.SectorSize || size > uint64(len(k.partial)) || size&(size-1) != 0 {
		k.problem = otherSectors
		return false
	}
	if last >= ^uint64(0)/size {
		k.problem = noSize
		return false
	}
	k.logical = size
	k.total = (last + 1) * (size / block.SectorSize)
	// MODE SENSE(6) of all pages, like Linux. Many a stick refuses this.
	clear(b)
	mode := k.command([16]byte{0x1a, 2: 0x3f, 4: byte(len(b))}, b, true, 3)
	k.readOnly = mode && b[2]>>7 != 0
	cached := mode && writeCache(b)
	if !k.readOnly && !k.flush() {
		// Only an unsupported opcode is evidence that a stick has no
		// synchronization command. A real I/O failure, or an advertised
		// write-back cache that cannot be flushed, must not bypass barriers.
		k.uncached = !cached && k.sense == 5<<16|0x20<<8
		k.readOnly = !k.uncached
	}
	k.patience = 30
	k.ready = !k.Gone()
	return k.ready
}

// MODE SENSE(6), caching page 8. Skip the block descriptors and
// variable-length mode pages, including subpages.
func writeCache(b []byte) bool {
	end := min(len(b), int(b[0])+1)
	for i := 4 + int(b[3]); i+2 <= end; {
		n := int(b[i+1]) + 2
		if b[i]&0x40 != 0 {
			if end-i < 4 {
				break
			}
			n = 4 + int(bigEndian(b[i+2:i+4]))
		} else if b[i]&0x3f == 8 && n >= 3 && i+3 <= end {
			return b[i+2]&4 != 0
		}
		i += n
	}
	return false
}

// turn has a drive start that waits for a command to do so.
func (k *Disk) turn() {
	if k.sense == notReady<<16|starting<<8|2 {
		k.command([16]byte{0x1b, 1, 4: 1}, nil, false, 0) // START STOP UNIT, without waiting
	}
}

// Narrow leaves out what is before a sector.
func (k *Disk) Narrow(first uint64) { k.first = first }

func (k *Disk) Sectors() uint64           { return k.total - k.first }
func (k *Disk) ReadOnly() bool            { return k.readOnly }
func (k *Disk) LogicalSectorSize() uint64 { return k.logical }

func (k *Disk) Read(sector uint64, dst []byte) bool {
	return block.Valid(k.Sectors(), sector, len(dst)) && k.move(0x28, k.first+sector, dst)
}

func (k *Disk) Write(sector uint64, src []byte) bool {
	return !k.readOnly && block.Valid(k.Sectors(), sector, len(src)) && k.move(0x2a, k.first+sector, src)
}

// Flush empties the disk's cache. Most sticks do not know the command, and are
// taken to have no cache, as Linux does: what they have answered is written.
func (k *Disk) Flush() bool {
	return !k.readOnly && !k.Gone() && (k.uncached || k.flush())
}

func (k *Disk) flush() bool {
	k.patience *= 2
	ok := k.command([16]byte{0x35}, nil, false, 0) // SYNCHRONIZE CACHE(10)
	k.patience /= 2
	return ok
}

// Size and Whole also have what Narrow leaves out.
func (k *Disk) Size() uint64 { return k.total }

func (k *Disk) Whole(sector uint64, data []byte, write bool) bool {
	op := byte(0x28)
	if write {
		op = 0x2a
	}
	return !(write && k.readOnly) && block.Valid(k.total, sector, len(data)) && k.move(op, sector, data)
}

// The block interface counts in 512 bytes. SCSI counts in logical sectors.
// Only the two partial edges need a scratch sector. The caller serializes
// the entire transfer, including the read before a partial write.
func (k *Disk) move(op byte, sector uint64, data []byte) bool {
	per := k.logical / block.SectorSize
	at := sector / per
	skip := int(sector%per) * block.SectorSize
	width := int(k.logical)
	for len(data) != 0 {
		if skip == 0 && len(data) >= width {
			n := len(data) / width
			if !k.blocks(op, at, n, data[:n*width]) {
				return false
			}
			data, at = data[n*width:], at+uint64(n)
			continue
		}
		buf := k.partial[:width]
		if !k.blocks(0x28, at, 1, buf) {
			return false
		}
		n := min(len(data), width-skip)
		if op == 0x28 {
			copy(data[:n], buf[skip:])
		} else {
			copy(buf[skip:], data[:n])
			if !k.blocks(op, at, 1, buf) {
				return false
			}
		}
		data, at, skip = data[n:], at+1, 0
	}
	return true
}

// Select READ/WRITE(16) for a range beyond the 32-bit LBA limit.
func (k *Disk) blocks(op byte, sector uint64, count int, data []byte) bool {
	cdb := [16]byte{0: op, 7: byte(count >> 8), 8: byte(count)}
	address := cdb[2:6]
	if (sector+uint64(count)-1)>>32 != 0 {
		cdb = [16]byte{0: op + 0x60, 12: byte(count >> 8), 13: byte(count)}
		address = cdb[2:10]
	}
	for i := len(address) - 1; i >= 0; i-- {
		address[i] = byte(sector)
		sector >>= 8
	}
	return k.command(cdb, data, op == 0x28, len(data))
}

// command repeats what failed for a reason that may pass, which does no harm
// with any of the commands here. Less data than the least is a failure too.
func (k *Disk) command(cdb [16]byte, data []byte, in bool, least int) bool {
	sleeps := 40
	k.sense = 0xf << 16
	for tries := 3; tries > 0 && !k.device.Gone; tries-- {
		n, status := k.transport(&cdb, data, in)
		if status == refused {
			status = k.reason()
		}
		switch status {
		case passed:
			if n >= least {
				return true
			}
		case refused:
			if !k.ready || k.sense>>8 != notReady<<8|starting || sleeps == 0 {
				return false
			}
			k.turn() // it had gone to sleep
			k.device.Host.Delay(500)
			sleeps--
			tries++
		case broken:
			if !k.reset() {
				// Whoever plugs it in again gets a fresh start. A disk that
				// has worked gets one right away.
				k.device.Gone = k.device.Gone || k.ready
				return false
			}
		}
	}
	return false
}

// reason asks why the disk refused a command.
func (k *Disk) reason() int {
	b := k.buffer[:18]
	k.sense = 0xf << 16
	n, status := k.transport(&[16]byte{3, 4: byte(len(b))}, b, true) // REQUEST SENSE
	if status == broken {
		return broken
	}
	if status == passed && n >= 4 {
		switch b[0] & 0x7f {
		case 0x70, 0x71: // fixed sense data
			if n >= 14 && b[7] >= 6 {
				k.sense = uint32(b[2]&15)<<16 | uint32(b[12])<<8 | uint32(b[13])
			}
		case 0x72, 0x73: // descriptor format
			k.sense = uint32(b[1]&15)<<16 | uint32(b[2])<<8 | uint32(b[3])
		}
	}
	switch key, code := k.sense>>16, k.sense>>8&0xff; {
	case k.sense == 0 || key == recovered:
		return passed // after all
	case k.ready && (code == changed || code == empty):
		k.device.Gone = true // a reader has another card, or none
	case key == attention:
		return delayed
	}
	return refused
}

// transport does the three steps of a command. It returns how much data there
// was, and how the command ended.
func (k *Disk) transport(cdb *[16]byte, data []byte, in bool) (int, int) {
	d := k.device
	k.tag++
	w := k.wrapper[:]
	clear(w)
	putDword(w, 0x43425355)
	putDword(w[4:], k.tag)
	putDword(w[8:], uint32(len(data)))
	if in {
		w[12] = 0x80
	}
	w[14] = 6
	if group := cdb[0] >> 5; group == 4 {
		w[14] = 16
	} else if group != 0 {
		w[14] = 10
	}
	copy(w[15:], cdb[:w[14]])
	if k.transfer(&d.Out, w) != len(w) {
		return 0, broken
	}
	n := 0
	if len(data) != 0 {
		ep := &d.Out
		if in {
			ep = &d.In
		}
		if n = k.transfer(ep, data); n == Stalled && d.clear(ep) {
			n = 0 // it does not want or have more
		}
		if n < 0 {
			return 0, broken
		}
	}
	w = w[:13]
	got := k.transfer(&d.In, w)
	if got == Stalled && d.clear(&d.In) || got == 0 {
		got = k.transfer(&d.In, w)
	}
	if got != len(w) || dword(w) != 0x53425355 || dword(w[4:]) != k.tag || w[12] >= broken {
		return 0, broken
	}
	missing := int(min(dword(w[8:]), uint32(len(data))))
	if cdb[0] == 0x12 && missing != 0 && n == len(data) && w[12] == passed {
		k.noRest = true
	}
	if !k.noRest {
		n = min(n, len(data)-missing)
	}
	return n, int(w[12])
}

// transfer waits for a request, as long as the disk is there.
func (k *Disk) transfer(ep *Endpoint, data []byte) int {
	d := k.device
	for range 2 * k.patience {
		if n := d.Host.Transfer(d, ep, data, true); n != Again {
			return n
		}
		if !d.present(k.port[:]) {
			d.Gone = true
			break
		}
	}
	return Failed
}

// reset has the disk forget the command that it is at, and wait for the next.
func (k *Disk) reset() bool {
	d := k.device
	for range 5 {
		if !d.present(k.port[:]) {
			d.Gone = true
			return false
		}
		// What is still under way ends first.
		if !d.Host.Restart(d, &d.In) || !d.Host.Restart(d, &d.Out) {
			return false
		}
		if d.controlTransfer(0x21, 0xff, 0, uint16(d.iface), nil) == 0 && d.clear(&d.In) && d.clear(&d.Out) {
			return true
		}
		d.Host.Delay(100)
	}
	return false
}
