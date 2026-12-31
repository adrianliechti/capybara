// Package input has the machine's keyboard, mouse and tablet the way Linux
// programs know them (evdev). A driver says what has happened, whatever the
// device is connected to. Programs read it from a ring, each at its own pace.
package input

// All keyboards are one for the programs, and so are all mice, and everything
// that points to a place on the screen. They are always there, so nobody has to
// notice when one is plugged in.
const (
	Keyboard = iota
	Mouse
	Tablet
	Devices
)

// Types of events, and codes.
const (
	Sync     = 0
	Key      = 1
	Relative = 2
	Absolute = 3

	Dropped = 3 // of Sync

	X           = 0 // of Relative and Absolute
	Y           = 1
	WheelSide   = 6 // of Relative
	Wheel       = 8
	LeftButton  = 0x110 // of Key
	RightButton = 0x111

	// Max is the end of a tablet's axes, whatever the device has itself.
	Max = 32767
)

const (
	buttons  = 8 // of a mouse or tablet
	KeyBytes = 96
	ring     = 256
)

type Event struct {
	Time       uint64
	Type, Code uint16
	Value      int32
}

type Device struct {
	ring   [ring]Event
	tail   uint64 // events so far
	synced uint64 // those that a Sync event completes
	down   [KeyBytes]byte
	place  [2]int32
}

func (d *Device) put(e Event) {
	d.ring[d.tail%ring] = e
	d.tail++
}

// Down says whether a key is pressed.
func (d *Device) Down(code uint16) bool { return d.down[code/8%KeyBytes]>>(code%8)&1 != 0 }

// Keys returns a bit for each key that is pressed.
func (d *Device) Keys() *[KeyBytes]byte { return &d.down }

// Place returns where a tablet points to.
func (d *Device) Place(axis uint16) int32 { return d.place[axis&1] }

// Key takes a key or a button. It ignores what is not news.
func (d *Device) Key(code uint16, down bool) {
	if code == 0 || int(code) >= 8*KeyBytes || d.Down(code) == down {
		return
	}
	d.down[code/8] ^= 1 << (code % 8)
	e := Event{Type: Key, Code: code}
	if down {
		e.Value = 1
	}
	d.put(e)
}

// Move takes the steps of a mouse or a wheel.
func (d *Device) Move(code uint16, by int32) {
	if by != 0 {
		d.put(Event{Type: Relative, Code: code, Value: by})
	}
}

// Point takes the place of a tablet, on an axis from 0 to Max.
func (d *Device) Point(axis uint16, at int32) {
	at = min(max(at, 0), Max)
	if axis < 2 && d.place[axis] != at {
		d.place[axis] = at
		d.put(Event{Type: Absolute, Code: axis, Value: at})
	}
}

// Sync completes what happened at one time. It says whether that was anything.
func (d *Device) Sync(now uint64) bool {
	if d.tail == d.synced {
		return false
	}
	for i := d.synced; i != d.tail; i++ {
		d.ring[i%ring].Time = now
	}
	d.put(Event{Time: now})
	d.synced = d.tail
	return true
}

// Release lets go of all keys, whose devices or listeners are gone.
func (d *Device) Release(now uint64) bool {
	for code := range uint16(8 * KeyBytes) {
		if d.down[code/8] == 0 {
			continue
		}
		d.Key(code, false)
	}
	return d.Sync(now)
}

// Now is the position of a program that starts to read.
func (d *Device) Now() uint64 { return d.synced }

// Ready says whether there is something to read.
func (d *Device) Ready(pos uint64) bool { return pos != d.synced }

// Next returns the event at a position and moves on. A program that has been
// too slow gets Dropped, and has to ask for the state of the keys.
func (d *Device) Next(pos *uint64) (Event, bool) {
	if *pos == d.synced {
		return Event{}, false
	}
	if d.tail-*pos > ring {
		*pos = d.synced
		return Event{Time: d.ring[(d.synced-1)%ring].Time, Type: Sync, Code: Dropped}, true
	}
	e := d.ring[*pos%ring]
	*pos++
	return e, true
}

// Codes sets a bit for each code of a type of events that a device can have,
// and with the type Sync for the types.
func Codes(device int, kind uint16, bits *[KeyBytes]byte) {
	*bits = [KeyBytes]byte{}
	set := func(code uint16) { bits[code/8] |= 1 << (code % 8) }
	switch kind {
	case Sync:
		set(Sync)
		set(Key)
		switch device {
		case Mouse:
			set(Relative)
		case Tablet:
			set(Relative)
			set(Absolute)
		}
	case Key:
		if device != Keyboard {
			for i := range uint16(buttons) {
				set(LeftButton + i)
			}
			return
		}
		for _, code := range usages {
			if code != 0 {
				set(uint16(code))
			}
		}
		for i := range uint16(8) {
			set(Code(byte(0xe0 + i)))
		}
	case Relative:
		if device == Mouse {
			set(X)
			set(Y)
		}
		if device != Keyboard {
			set(Wheel)
			set(WheelSide)
		}
	case Absolute:
		if device == Tablet {
			set(X)
			set(Y)
		}
	}
}

// Name returns what a device is called.
func Name(device int) string {
	return [Devices]string{"Capybara keyboard", "Capybara mouse", "Capybara tablet"}[device]
}

// The codes of Linux for the keys of a USB keyboard, by usage.
var usages = [...]byte{
	4: 30, 48, 46, 32, 18, 33, 34, 35, 23, 36, 37, 38, 50, // A to M
	49, 24, 25, 16, 19, 31, 20, 22, 47, 17, 45, 21, 44, // N to Z
	2, 3, 4, 5, 6, 7, 8, 9, 10, 11, // 1 to 0
	28, 1, 14, 15, 57, // Enter, Escape, Backspace, Tab, Space
	12, 13, 26, 27, 43, 43, 39, 40, 41, 51, 52, 53, 58, // - to Caps Lock
	59, 60, 61, 62, 63, 64, 65, 66, 67, 68, 87, 88, // F1 to F12
	99, 70, 119, 110, 102, 104, 111, 107, 109, 106, 105, 108, 103, // Print to Up
	69, 98, 55, 74, 78, 96, 79, 80, 81, 75, 76, 77, 71, 72, 73, 82, 83, // the block of numbers
	86, 127, 116, 117, // the key beside the left Shift, Menu, Power, =
	183, 184, 185, 186, 187, 188, 189, 190, 191, 192, 193, 194, // F13 to F24
	0x7f: 113, 0x80: 115, 0x81: 114, // Mute, louder, quieter
	0x87: 89, 0x88: 93, 0x89: 124, 0x8a: 92, 0x8b: 94, // Japanese
	0x90: 122, 0x91: 123, // Korean
}

var modifiers = [8]byte{29, 42, 56, 125, 97, 54, 100, 126}

// Code returns the code for the usage of a key, or zero.
func Code(usage byte) uint16 {
	if usage >= 0xe0 && usage < 0xe8 {
		return uint16(modifiers[usage-0xe0])
	}
	if int(usage) < len(usages) {
		return uint16(usages[usage])
	}
	return 0
}

// Usage is the reverse of Code.
func Usage(code uint16) byte {
	if code == 0 {
		return 0
	}
	for i, m := range modifiers {
		if uint16(m) == code {
			return 0xe0 + byte(i)
		}
	}
	for i, u := range usages {
		if uint16(u) == code {
			return byte(i)
		}
	}
	return 0
}
