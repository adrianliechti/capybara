//go:build baremetal

package main

import "unsafe"

// VirtIO GPU, one 2D resource on the first output. The guest's backing
// pages stay in the kernel for the lifetime of the device. A fenced copy
// must finish before the next writer can touch them.
const (
	gpuCreate     = 0x0101
	gpuSetScanout = 0x0103
	gpuFlush      = 0x0104
	gpuTransfer   = 0x0105
	gpuAttach     = 0x0106
	gpuOK         = 0x1100
	gpuFence      = 1
	gpuBGRX       = 2
	gpuResource   = 1
	gpuWidth      = 640
	gpuHeight     = 480
	gpuBytes      = gpuWidth * gpuHeight * 4
)

type gpuHeader struct {
	command, flags   uint32
	fence            uint64
	context, padding uint32
}

type virtioGPU struct {
	control, cursor queue
	request         struct {
		gpuHeader
		words [8]uint32
	}
	response gpuHeader
}

var gpu virtioGPU
var _ [blockSize - gpuBytes]byte

func (d *virtioGPU) send(command uint32, count uint32, data [8]uint32) bool {
	q := &d.control
	if q.base == 0 {
		return false
	}
	r := &d.request
	r.command, r.flags, r.fence = command, gpuFence, r.fence+1
	r.words = data
	d.response = gpuHeader{}
	const header = uint32(unsafe.Sizeof(gpuHeader{}))
	q.desc[0] = descriptor{uint64(uintptr(unsafe.Pointer(r))), header + 4*count, descNext, 1}
	q.desc[1] = descriptor{uint64(uintptr(unsafe.Pointer(&d.response))), header, descWrite, 0}
	length, ok := q.submit()
	if !ok || length != header || d.response.command != gpuOK || d.response.flags&gpuFence == 0 || d.response.fence != r.fence {
		if q.base != 0 {
			q.fail()
		}
		return false
	}
	return true
}

func (d *virtioGPU) init(base uintptr) bool {
	q := &d.control
	if q.startAt(base, 0) != "" {
		return false
	}
	d.cursor.base = base
	if !q.configure(0, 8, false) || !d.cursor.configure(1, 8, false) {
		q.fail()
		return false
	}
	q.ready()
	if !d.send(gpuCreate, 4, [8]uint32{gpuResource, gpuBGRX, gpuWidth, gpuHeight}) {
		return false
	}
	addr := frames.Block()
	if addr == 0 {
		q.fail()
		return false
	}
	clear(physicalMemory(addr, gpuBytes))
	if !d.send(gpuAttach, 6, [8]uint32{gpuResource, 1, uint32(addr), uint32(addr >> 32), gpuBytes}) ||
		!d.send(gpuSetScanout, 6, [8]uint32{0, 0, gpuWidth, gpuHeight, 0, gpuResource}) {
		return false // keep the DMA memory reserved even on a late failure
	}
	pixels.start(direct(uintptr(addr)), gpuWidth, gpuHeight, 4*gpuWidth)
	pixels.flush = flushGPU
	return true
}

func flushGPU() bool {
	return gpu.send(gpuTransfer, 8, [8]uint32{0, 0, gpuWidth, gpuHeight, 0, 0, gpuResource}) &&
		gpu.send(gpuFlush, 6, [8]uint32{0, 0, gpuWidth, gpuHeight, gpuResource})
}
