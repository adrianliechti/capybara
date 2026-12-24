//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
)

// The first namespace of an NVMe drive, one request at a time. Like the
// VirtIO driver it copies through a buffer of its own.
//
// A Raspberry Pi's drive does not see the caches. The kernel therefore writes
// back what it changed before the drive reads it, and drops what it may have
// cached before it reads what the drive wrote. It never writes there itself.
// On a PC flushData does nothing.
const (
	nvmeEntries = 16
	nvmeMemory  = 0x10000 + block.MaxTransfer // queues, pages for commands and the buffer
	nvmeTimeout = 10                          // seconds

	nvmeFlush = 0
	nvmeWrite = 1
	nvmeRead  = 2
)

type nvmeQueue struct {
	submit   *[nvmeEntries][16]uint32
	complete *[nvmeEntries][4]uint32
	index    uint32
	phase    uint32
	doorbell uintptr
	stride   uintptr
}

type nvmeDrive struct {
	base       uintptr // of the registers
	memory     uint64  // where the drive sees the pages below
	admin, io  nvmeQueue
	first      uint64 // sector of the disk, on a drive with partitions
	place      uint32 // where a PC has it: bus, device and function, plus one
	sectors    uint64
	readOnly   bool
	most       int // bytes in one request
	identified *[4096]byte
	prps       *[512]uint64
	buffer     *[block.MaxTransfer]byte
}

var drive nvmeDrive

// nvmeClass is the class of the PCI device.
const nvmeClass = 0x010802

// init takes the address of the registers, and what the drive adds to the
// addresses of memory.
func (d *nvmeDrive) init(registers uintptr, bus uint64) string {
	memory := frames.Block()
	if registers == 0 || memory == 0 {
		return "no memory for the NVMe drive"
	}
	d.base, d.memory = registers, bus+memory
	b := physicalMemory(memory, nvmeMemory)
	clear(b)
	pages := unsafe.Pointer(&b[0])
	flushData(uintptr(pages), nvmeMemory)
	d.identified = (*[4096]byte)(unsafe.Add(pages, 0x4000))
	d.prps = (*[512]uint64)(unsafe.Add(pages, 0x5000))
	d.buffer = (*[block.MaxTransfer]byte)(unsafe.Add(pages, 0x10000))
	low, high := load32(d.base), load32(d.base+4)
	stride := uintptr(4) << (high & 15)
	if high>>16&15 != 0 || low&0xffff+1 < nvmeEntries {
		return "unsupported NVMe drive"
	}
	store32(d.base+0x14, 0)
	if !d.enabled(0, low) {
		return "the NVMe drive does not stop"
	}
	d.admin = nvmeQueue{(*[nvmeEntries][16]uint32)(pages), (*[nvmeEntries][4]uint32)(unsafe.Add(pages, 0x1000)), 0, 1, d.base + 0x1000, stride}
	d.io = nvmeQueue{(*[nvmeEntries][16]uint32)(unsafe.Add(pages, 0x2000)), (*[nvmeEntries][4]uint32)(unsafe.Add(pages, 0x3000)), 0, 1, d.base + 0x1000 + 2*stride, stride}
	store32(d.base+0x24, (nvmeEntries-1)<<16|(nvmeEntries-1))
	d.address(0x28, d.memory)
	d.address(0x30, d.memory+0x1000)
	store32(d.base+0x14, 4<<20|6<<16|1) // sizes of queue entries, enable
	if !d.enabled(1, low) {
		return "the NVMe drive does not start"
	}
	identify := func(what, namespace uint32) bool {
		ok := d.command(&d.admin, [6]uint32{6, namespace, what}, d.memory+0x4000, 0)
		flushData(uintptr(unsafe.Pointer(d.identified)), pageSize)
		return ok
	}
	if !identify(1, 0) {
		return "the NVMe drive does not answer"
	}
	d.most = block.MaxTransfer
	if limit := d.identified[77]; limit != 0 && limit < 4 {
		d.most = pageSize << limit
	}
	if !d.command(&d.admin, [6]uint32{5, 0, (nvmeEntries-1)<<16 | 1, 1}, d.memory+0x3000, 0) ||
		!d.command(&d.admin, [6]uint32{1, 0, (nvmeEntries-1)<<16 | 1, 1<<16 | 1}, d.memory+0x2000, 0) ||
		!identify(0, 1) {
		return "NVMe setup failed"
	}
	id := d.identified[:]
	format := field32(id, 128+4*int(id[26]&15))
	if format>>16&0xff != 9 || format&0xffff != 0 {
		return "the NVMe drive does not have sectors of 512 bytes"
	}
	d.sectors, d.readOnly = field64(id, 0), id[99]&1 != 0 // write protected
	return ""
}

// find looks for Capybara's disk, which is all of the drive or, if it has the
// image of an SD card, the partition behind the boot files.
func (d *nvmeDrive) find() string {
	switch {
	case d.behindBoot():
	case d.sectors == 0:
		return "NVMe I/O failed"
	case !volume.Found(d):
		return "the NVMe drive is not Capybara's and stays as it is, see disk"
	}
	return ""
}

func (d *nvmeDrive) address(reg uintptr, value uint64) {
	store32(d.base+reg, uint32(value))
	store32(d.base+reg+4, uint32(value>>32))
}

func (d *nvmeDrive) enabled(want, capabilities uint32) bool {
	limit := uint64(capabilities>>24+1) * frequency() / 2
	for start := counter(); load32(d.base+0x1c)&1 != want; {
		working()
		if counter()-start > limit {
			return false
		}
	}
	return true
}

// command takes the opcode, the namespace and the words from CDW10 on.
func (d *nvmeDrive) command(q *nvmeQueue, words [6]uint32, prp1, prp2 uint64) bool {
	if d.base == 0 {
		return false
	}
	slot := q.index % nvmeEntries
	q.submit[slot] = [16]uint32{
		0: words[0] | q.index&0xffff<<16, 1: words[1],
		6: uint32(prp1), 7: uint32(prp1 >> 32), 8: uint32(prp2), 9: uint32(prp2 >> 32),
		10: words[2], 11: words[3], 12: words[4],
	}
	flushData(uintptr(unsafe.Pointer(&q.submit[slot])), 64)
	id := q.index & 0xffff
	q.index++
	barrier()
	store32(q.doorbell, q.index%nvmeEntries)
	done := uintptr(unsafe.Pointer(&q.complete[slot]))
	status := uint32(0)
	for start := counter(); ; {
		flushData(done, 16)
		if status = load32(done + 12); status>>16&1 == q.phase {
			break
		}
		if counter()-start > nvmeTimeout*frequency() {
			// A late completion must not write into another request's memory.
			store32(d.base+0x14, 0)
			d.base = 0
			return false
		}
	}
	barrier()
	if q.index%nvmeEntries == 0 {
		q.phase ^= 1
	}
	store32(q.doorbell+q.stride, q.index%nvmeEntries)
	return status>>17 == 0 && status&0xffff == id
}

func (d *nvmeDrive) Sectors() uint64 { return d.sectors }
func (d *nvmeDrive) ReadOnly() bool  { return d.readOnly }
func (d *nvmeDrive) Flush() bool {
	return !d.readOnly && d.command(&d.io, [6]uint32{nvmeFlush, 1}, 0, 0)
}

func (d *nvmeDrive) Read(sector uint64, dst []byte) bool {
	return block.Valid(d.sectors, sector, len(dst)) && d.read(d.first+sector, dst)
}

func (d *nvmeDrive) Write(sector uint64, src []byte) bool {
	return !d.readOnly && block.Valid(d.sectors, sector, len(src)) && d.write(d.first+sector, src)
}

// Size and Whole also have what is in front of the disk.
func (d *nvmeDrive) Size() uint64 { return d.first + d.sectors }

func (d *nvmeDrive) Whole(sector uint64, data []byte, write bool) bool {
	switch {
	case !block.Valid(d.Size(), sector, len(data)):
		return false
	case write:
		return !d.readOnly && d.write(sector, data)
	}
	return d.read(sector, data)
}

// behindBoot leaves out the boot files of a drive with the image of a card or
// of a PC's disk.
func (d *nvmeDrive) behindBoot() bool {
	var sector [block.SectorSize]byte
	if !d.Read(0, sector[:]) {
		d.sectors = 0 // nobody should format it now
		return false
	}
	first := block.CardStart(sector[:])
	if first == 0 || first >= d.sectors {
		return false
	}
	d.first, d.sectors = first, d.sectors-first
	return true
}

func (d *nvmeDrive) read(sector uint64, dst []byte) bool {
	for len(dst) > 0 {
		n := min(len(dst), d.most)
		if !d.transfer(nvmeRead, sector, n) {
			return false
		}
		flushData(uintptr(unsafe.Pointer(d.buffer)), uintptr(n))
		copy(dst[:n], d.buffer[:])
		dst, sector = dst[n:], sector+uint64(n/block.SectorSize)
	}
	return true
}

func (d *nvmeDrive) write(sector uint64, src []byte) bool {
	for len(src) > 0 {
		n := copy(d.buffer[:d.most], src)
		flushData(uintptr(unsafe.Pointer(d.buffer)), uintptr(n))
		if !d.transfer(nvmeWrite, sector, n) {
			return false
		}
		src, sector = src[n:], sector+uint64(n/block.SectorSize)
	}
	return true
}

func (d *nvmeDrive) transfer(op uint32, sector uint64, size int) bool {
	first := d.memory + 0x10000
	second := uint64(0)
	if size > pageSize {
		second = first + pageSize
	}
	if size > 2*pageSize {
		for i := 1; i*pageSize < size; i++ {
			d.prps[i-1] = first + uint64(i)*pageSize
		}
		flushData(uintptr(unsafe.Pointer(d.prps)), uintptr(size/pageSize)*8)
		second = d.memory + 0x5000
	}
	return d.command(&d.io, [6]uint32{op, 1, uint32(sector), uint32(sector >> 32), uint32(size/block.SectorSize - 1)}, first, second)
}

func field16(b []byte, at int) uint16 {
	if at+2 > len(b) {
		return 0
	}
	return uint16(b[at]) | uint16(b[at+1])<<8
}
func field32(b []byte, at int) uint32 {
	return uint32(field16(b, at)) | uint32(field16(b, at+2))<<16
}
func field64(b []byte, at int) uint64 {
	return uint64(field32(b, at)) | uint64(field32(b, at+4))<<32
}
