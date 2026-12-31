//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/input"
	"github.com/adrianliechti/capybara/internal/usb"
	"github.com/adrianliechti/capybara/internal/vm"
)

// /dev/input/event0 to event2 are the keyboard, the mouse and the tablet for
// programs. The drivers call keyChanged and pointed. While a program has the
// screen, the keys are for it alone. Otherwise they are for the console, and
// nobody else learns of them.
const eventsPath = "/dev/input/event"

var inputs [input.Devices]input.Device

func findEvents(path []byte, f *description) bool {
	n := len(eventsPath)
	if len(path) != n+1 || string(path[:n]) != eventsPath || path[n] < '0' || path[n] >= '0'+input.Devices {
		return false
	}
	f.kind, f.id = eventsFile, int(path[n]-'0')
	return true
}

func syncInput(device int, now uint64) {
	if inputs[device].Sync(now) {
		wakeReaders()
	}
}

// Only a program that can have the screen reads events, so they are few.
func wakeReaders() {
	for i, p := range processes {
		if p == nil || !p.config.Display || p.app == nil {
			continue
		}
		first := true
		for _, q := range processes[:i] {
			first = first && (q == nil || q.app != p.app)
		}
		if first {
			p.app.wake()
		}
	}
}

func releaseInputs() {
	devices.Quiet()
	for i := range inputs {
		if inputs[i].Release(system.nanoseconds(counter())) {
			wakeReaders()
		}
	}
}

var switchKeys byte // Ctrl and Alt, those that are pressed

// keyChanged learns of every key of any keyboard, by its USB usage. It returns
// true if the key is not for the console. It needs the kernel's lock.
func keyChanged(usage byte, down bool) bool {
	if bit := byte(1) << (usage & 7); usage >= 0xe0 && bit&0x55 != 0 {
		switchKeys &^= bit
		if down {
			switchKeys |= bit
		}
	}
	const control, alt, f1, f2 = 0x11, 0x44, 58, 59
	if down && (usage == f1 || usage == f2) && switchKeys&control != 0 && switchKeys&alt != 0 && cards.shown.memory != nil {
		hideProgram(usage == f1)
		return true
	}
	if !programScreen() {
		return false
	}
	inputs[input.Keyboard].Key(input.Code(usage), down)
	syncInput(input.Keyboard, system.nanoseconds(counter()))
	return true
}

// keyOnUSB comes without the lock.
func keyOnUSB(usage byte, down bool) bool {
	lock()
	taken := keyChanged(usage, down)
	unlock()
	return taken
}

// pointed takes a report of a mouse or a tablet, with the kernel's lock.
func pointed(p usb.Pointed) {
	if !programScreen() {
		return
	}
	device := input.Mouse
	if p.Absolute {
		device = input.Tablet
	}
	d := &inputs[device]
	if p.Absolute {
		d.Point(input.X, p.X)
		d.Point(input.Y, p.Y)
	} else {
		d.Move(input.X, p.X)
		d.Move(input.Y, p.Y)
	}
	d.Move(input.Wheel, p.Wheel)
	d.Move(input.WheelSide, p.Pan)
	for i := range uint16(8) {
		d.Key(input.LeftButton+i, p.Buttons>>i&1 != 0)
	}
	syncInput(device, system.nanoseconds(counter()))
}

func pointedOnUSB(p usb.Pointed) {
	lock()
	pointed(p)
	unlock()
}

func (p *process) readEvents(f *description, addr, size uint64) uint64 {
	const bytes = 24
	d := &inputs[f.id]
	if size < bytes {
		return invalid
	}
	if !d.Ready(f.pos) {
		return again
	}
	out := p.user(addr, min(size/bytes, 64)*bytes, vm.Write)
	if out == nil {
		return badAddress
	}
	n := 0
	for ; n+bytes <= len(out); n += bytes {
		e, ok := d.Next(&f.pos)
		if !ok {
			break
		}
		at := e.Time
		if f.size == 0 { // the clock that the program has chosen
			at += system.wall
		}
		w := (*[bytes / 8]uint64)(unsafe.Pointer(&out[n]))
		w[0], w[1] = at/1e9, at%1e9/1000
		w[2] = uint64(e.Type) | uint64(e.Code)<<16 | uint64(uint32(e.Value))<<32
	}
	p.settle(f)
	return uint64(n)
}

func (p *process) eventsIOCTL(f *description, request, arg uint64) uint64 {
	const unknown = ^uint64(1) // ENOENT
	d := &inputs[f.id]
	size, nr := request>>16&0x3fff, request&0xff
	if request>>8&0xff != 'E' {
		return notTTY
	}
	var bits [input.KeyBytes]byte
	answer := func(b []byte) uint64 {
		n := min(size, uint64(len(b)))
		if n == 0 {
			return 0
		}
		out := p.user(arg, n, vm.Write)
		if out == nil {
			return badAddress
		}
		return uint64(copy(out, b))
	}
	switch request {
	case 0x80044501: // EVIOCGVERSION
		if n := answer([]byte{1, 0, 1, 0}); int64(n) < 0 {
			return n
		}
		return 0
	case 0x80084502: // EVIOCGID, of a virtual device
		if n := answer([]byte{6, 0, 0, 0, byte(f.id + 1), 0, 1, 0}); int64(n) < 0 {
			return n
		}
		return 0
	case 0x40044590: // EVIOCGRAB, what the console gets does not depend on it
		return 0
	case 0x400445a0: // EVIOCSCLOCKID
		b := p.user(arg, 4, vm.Read)
		if b == nil {
			return badAddress
		}
		switch *(*uint32)(unsafe.Pointer(&b[0])) {
		case 0:
			f.size = 0
		case 1, 7: // CLOCK_MONOTONIC, CLOCK_BOOTTIME
			f.size = 1
		default:
			return invalid
		}
		return 0
	}
	if request>>30 != 2 {
		return invalid
	}
	switch {
	case nr == 6: // EVIOCGNAME
		n := copy(bits[:], input.Name(f.id))
		return answer(bits[:n+1])
	case nr == 7 || nr == 8: // EVIOCGPHYS, EVIOCGUNIQ
		return unknown
	case nr == 9: // EVIOCGPROP
		if f.id != input.Keyboard {
			bits[0] = 1 // INPUT_PROP_POINTER
		}
		return answer(bits[:4])
	case nr == 0x18: // EVIOCGKEY
		return answer(d.Keys()[:])
	case nr >= 0x19 && nr <= 0x1b: // lights, sounds and switches
		return answer(bits[:8])
	case nr >= 0x20 && nr < 0x40: // EVIOCGBIT
		input.Codes(f.id, uint16(nr-0x20), &bits)
		return answer(bits[:])
	case nr >= 0x40 && nr < 0x80: // EVIOCGABS
		if f.id != input.Tablet || nr > 0x41 || size < 24 {
			return invalid
		}
		out := p.user(arg, 24, vm.Write)
		if out == nil {
			return badAddress
		}
		*(*[6]int32)(unsafe.Pointer(&out[0])) = [6]int32{d.Place(uint16(nr - 0x40)), 0, input.Max}
		return 0
	}
	return invalid
}
