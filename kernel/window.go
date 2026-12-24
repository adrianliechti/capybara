//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/display"
	"github.com/adrianliechti/capybara/internal/vm"
)

// A native program can borrow the screen and physical input. The serial
// console stays independent. No device gets a user virtual address, and
// no program can read console pixels or events from a previous owner.
const sysDisplay = display.Syscall

// A machine can provide audio independently of the display driver.
var speakers interface {
	play([]byte) uint64
	discard()
}

var window struct {
	owner         *process
	width, height int
	buffer        uintptr // physical address of one private staging block
	first         bool
	input         display.Queue
	ctrl, buttons byte
}

func (p *process) displayCall(op, a, b uint64) uint64 {
	if !p.native() || !p.config.Display || p.parent != 0 {
		return notPermitted
	}
	if op == display.Open {
		if pixels.base == 0 {
			return ^uint64(18) // ENODEV
		}
		if window.owner != nil {
			return busy
		}
		if a == 0 || b == 0 || a > uint64(pixels.Width) || b > uint64(pixels.Height) || a*b*4 > blockSize {
			return invalid
		}
		window.buffer = p.allocateBlock()
		if window.buffer == 0 {
			return noMemory
		}
		window.owner, window.first = p, true
		window.width, window.height = int(a), int(b)
		return 0
	}
	if window.owner != p {
		return notPermitted
	}
	switch op {
	case display.Present:
		if b != uint64(window.width*window.height*4) {
			return invalid
		}
		if pixels.drawing {
			return again
		}
		src := p.user(a, b, vm.Read)
		if src == nil {
			return badAddress
		}
		frame := physicalMemory(uint64(window.buffer), b)
		copy(frame, src)
		// Only the copy is accessed with the lock dropped. Another
		// thread may change its mappings while a slow display updates.
		first := window.first
		pixels.drawing = true
		unlock()
		if first {
			clear(pixels.Data)
		}
		pixels.Blit(unsafe.Slice((*uint32)(unsafe.Pointer(&frame[0])), b/4), window.width, window.height)
		ok := pixels.present()
		lock()
		window.first, pixels.drawing = false, false
		if !ok {
			return inputOutput
		}
		return 0
	case display.Read:
		if b == 0 {
			return 0
		}
		if a%4 != 0 || b > display.MaxEvents {
			return invalid
		}
		dst := p.user(a, b*uint64(unsafe.Sizeof(display.Event{})), vm.Write)
		if dst == nil {
			return badAddress
		}
		return uint64(window.input.Read(unsafe.Slice((*display.Event)(unsafe.Pointer(&dst[0])), b)))
	case display.Play:
		if speakers == nil {
			return ^uint64(18) // ENODEV
		}
		if b == 0 || b > display.MaxSamples {
			return invalid
		}
		samples := p.user(a, b*4, vm.Read)
		if samples == nil {
			return badAddress
		}
		return speakers.play(samples)
	case display.Close:
		if pixels.drawing {
			return busy
		}
		p.releaseDisplay()
		return 0
	}
	return invalid
}

// On exit and exec, evacuate has already waited for every other CPU
// using the process. The display keeps its own backing memory.
func (p *process) releaseDisplay() {
	if window.owner != p {
		return
	}
	if speakers != nil {
		speakers.discard()
	}
	p.freeBlock(window.buffer)
	window.owner, window.buffer = nil, 0
	window.input = display.Queue{}
	window.ctrl, window.buttons = 0, 0
	pixels.restore, screen.Changed = true, true
}

// A USB boot mouse reports a button bitmap and signed displacements.
func graphicalPointer(buttons byte, dx, dy int8) {
	if window.owner == nil {
		return
	}
	for i := range uint16(3) {
		if (buttons^window.buttons)&(1<<i) != 0 {
			window.input.Push(display.Event{Kind: display.Button, Code: i, Value: int32(buttons >> i & 1)})
		}
	}
	window.buttons = buttons
	for i, delta := range [...]int8{dx, dy} {
		if delta != 0 {
			window.input.Push(display.Event{Kind: display.Motion, Code: uint16(i), Value: int32(delta)})
		}
	}
}

// Ctrl-] ends an unresponsive local application, like an attached guest.
// The desktop keyboard never types into a hidden shell or password prompt.
func graphicalKey(usage byte, down bool) bool {
	p := window.owner
	if p == nil {
		return false
	}
	if usage == 224 || usage == 228 {
		bit := byte(1 << (usage - 224))
		if down {
			window.ctrl |= bit
		} else {
			window.ctrl &^= bit
		}
	}
	if down && usage == 48 && window.ctrl != 0 {
		p.exited, p.exitCode = true, endedStopped
		p.kick()
		return true
	}
	var value int32
	if down {
		value = 1
	}
	window.input.Push(display.Event{Kind: display.Key, Code: uint16(usage), Value: value})
	return true
}
