//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/input"
)

// The keyboards, mice and tablets of QEMU's own machines. They report events in
// Linux's form, each in a buffer of its own.
const (
	inputBuffers = 64
	inputSelect  = 0x100 // and what of it, in the next byte
	inputLow     = 0x108
	inputHigh    = 0x10c
	inputAxis    = 0x12
)

type virtioInput struct {
	queue
	seen   uint16
	events [inputBuffers]struct {
		kind, code uint16
		value      int32
	}
	low, high [2]int32 // of the axes of a tablet, or zero
}

var virtioInputs struct {
	devices [4]virtioInput
	count   int
	next    uint64
}

// startVirtIO finds them at boot.
func startVirtIO() {
	v := &virtioInputs
	for i := uintptr(0); i < virtioSlots && v.count < len(v.devices); i++ {
		d := &v.devices[v.count]
		if d.at(i, 18) && d.start() {
			v.count++
		}
	}
}

func (d *virtioInput) start() bool {
	if d.open(0) != "" || !d.configure(0, inputBuffers, false) {
		d.fail()
		return false
	}
	d.ready()
	for axis := range 2 {
		d.write(inputSelect, inputAxis|uint32(axis)<<8)
		if d.read(inputSelect)>>16&0xff >= 8 {
			d.low[axis], d.high[axis] = int32(d.read(inputLow)), int32(d.read(inputHigh))
		}
	}
	for i := range uint16(inputBuffers) {
		d.desc[i] = descriptor{kernelPhysical(uintptr(unsafe.Pointer(&d.events[i]))), 8, descWrite, 0}
		d.publish(i)
	}
	d.notify()
	return true
}

// pollVirtIO runs on CPU 0, with the kernel's lock.
func pollVirtIO(now uint64, deadline *uint64) {
	v := &virtioInputs
	if v.count == 0 {
		return
	}
	*deadline = min(*deadline, now+frequency()/125)
	if now < v.next {
		return
	}
	v.next = now + frequency()/500
	for i := range v.devices[:v.count] {
		v.devices[i].poll()
	}
	devices.PS2.Repeat(uint32(milliseconds()), route)
}

func (d *virtioInput) poll() {
	before := d.seen
	for ; d.base != 0 && d.seen != d.completed(); d.seen++ {
		barrier()
		id := uint16(d.used.ring[d.seen%d.size].id)
		if id >= inputBuffers {
			d.fail()
			return
		}
		e := d.events[id]
		d.event(e.kind, e.code, e.value)
		d.publish(id)
	}
	if d.seen != before {
		d.notify()
	}
}

func (d *virtioInput) event(kind, code uint16, value int32) {
	device := input.Mouse
	if d.high[0] != 0 {
		device = input.Tablet
	}
	to := &inputs[device]
	switch {
	case kind == input.Key && code < 0x100:
		// The console and programs both know keys by their usage.
		if value < 2 { // we repeat them ourselves
			functionKey(devices.PS2.Key(input.Usage(code), value != 0, uint32(milliseconds()), route))
		}
	case !programScreen():
	case kind == input.Sync:
		syncInput(device, system.nanoseconds(counter()))
	case kind == input.Key:
		to.Key(code, value != 0)
	case kind == input.Relative:
		to.Move(code, value)
	case kind == input.Absolute && code < 2 && d.high[code] > d.low[code]:
		to.Point(code, int32(int64(value-d.low[code])*input.Max/int64(d.high[code]-d.low[code])))
	}
}
