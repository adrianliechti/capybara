//go:build baremetal

package main

import "unsafe"

// The screen of a virtual machine whose graphics card is VirtIO's, as Hetzner's
// ARM64 servers have it. The firmware leaves no picture there. The kernel draws
// in its own memory, and the card copies the lines that have changed.
const (
	gpuDisplayInfo = 0x100 // commands
	gpuCreate      = 0x101
	gpuScanout     = 0x103
	gpuFlush       = 0x104
	gpuTransfer    = 0x105
	gpuAttach      = 0x106
	gpuDone        = 0x1100 // responses
	gpuInfo        = 0x1101

	gpuPicture = 1 // the only one
	gpuBGRX    = 2 // its format, like the firmware's of a PC
	gpuHeader  = 6 // words before what a command has of its own
)

var gpu struct {
	queue
	far       virtioPCI
	commands  [2][20]uint32
	responses [2][gpuHeader + 16*6]uint32
}

func startGPU() {
	for _, d := range pciDevices() {
		if !d.isVirtIO(0, 0x1050) {
			continue
		}
		if msg := openGPU(d); msg != "" {
			gpu.fail()
			printText("graphics: ")
			printText(msg)
			put('\n')
		}
		return
	}
}

func openGPU(d pciDevice) string {
	if msg := gpu.openVirtIO(&gpu.far, d, 0); msg != "" {
		return msg
	}
	if !gpu.configure(0, 8, false) {
		return "VirtIO queue setup failed"
	}
	gpu.ready()
	if !gpuRun(gpuDisplayInfo) || gpu.responses[0][0] != gpuInfo {
		return "it does not tell its size"
	}
	width, height := uint32(1280), uint32(800)
	if at := gpu.responses[0][gpuHeader:]; at[4] != 0 && at[2] >= 640 && at[3] >= 400 {
		width, height = min(at[2], 1920), min(at[3], 1200)
	}
	size := width * height * 4
	memory := frames.Run(int((size + blockSize - 1) / blockSize))
	if memory == 0 {
		return "no memory for the picture"
	}
	if !gpuRun(gpuCreate, gpuPicture, gpuBGRX, width, height) ||
		!gpuRun(gpuAttach, gpuPicture, 1, uint32(memory), uint32(memory>>32), size, 0) ||
		!gpuRun(gpuScanout, 0, 0, width, height, 0, gpuPicture) {
		return "it refuses the picture"
	}
	pixels.start(direct(uintptr(memory)), int(width), int(height), int(width*4))
	return ""
}

// gpuPut has the card do a command, whose place no other may use before it is
// done.
func gpuPut(i uint16, command uint32, values []uint32) {
	c, r := &gpu.commands[i], &gpu.responses[i]
	clear(c[:])
	c[0], r[0] = command, 0
	copy(c[gpuHeader:], values)
	gpu.desc[2*i] = descriptor{kernelPhysical(uintptr(unsafe.Pointer(c))), uint32(gpuHeader+len(values)) * 4, descNext, 2*i + 1}
	gpu.desc[2*i+1] = descriptor{kernelPhysical(uintptr(unsafe.Pointer(r))), uint32(unsafe.Sizeof(*r)), descWrite, 0}
	gpu.publish(2 * i)
}

func gpuRun(command uint32, values ...uint32) bool {
	gpuPut(0, command, values)
	gpu.notify()
	if !gpu.await(gpu.avail.index) {
		return false
	}
	barrier()
	return gpu.responses[0][0] == gpuDone || gpu.responses[0][0] == gpuInfo
}

// present has the card show the lines that were drawn. It does not wait for
// that, only for the last time.
func (p *displayPixels) present() {
	first, last := p.first, p.last
	p.first, p.last = p.height, 0
	if gpu.base == 0 || first >= last || !gpu.await(gpu.avail.index) {
		return
	}
	width, lines := uint32(p.width), uint32(last-first)
	gpuPut(0, gpuTransfer, []uint32{0, uint32(first), width, lines, uint32(first * p.pitch), 0, gpuPicture, 0})
	gpuPut(1, gpuFlush, []uint32{0, uint32(first), width, lines, gpuPicture, 0})
	gpu.notify()
}

// changed notes which lines present has to show.
func (p *displayPixels) changed(first, last int) {
	p.first, p.last = min(p.first, first), max(p.last, last)
}
