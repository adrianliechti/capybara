//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// programGPU is the driver of a GPU for programs, behind /dev/dri. It has the
// calls and the name of its driver in Linux, so programs for that one work.
type programGPU interface {
	name() string
	// call does a request of the driver's own, from 0. It takes and returns
	// the words of the program.
	call(p *process, c *cardClient, request uint64, w cardWords) (cardWords, uint64)
	// scan has the display show a buffer without a copy. If it returns false,
	// the kernel copies.
	scan(object, x, y uint32) bool
	// settle is before such a copy. It waits until a part of the buffer has
	// what the GPU was told to draw.
	settle(m *sharedMemory, from, to uint64)
	// forget is before the memory of a buffer is free.
	forget(m *sharedMemory)
	// leave is after the last buffer of a program is gone.
	leave(c *cardClient)
}

// VirtIO's GPU with 3D passes commands of Mesa's virgl driver to the machine
// below, which checks them. Each program has a context there, and sees only
// the resources in it.
const (
	gpu3D = 1 << 0 // feature

	gpuCaps         = 0x109
	gpuJoin         = 0x200 // a context begins
	gpuLeave        = 0x201
	gpuShare        = 0x202 // a resource is in a context
	gpuCreate3D     = 0x204
	gpuTransfer3D   = 0x205
	gpuReadBack3D   = 0x206
	gpuSubmit       = 0x207
	gpuLargestImage = 64 << 20
)

func (g *virtioGPU) name() string { return "virtio_gpu" }

func (g *virtioGPU) join(c *cardClient) bool {
	if !c.context {
		var name [18]uint32 // with two words before it, all empty
		c.context = g.command(c.number(), gpuJoin, name[:]) != nil
	}
	return c.context
}

func (g *virtioGPU) leave(c *cardClient) {
	if c.context {
		g.run(c.number(), gpuLeave)
	}
}

func (g *virtioGPU) forget(m *sharedMemory) {
	if g.from == m.object {
		g.scan(gpuPicture, 0, 0)
	}
	g.run(0, gpuDiscard, m.object, 0)
}

func (g *virtioGPU) settle(*sharedMemory, uint64, uint64) {}

func (g *virtioGPU) scan(object, x, y uint32) bool {
	width, height := uint32(pixels.width), uint32(pixels.height)
	acquire(&g.turn)
	if g.displayed() {
		if g.from != object {
			g.from = object
			g.put(0, gpuScanout, []uint32{x, y, width, height, 0, object}, 0, false)
		}
		g.put(0, gpuFlush, []uint32{x, y, width, height, object, 0}, 0, false)
		g.notify()
		g.shown = g.sent
	}
	releaseLock(&g.turn)
	return true
}

func (g *virtioGPU) call(p *process, c *cardClient, request uint64, w cardWords) (cardWords, uint64) {
	switch request {
	case 1: // MAP
		if c.buffer(w[2]) == nil {
			return w, noEntry
		}
		w[0], w[1] = 0, w[2] // see mapCard
		return w, 0
	case 2: // EXECBUFFER
		return w, g.execute(p, c, &w)
	case 3: // GETPARAM
		value := uint32(0)
		switch w[0] {
		case 1, 2: // 3D_FEATURES, CAPSET_QUERY_FIX
			value = 1
		case 7: // SUPPORTED_CAPSET_IDs
			value = 1<<1 | 1<<2
		case 3, 4, 5, 6, 8:
		default:
			return w, invalid
		}
		out := p.user(pair(&w, 2), 4, vm.Write)
		if out == nil {
			return w, badAddress
		}
		*(*uint32)(unsafe.Pointer(&out[0])) = value
		return w, 0
	case 4: // RESOURCE_CREATE
		return w, g.create(p, c, &w)
	case 5: // RESOURCE_INFO
		b := c.buffer(w[0])
		if b == nil {
			return w, noEntry
		}
		w[1], w[2], w[3] = b.memory.object, uint32(b.size), 0
		return w, 0
	case 6, 7: // TRANSFER_FROM_HOST, TRANSFER_TO_HOST
		b := c.buffer(w[0])
		if b == nil || b.memory.object == 0 {
			return w, noEntry
		}
		if uint64(w[8]) >= b.size {
			return w, invalid
		}
		command := uint32(gpuTransfer3D)
		if request == 6 {
			command = gpuReadBack3D
		}
		acquire(&g.turn)
		s := g.put(c.number(), command, []uint32{w[1], w[2], w[3], w[4], w[5], w[6], w[8], 0, b.memory.object, w[7], w[9], w[10]}, 0, false)
		g.notify()
		b.job = g.sent
		releaseLock(&g.turn)
		if s == nil {
			return w, inputOutput
		}
		return w, 0
	case 8: // WAIT
		b := c.buffer(w[0])
		if b == nil {
			return w, noEntry
		}
		for job := b.job; !g.done(job); breathe() {
			switch {
			case w[1]&1 != 0:
				return w, busy
			case g.base == 0:
				return w, inputOutput
			case p.exited:
				return w, again
			}
		}
		return w, 0
	case 9: // GET_CAPS
		return w, g.capabilities(p, &w)
	}
	return w, invalid
}

func (g *virtioGPU) create(p *process, c *cardClient, w *cardWords) uint64 {
	size := vm.Length(uint64(max(w[12], 1)))
	b := c.unused()
	if size > gpuLargestImage {
		return invalid
	}
	if b == nil || !g.join(c) {
		return noMemory
	}
	m := p.newShared(size)
	if m == nil {
		return noMemory
	}
	// The machine below needs all the memory from the beginning.
	for at := uint64(0); at < size; at += pageSize {
		if m.page(at, p.limit) == 0 {
			m.release()
			return noMemory
		}
	}
	g.made = max(g.made+1, gpuPicture+1)
	id := g.made
	if g.run(c.number(), gpuCreate3D, id, w[0], w[1], w[2], w[3], w[4], w[5], w[6], w[7], w[8], w[9], 0) == nil {
		m.release()
		return invalid
	}
	m.object = id
	if !g.back(m, size) || g.run(c.number(), gpuShare, id, 0) == nil {
		m.release()
		return noMemory
	}
	*b = cardMemory{memory: m, size: size}
	w[10], w[11] = c.handle(b), id
	return 0
}

// back tells the device where the memory of a resource is.
func (g *virtioGPU) back(m *sharedMemory, size uint64) bool {
	acquire(&g.turn)
	ok := g.list(m, size)
	releaseLock(&g.turn)
	return ok
}

func (g *virtioGPU) list(m *sharedMemory, size uint64) bool {
	s, data := g.slot()
	if s == nil {
		return false
	}
	list := unsafe.Slice((*[2]uint64)(unsafe.Pointer(&data[0])), len(data)/16)
	n := 0
	for at := uint64(0); at < size; at += pageSize {
		page := uint64(m.peek(at))
		if n != 0 && list[n-1][0]+list[n-1][1] == page {
			list[n-1][1] += pageSize
			continue
		}
		if n == len(list) {
			return false
		}
		list[n] = [2]uint64{page, pageSize}
		n++
	}
	return g.finish(g.put(0, gpuAttach, []uint32{m.object, uint32(n)}, 16*n, false)) != nil
}

func (g *virtioGPU) execute(p *process, c *cardClient, w *cardWords) uint64 {
	size, count := uint64(w[1]), uint64(w[6])
	if w[0] != 0 || size == 0 || size > gpuData || size&3 != 0 || count > cardBuffers {
		return invalid
	}
	if !g.join(c) {
		return noMemory
	}
	if count != 0 {
		in := p.user(pair(w, 4), count*4, vm.Read)
		if in == nil {
			return badAddress
		}
		handles := unsafe.Slice((*uint32)(unsafe.Pointer(&in[0])), count)
		for _, h := range handles {
			if c.buffer(h) == nil {
				return noEntry
			}
		}
		// It is only a question of when they are free again, so one that
		// another thread changes here does no harm.
		for _, h := range handles {
			if b := c.buffer(h); b != nil {
				b.job = g.sent + 1
			}
		}
	}
	in := p.user(pair(w, 2), size, vm.Read)
	if in == nil {
		return badAddress
	}
	result := inputOutput
	acquire(&g.turn)
	if s, data := g.slot(); s != nil {
		copy(data, in)
		g.put(c.number(), gpuSubmit, []uint32{uint32(size), 0}, int(size), false)
		g.notify()
		result = 0
	}
	releaseLock(&g.turn)
	return result
}

func (g *virtioGPU) capabilities(p *process, w *cardWords) uint64 {
	const most = 4096
	size := uint64(w[4])
	if w[0] != 1 && w[0] != 2 || size == 0 {
		return invalid
	}
	size = min(size, most)
	out := p.user(pair(w, 2), size, vm.Write)
	if out == nil {
		return badAddress
	}
	result := inputOutput
	acquire(&g.turn)
	if s, data := g.slot(); s != nil {
		clear(data[:most])
		result = invalid
		if g.finish(g.put(0, gpuCaps, []uint32{w[0], w[1]}, most, true)) != nil {
			copy(out, data[:size])
			result = 0
		}
	}
	releaseLock(&g.turn)
	return result
}
