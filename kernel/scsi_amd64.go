//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
)

// Disks behind VirtIO's SCSI controller, as the servers of a cloud have them.
// It gets one request at a time, whatever disk that is for. The disks are those
// that are there at the start.
const (
	scsiUnits   = 4
	scsiTargets = 16 // where it looks for them
	scsiLUNs    = 16 // for each. A cloud can have all of its volumes at one target.
	scsiSeconds = 30 // until a request has failed

	scsiInquiry  = 0x12
	scsiFlush    = 0x35
	scsiRead     = 0x88 // with 64 bits for the sector
	scsiWrite    = 0x8a
	scsiCapacity = 0x9e

	scsiNothing   = 3 // responses of the controller: nobody has the address
	scsiCondition = 2 // status of a disk that has more to say
	scsiBusy      = 8
	scsiFull      = 0x28

	scsiNotReady  = 2 // what it says
	scsiAttention = 6
	scsiAborted   = 11
)

type scsiController struct {
	queue
	far     virtioPCI
	count   int
	turn    struct{ next, serving uint32 }
	memory  uint64 // for the data
	disks   [scsiUnits]scsiDisk
	request struct {
		lun     [8]byte
		tag     [8]byte
		how     [3]byte
		command [32]byte
	}
	response struct {
		sense     uint32
		residual  uint32
		qualifier uint16
		status    byte
		response  byte
		data      [96]byte
	}
}

var scsi scsiController

type scsiDisk struct {
	target  byte
	lun     byte
	ready   bool
	problem string
	name    [25]byte // vendor and model, with spaces
	first   uint64   // sector of the part that is in use
	total   uint64   // sectors
}

func usesSCSI() bool { return mainUnit >= usbUnits+sataUnits }

func startSCSI() {
	for _, d := range pciDevices() {
		if id := d.read(0) >> 16; d.vendor() != virtioVendor || id != 0x1048 && id != 0x1004 {
			continue
		}
		if msg := scsi.start(d); msg != "" {
			printText("SCSI controller: ")
			printText(msg)
			put('\n')
		}
		return
	}
}

func (s *scsiController) start(d pciDevice) string {
	if msg := s.openVirtIO(&s.far, d, 0); msg != "" {
		return msg
	}
	// The first two queues are for control and events, which nobody needs here.
	if s.memory = frames.Block(); s.memory == 0 || !s.configure(2, 8, false) {
		s.fail()
		return "VirtIO queue setup failed"
	}
	s.ready()
	for target := range scsiTargets {
		for lun := range scsiLUNs {
			if s.count == len(s.disks) {
				return ""
			}
			k := &s.disks[s.count]
			*k = scsiDisk{target: byte(target), lun: byte(lun)}
			there, disk := k.meet()
			if !there {
				break
			}
			if !disk {
				continue
			}
			u := &units[usbUnits+sataUnits+s.count]
			u.disk, u.Device, u.slow = k, k, true
			s.count++
		}
	}
	return ""
}

// run returns false if the command failed for good, with what the disk or, as a
// negative number, the controller said last.
func (s *scsiController) run(k *scsiDisk, command *[16]byte, data []byte, write bool) (reason int, ok bool) {
	acquire(&s.turn)
	reason, ok = s.repeat(k, command, data, write)
	releaseLock(&s.turn)
	return reason, ok
}

func (s *scsiController) repeat(k *scsiDisk, command *[16]byte, data []byte, write bool) (reason int, ok bool) {
	for range 5 {
		if reason, ok = s.try(k, command, data, write); ok {
			return 0, true
		}
		switch reason {
		case scsiAttention, scsiAborted: // it has told, and the next one works
		case scsiNotReady, scsiBusy << 8, scsiFull << 8:
			for start := counter(); counter()-start < frequency()/10; {
				serve()
			}
		default:
			return reason, false
		}
	}
	return reason, false
}

func (s *scsiController) try(k *scsiDisk, command *[16]byte, data []byte, write bool) (int, bool) {
	if s.base == 0 {
		return -1, false
	}
	buffer := physicalMemory(s.memory, block.MaxTransfer)
	clear(s.request.command[:])
	copy(s.request.command[:], command[:])
	s.request.lun = [8]byte{1, k.target, 0x40, k.lun}
	s.response.status, s.response.response = 0xff, 0xff
	clear(s.response.data[:])

	// What the controller reads comes before what it writes.
	n := uint16(0)
	add := func(at uint64, size uintptr, flags uint16) {
		s.desc[n] = descriptor{at, uint32(size), flags | descNext, n + 1}
		n++
	}
	add(uint64(uintptr(unsafe.Pointer(&s.request))), unsafe.Sizeof(s.request), 0)
	if write && len(data) != 0 {
		copy(buffer, data)
		add(s.memory, uintptr(len(data)), 0)
	}
	add(uint64(uintptr(unsafe.Pointer(&s.response))), unsafe.Sizeof(s.response), descWrite)
	if !write && len(data) != 0 {
		add(s.memory, uintptr(len(data)), descWrite)
	}
	s.desc[n-1].flags &^= descNext

	index := s.avail.index
	s.publish(0)
	s.notify()
	for start := counter(); s.completed() == index; serve() {
		if counter()-start > scsiSeconds*frequency() {
			s.fail() // it must not write to the memory later
			return -1, false
		}
	}
	barrier()
	r := &s.response
	switch {
	case r.response != 0:
		return -1 - int(r.response), false
	case r.status == scsiCondition:
		if r.data[0]&0x7f >= 0x72 {
			return int(r.data[1] & 15), false
		}
		return int(r.data[2] & 15), false
	case r.status != 0:
		return int(r.status) << 8, false
	case r.residual != 0:
		return -1, false
	}
	if !write {
		copy(data, buffer)
	}
	return 0, true
}

// meet tells whether somebody has the target, and whether a disk is there.
func (k *scsiDisk) meet() (there, disk bool) {
	var about [36]byte
	if reason, ok := scsi.run(k, &[16]byte{scsiInquiry, 4: byte(len(about))}, about[:], false); !ok || about[0] != 0 {
		return ok || reason != -1-scsiNothing && scsi.base != 0, false
	}
	copy(k.name[:8], about[8:16])
	k.name[8] = ' '
	copy(k.name[9:], about[16:32])
	var size [32]byte
	if _, ok := scsi.run(k, &[16]byte{scsiCapacity, 0x10, 13: byte(len(size))}, size[:], false); !ok {
		k.problem = "it does not tell its size"
		return true, true
	}
	last, sector := uint64(0), uint32(0)
	for _, b := range size[:8] {
		last = last<<8 | uint64(b)
	}
	for _, b := range size[8:12] {
		sector = sector<<8 | uint32(b)
	}
	if sector != block.SectorSize {
		k.problem = "it does not have sectors of 512 bytes"
		return true, true
	}
	k.total, k.ready = last+1, true
	return true, true
}

func (k *scsiDisk) Start() bool     { return k.Ready() }
func (k *scsiDisk) Ready() bool     { return k.ready && k.Problem() == "" }
func (k *scsiDisk) Gone() bool      { return false }
func (k *scsiDisk) Model() []byte   { return k.name[:] }
func (k *scsiDisk) Close()          {}
func (k *scsiDisk) Sectors() uint64 { return k.total - k.first }
func (k *scsiDisk) ReadOnly() bool  { return false }
func (k *scsiDisk) Problem() string {
	if k.problem == "" && scsi.base == 0 {
		return "it does not answer any more"
	}
	return k.problem
}

// Narrow leaves out what is before a sector. Size and Whole also have that.
func (k *scsiDisk) Narrow(first uint64) { k.first = first }
func (k *scsiDisk) Size() uint64        { return k.total }

func (k *scsiDisk) Read(sector uint64, dst []byte) bool {
	return block.Valid(k.Sectors(), sector, len(dst)) && k.Whole(k.first+sector, dst, false)
}

func (k *scsiDisk) Write(sector uint64, src []byte) bool {
	return block.Valid(k.Sectors(), sector, len(src)) && k.Whole(k.first+sector, src, true)
}

func (k *scsiDisk) Whole(sector uint64, data []byte, write bool) bool {
	if !block.Valid(k.total, sector, len(data)) {
		return false
	}
	command := [16]byte{scsiRead}
	if write {
		command[0] = scsiWrite
	}
	for i := range 8 {
		command[2+i] = byte(sector >> (56 - 8*i))
	}
	count := len(data) / block.SectorSize
	command[12], command[13] = byte(count>>8), byte(count)
	_, ok := scsi.run(k, &command, data, write)
	return ok
}

// Flush has all of the disk's cache written.
func (k *scsiDisk) Flush() bool {
	_, ok := scsi.run(k, &[16]byte{scsiFlush}, nil, true)
	return ok
}
