//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/display"
)

// Each VirtIO input device has its own event queue. The keyboard and
// mouse share device ID 18. Their evdev events identify the controls.
type virtioInput struct {
	events, status queue
	data           [queueSize]struct {
		kind, code uint16
		value      int32
	}
	seen uint16
	_    [14]byte // keep each descriptor table 16-byte aligned
}

var inputs [4]virtioInput
var inputCount int

func initVirtioDisplay() {
	var foundGPU, foundSound bool
	for i := uintptr(0); i < virtioSlots; i++ {
		base := virtioBase + i*0x200
		switch virtioID(base) {
		case 16:
			if !foundGPU && pixels.base == 0 && !gpu.init(base) {
				printText("VirtIO GPU initialization failed\n")
			}
			foundGPU = true
		case 18:
			if inputCount < len(inputs) && inputs[inputCount].init(base) {
				inputCount++
			}
		case 25:
			if !foundSound && !sound.init(base) {
				printText("VirtIO sound unavailable\n")
			}
			foundSound = true
		}
	}
	if inputCount > 0 {
		devices.Input().Handle = graphicalKey
	}
}

func (d *virtioInput) init(base uintptr) bool {
	q := &d.events
	if q.startAt(base, 0) != "" {
		return false
	}
	d.status.base = base
	if !q.configure(0, queueSize, false) || !d.status.configure(1, 8, false) {
		q.fail()
		return false
	}
	for i := range d.data {
		q.desc[i] = descriptor{uint64(uintptr(unsafe.Pointer(&d.data[i]))), 8, descWrite, 0}
		q.publish(uint16(i))
	}
	q.ready()
	q.notify()
	return true
}

func pollVirtioDisplay(now uint64, deadline *uint64) {
	if inputCount > 0 {
		ms := uint32(milliseconds())
		for i := range inputCount {
			inputs[i].poll(ms)
		}
		if window.owner == nil {
			devices.Input().Repeat(ms, route)
		}
		*deadline = min(*deadline, now+frequency()/200)
	}
	updateScreen(now, deadline)
}

func (d *virtioInput) poll(now uint32) {
	q := &d.events
	if q.base == 0 {
		return
	}
	end := q.completed()
	if end == d.seen {
		return
	}
	barrier()
	for d.seen != end {
		used := q.used.ring[d.seen%queueSize]
		if end-d.seen > queueSize || used.id >= queueSize || used.length != 8 {
			q.fail()
			if window.owner != nil {
				window.ctrl = 0
				window.input.Push(display.Event{Kind: display.Reset})
			}
			return
		}
		e := d.data[used.id]
		switch e.kind {
		case 1: // EV_KEY, including mouse buttons. Ignore autorepeat.
			if e.value == 0 || e.value == 1 {
				if e.code >= 272 && e.code <= 274 && window.owner != nil {
					window.input.Push(display.Event{Kind: display.Button, Code: e.code - 272, Value: e.value})
				} else if int(e.code) < len(evdevUsage) && evdevUsage[e.code] != 0 {
					devices.Input().Key(evdevUsage[e.code], e.value != 0, now, route)
				}
			}
		case 2: // EV_REL
			if e.code <= 1 && window.owner != nil {
				window.input.Push(display.Event{Kind: display.Motion, Code: e.code, Value: e.value})
			}
		}
		q.publish(uint16(used.id))
		d.seen++
	}
	q.notify()
}

// Linux input key numbers to USB keyboard usages, independent of layout.
var evdevUsage = [...]byte{
	1: 41, 30, 31, 32, 33, 34, 35, 36, 37, 38, 39, 45, 46, 42, 43,
	16: 20, 26, 8, 21, 23, 28, 24, 12, 18, 19, 47, 48, 40, 224,
	30: 4, 22, 7, 9, 10, 11, 13, 14, 15, 51, 52, 53, 225, 49,
	44: 29, 27, 6, 25, 5, 17, 16, 54, 55, 56, 229, 85, 226, 44, 57,
	59: 58, 59, 60, 61, 62, 63, 64, 65, 66, 67, 83, 71,
	71: 95, 96, 97, 86, 92, 93, 94, 87, 89, 90, 91, 98, 99,
	86: 100, 68, 69,
	96: 88, 228, 84, 70, 230,
	102: 74, 82, 75, 80, 79, 77, 81, 78, 73, 76,
	119: 72, 125: 227, 126: 231,
}
