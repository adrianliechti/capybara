//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
)

// VirtIO 1.x with split virtqueues. The registers are those of the MMIO
// transport, which virtio_pci.go translates for a device behind PCI.
// Block and RNG use submit for one request at a time. Network RX keeps a
// ring of writable buffers posted, and TX returns before the device has read
// a frame.
const (
	deviceFeatures    = 0x10
	deviceFeaturesSel = 0x14
	driverFeatures    = 0x20
	driverFeaturesSel = 0x24
	queueSel          = 0x30
	queueNumMax       = 0x34
	queueNum          = 0x38
	queueReady        = 0x44
	queueNotify       = 0x50
	interruptStatus   = 0x60
	interruptAck      = 0x64
	deviceStatus      = 0x70
	queueDesc         = 0x80
	queueDriver       = 0x90
	queueDevice       = 0xa0
	configGeneration  = 0xfc
	capacity          = 0x100

	acknowledge = 1
	driver      = 2
	driverOK    = 4
	featuresOK  = 8
	failed      = 128
	version1    = 1 // bit 32 in the high feature word
	blkSizeMax  = 1 << 1
	blkReadOnly = 1 << 5
	blkFlush    = 1 << 9

	queueSize = 128
	descNext  = 1
	descWrite = 2
	reqRead   = 0
	reqWrite  = 1
	reqFlush  = 4
)

type descriptor struct {
	addr        uint64
	length      uint32
	flags, next uint16
}

type queue struct {
	desc         [queueSize]descriptor // first, for 16-byte DMA alignment
	base         uintptr
	far          transport // of a device behind PCI, or nil
	features     uint32
	number, size uint16
	avail        struct {
		flags, index uint16
		ring         [queueSize]uint16
		usedEvent    uint16
	}
	used struct {
		flags, index uint16
		ring         [queueSize]struct{ id, length uint32 }
		availEvent   uint16
	}
}

type transport interface {
	read(reg uintptr) uint32
	write(reg uintptr, value uint32)
}

type virtioDisk struct {
	queue
	block.Span
	header struct {
		op, reserved uint32
		sector       uint64
	}
	status   uint32 // device writes just the low byte
	dma      uint64 // physical address in the reserved disk block
	revision uint64 // changes on reset and every attempted write, including raw sectors
}

func (d *queue) read(reg uintptr) uint32 {
	if d.far != nil {
		return d.far.read(reg)
	}
	return load32(d.base + reg)
}

func (d *queue) write(reg uintptr, value uint32) {
	if d.far != nil {
		d.far.write(reg, value)
		return
	}
	store32(d.base+reg, value)
}

func (d *queue) address(reg uintptr, p unsafe.Pointer) {
	addr := kernelPhysical(uintptr(p))
	d.write(reg, uint32(addr))
	d.write(reg+4, uint32(addr>>32))
}

func (d *virtioDisk) init() string {
	d.revision++
	if msg := d.queue.init(2, blkReadOnly|blkFlush|blkSizeMax); msg != "" {
		return msg
	}
	// A writable volume needs durable barriers for copy-on-write commits.
	readOnly := d.features&blkReadOnly != 0 || d.features&blkFlush == 0
	for i := 0; i < 8; i++ {
		gen := d.read(configGeneration)
		lo, hi := d.read(capacity), d.read(capacity+4)
		// Each request uses one contiguous data segment.
		limit := uint32(block.MaxBatch)
		if d.features&blkSizeMax != 0 {
			limit = d.read(capacity + 8)
		}
		if d.read(configGeneration) == gen {
			d.Init(d, uint64(hi)<<32|uint64(lo), readOnly)
			if !d.SetLimit(limit) {
				d.fail()
				return "VirtIO block segment smaller than a sector"
			}
			return ""
		}
	}
	return "unstable disk configuration"
}

func (d *queue) init(id, wanted uint32) string {
	if msg := d.negotiate(id, wanted); msg != "" {
		return msg
	}
	if !d.configure(0, 8, false) {
		d.fail()
		return "VirtIO queue setup failed"
	}
	d.ready()
	return ""
}

func (d *queue) fail() {
	d.write(deviceStatus, failed)
	d.base = 0
}

func (d *queue) negotiate(id, wanted uint32) string {
	for i := uintptr(0); i < virtioSlots; i++ {
		if d.at(i, id) {
			return d.open(wanted)
		}
	}
	if id == 1 {
		return "no VirtIO network device"
	}
	if id == 2 {
		return "no VirtIO block device"
	}
	return "no VirtIO RNG"
}

// at looks for a kind of device in one of the places.
func (d *queue) at(slot uintptr, id uint32) bool {
	d.base = virtioBase + slot*0x200
	if d.read(0) == 0x74726976 && d.read(8) == id {
		return true
	}
	d.base = 0
	return false
}

func (d *queue) open(wanted uint32) string {
	if d.read(4) != 2 {
		d.base = 0
		return "legacy VirtIO transport"
	}
	if !d.setup(wanted) {
		d.fail()
		return "VirtIO negotiation failed"
	}
	return ""
}

func (d *queue) setup(wanted uint32) bool {
	d.write(deviceStatus, 0)
	start := counter()
	for d.read(deviceStatus) != 0 {
		if counter()-start >= frequency() {
			return false
		}
	}
	d.write(deviceStatus, acknowledge)
	d.write(deviceStatus, acknowledge|driver)

	d.write(deviceFeaturesSel, 1)
	if d.read(deviceFeatures)&version1 == 0 {
		return false
	}
	d.write(deviceFeaturesSel, 0)
	d.features = d.read(deviceFeatures) & wanted
	if d == &nic.rx {
		d.features = nic.features(d.features)
	}
	d.write(driverFeaturesSel, 1)
	d.write(driverFeatures, version1)
	d.write(driverFeaturesSel, 0)
	d.write(driverFeatures, d.features)
	const ready = acknowledge | driver | featuresOK
	d.write(deviceStatus, ready)
	ok := d.read(deviceStatus)&featuresOK != 0
	if !ok && d == &nic.rx {
		nic.discardPackets()
	}
	return ok
}

func (d *queue) configure(number, size uint16, irq bool) bool {
	d.number, d.size = number, size
	d.write(queueSel, uint32(number))
	if size == 0 || size > queueSize || d.read(queueReady) != 0 || d.read(queueNumMax) < uint32(size) {
		return false
	}
	if !irq {
		d.avail.flags = 1 // VRING_AVAIL_F_NO_INTERRUPT
	}
	d.write(queueNum, uint32(size))
	d.address(queueDesc, unsafe.Pointer(&d.desc))
	d.address(queueDriver, unsafe.Pointer(&d.avail))
	d.address(queueDevice, unsafe.Pointer(&d.used))
	barrier()
	d.write(queueReady, 1)
	return true
}

func (d *queue) ready() {
	d.write(deviceStatus, acknowledge|driver|featuresOK|driverOK)
}

// The dedicated DMA buffer can hold a batch. Span splits it for a
// device with a smaller segment limit and checks partition bounds.
func (d *virtioDisk) Read(sector uint64, dst []byte) bool {
	return d.Span.ReadBatch(sector, dst)
}

func (d *virtioDisk) Write(sector uint64, src []byte) bool {
	return d.Span.WriteBatch(sector, src)
}

func (d *virtioDisk) Move(sector uint64, data []byte, write bool) bool {
	if write {
		d.revision++
		return d.request(reqWrite, sector, data)
	}
	return d.request(reqRead, sector, data)
}

func (d *virtioDisk) Flush() bool {
	return !d.ReadOnly() && d.request(reqFlush, 0, nil)
}

func (d *virtioDisk) request(op uint32, sector uint64, data []byte) bool {
	if d.base == 0 || len(data) > block.MaxBatch {
		return false
	}
	d.header.op, d.header.sector = op, sector
	d.status = 0xff
	d.desc[0] = descriptor{kernelPhysical(uintptr(unsafe.Pointer(&d.header))), 16, descNext, 1}
	d.desc[2] = descriptor{kernelPhysical(uintptr(unsafe.Pointer(&d.status))), 1, descWrite, 0}
	if op == reqFlush {
		d.desc[0].next = 2
	} else {
		flags := uint16(descNext)
		if op == reqRead {
			flags |= descWrite
		} else {
			copy(physicalMemory(d.dma, uint64(len(data))), data)
		}
		d.desc[1] = descriptor{d.dma, uint32(len(data)), flags, 2}
	}

	length, ok := d.submit()
	if !ok || byte(load32(uintptr(unsafe.Pointer(&d.status)))) != 0 {
		return false
	}
	if op == reqRead {
		if length != uint32(len(data))+1 {
			return false
		}
		copy(data, physicalMemory(d.dma, uint64(len(data))))
	}
	return true
}

func (d *queue) publish(id uint16) {
	index := d.avail.index
	d.avail.ring[index%d.size] = id
	barrier()
	d.avail.index = index + 1
	barrier()
}

func (d *queue) completed() uint16 {
	return uint16(load32(uintptr(unsafe.Pointer(&d.used))) >> 16)
}

// notify tells the device of published buffers, unless it says that it is
// looking at the ring anyway (VRING_USED_F_NO_NOTIFY).
func (d *queue) notify() {
	barrier()
	if load32(uintptr(unsafe.Pointer(&d.used)))&1 == 0 {
		d.write(queueNotify, uint32(d.number))
	}
}

// await spins until the device has completed the buffers before index.
func (d *queue) await(index uint16) bool {
	if int16(d.completed()-index) >= 0 {
		return true
	}
	start, timeout := counter(), 5*frequency()
	for int16(d.completed()-index) < 0 {
		if counter()-start > timeout {
			// Quarantine the queue and its DMA buffer. A late completion
			// must never overwrite a caller's memory or a new request.
			d.fail()
			return false
		}
	}
	return true
}

func (d *queue) submit() (uint32, bool) {
	if d.base == 0 {
		return 0, false
	}
	index := d.avail.index
	d.publish(0)
	d.notify()
	if !d.await(index + 1) {
		return 0, false
	}
	barrier()
	used := &d.used.ring[index%d.size]
	return used.length, used.id == 0
}

// Keep the entropy queue separate from disk DMA. Requests use a small
// kernel buffer so a device never sees a user's virtual address.
type entropy struct {
	queue
	data [256]byte
}

var rng entropy

var virtioBlock virtioDisk

func (r *entropy) read(b []byte) bool {
	for len(b) > 0 {
		n := min(len(b), len(r.data))
		r.desc[0] = descriptor{kernelPhysical(uintptr(unsafe.Pointer(&r.data))), uint32(n), descWrite, 0}
		count, ok := r.submit()
		if !ok || count == 0 || count > uint32(n) {
			return false
		}
		copy(b, r.data[:count])
		b = b[count:]
	}
	return true
}
