//go:build baremetal

package main

import "unsafe"

// The screen of a virtual machine whose graphics card is VirtIO's, as Hetzner's
// ARM64 servers have it on PCI, and QEMU's own machines among their other
// devices. The firmware leaves no picture there. The kernel draws in its own
// memory, and the card copies the lines that have changed.
const (
	gpuDisplayInfo = 0x100 // commands
	gpuCreate      = 0x101
	gpuDiscard     = 0x102
	gpuScanout     = 0x103
	gpuFlush       = 0x104
	gpuTransfer    = 0x105
	gpuAttach      = 0x106
	gpuDone        = 0x1100 // responses, up to this for errors
	gpuInfo        = 0x1101
	gpuError       = 0x1200

	gpuPicture = 1 // the kernel's own
	gpuBGRX    = 2 // its format, like the firmware's of a PC
	gpuHeader  = 6 // words before what a command has of its own

	gpuSlots = 16
	gpuData  = blockSize / gpuSlots // bytes that a command can have with it
)

var gpu virtioGPU

type virtioGPU struct {
	queue
	far   virtioPCI
	turn  struct{ next, serving uint32 } // who has the queue, also without the kernel
	slots [gpuSlots]gpuSlot
	sent  uint64 // number of the last command
	shown uint64 // of the last one for the display
	from  uint32 // the picture that it reads
	made  uint32 // number of the last one of a program, see gpu3d.go
	data  uint64 // address of a block for all slots, or zero without 3D
}

type gpuSlot struct {
	command  [gpuHeader + 26]uint32
	response [gpuHeader + 16*6]uint32
}

func startGPU() {
	if !onPC() {
		if gpu.negotiate(16, gpu3D) == "" {
			tellGPU(gpu.start())
		}
		return
	}
	for _, d := range pciDevices() {
		if !d.isVirtIO(0, 0x1050) {
			continue
		}
		msg := gpu.openVirtIO(&gpu.far, d, gpu3D)
		if msg == "" {
			msg = gpu.start()
		}
		tellGPU(msg)
		return
	}
}

func tellGPU(msg string) {
	if msg != "" {
		gpu.fail()
		printText("graphics: ")
		printText(msg)
		put('\n')
	}
}

func (g *virtioGPU) start() string {
	if !g.configure(0, 3*gpuSlots, false) {
		return "VirtIO queue setup failed"
	}
	g.ready()
	info := g.run(0, gpuDisplayInfo)
	if info == nil || info.response[0] != gpuInfo {
		return "it does not tell its size"
	}
	width, height := uint32(1280), uint32(800)
	if at := info.response[gpuHeader:]; at[4] != 0 && at[2] >= 640 && at[3] >= 400 {
		width, height = min(at[2], 1920), min(at[3], 1200)
	}
	size := width * height * 4
	memory := frames.Run(int((size + blockSize - 1) / blockSize))
	if memory == 0 {
		return "no memory for the picture"
	}
	if g.run(0, gpuCreate, gpuPicture, gpuBGRX, width, height) == nil ||
		g.run(0, gpuAttach, gpuPicture, 1, uint32(memory), uint32(memory>>32), size, 0) == nil ||
		g.run(0, gpuScanout, 0, 0, width, height, 0, gpuPicture) == nil {
		return "it refuses the picture"
	}
	g.from, g.made = gpuPicture, gpuPicture
	if g.features&gpu3D != 0 {
		if g.data = frames.Block(); g.data != 0 {
			cards.gpu = g
		}
	}
	pixels.card = g
	pixels.start(direct(uintptr(memory)), int(width), int(height), int(width*4))
	return ""
}

// done says whether the device has done a command. It takes them in order.
func (g *virtioGPU) done(number uint64) bool {
	return g.sent-uint64(uint16(g.avail.index-g.completed())) >= number
}

// slot is where the next command goes, once the one before in it is done. The
// caller has the queue until it has put and awaited what it needs.
func (g *virtioGPU) slot() (s *gpuSlot, data []byte) {
	i := g.sent % gpuSlots
	if g.base == 0 || g.sent >= gpuSlots && !g.await(g.avail.index-gpuSlots+1) {
		return nil, nil
	}
	if g.data != 0 {
		data = physicalMemory(g.data+i*gpuData, gpuData)
	}
	return &g.slots[i], data
}

// put sends a command, with so many bytes of data for the device or, for an
// answer, from it.
func (g *virtioGPU) put(context, command uint32, values []uint32, size int, answer bool) *gpuSlot {
	s, _ := g.slot()
	if s == nil {
		return nil
	}
	clear(s.command[:])
	s.command[0], s.command[4], s.response[0] = command, context, 0
	copy(s.command[gpuHeader:], values)
	i := uint16(g.sent % gpuSlots)
	first := 3 * i
	g.desc[first] = descriptor{kernelPhysical(uintptr(unsafe.Pointer(&s.command))), uint32(gpuHeader+len(values)) * 4, descNext, first + 2}
	g.desc[first+2] = descriptor{kernelPhysical(uintptr(unsafe.Pointer(&s.response))), uint32(unsafe.Sizeof(s.response)), descWrite, 0}
	if size != 0 {
		// An answer goes on behind its header.
		data := descriptor{g.data + uint64(i)*gpuData, uint32(size), 0, 0}
		if answer {
			data.flags = descWrite
			g.desc[first+2].length = gpuHeader * 4
			g.desc[first+2].flags, g.desc[first+2].next = descWrite|descNext, first+1
		} else {
			data.flags, data.next = descNext, first+2
			g.desc[first].next = first + 1
		}
		g.desc[first+1] = data
	}
	g.publish(first)
	g.sent++
	return s
}

// finish waits for the last command, and returns nil if it failed.
func (g *virtioGPU) finish(s *gpuSlot) *gpuSlot {
	if s == nil {
		return nil
	}
	g.notify()
	if !g.await(g.avail.index) {
		return nil
	}
	barrier()
	if answer := load32(uintptr(unsafe.Pointer(&s.response))); answer < gpuDone || answer >= gpuError {
		return nil
	}
	return s
}

func (g *virtioGPU) run(context, command uint32, values ...uint32) *gpuSlot {
	return g.command(context, command, values)
}

func (g *virtioGPU) command(context, command uint32, values []uint32) *gpuSlot {
	acquire(&g.turn)
	s := g.finish(g.put(context, command, values, 0, false))
	releaseLock(&g.turn)
	return s
}

// show waits only for the last time.
func (g *virtioGPU) show(p *displayPixels, first, last int) {
	acquire(&g.turn)
	width, lines := uint32(p.width), uint32(last-first)
	if g.displayed() {
		if g.from != gpuPicture {
			g.from = gpuPicture
			g.put(0, gpuScanout, []uint32{0, 0, width, uint32(p.height), 0, gpuPicture}, 0, false)
		}
		g.put(0, gpuTransfer, []uint32{0, uint32(first), width, lines, uint32(first * p.pitch), 0, gpuPicture, 0}, 0, false)
		g.put(0, gpuFlush, []uint32{0, uint32(first), width, lines, gpuPicture, 0}, 0, false)
		g.notify()
		g.shown = g.sent
	}
	releaseLock(&g.turn)
}

// displayed waits until the display has the picture before.
func (g *virtioGPU) displayed() bool {
	return g.base != 0 && (g.done(g.shown) || g.await(g.avail.index-uint16(g.sent-g.shown)))
}
