package usb

import (
	"slices"
	"testing"
)

const (
	// QEMU's usb-tablet.
	tabletReports = "\x05\x01\x09\x02\xa1\x01\x09\x01\xa1\x00\x05\x09\x19\x01\x29\x05\x15\x00\x25\x01\x95\x05\x75\x01\x81\x02" +
		"\x95\x01\x75\x03\x81\x01\x05\x01\x09\x30\x09\x31\x15\x00\x26\xff\x7f\x35\x00\x46\xff\x7f\x75\x10\x95\x02\x81\x02" +
		"\x05\x01\x09\x38\x15\x81\x25\x7f\x35\x00\x45\x00\x75\x08\x95\x01\x81\x06\xc0\xc0"
	// The second interface of a Logitech receiver: a mouse with 16 buttons,
	// steps of 12 bits and two wheels, then the volume keys.
	receiverReports = "\x05\x01\x09\x02\xa1\x01\x85\x02\x09\x01\xa1\x00\x05\x09\x19\x01\x29\x10\x15\x00\x25\x01\x95\x10\x75\x01\x81\x02" +
		"\x05\x01\x16\x01\xf8\x26\xff\x07\x75\x0c\x95\x02\x09\x30\x09\x31\x81\x06" +
		"\x15\x81\x25\x7f\x75\x08\x95\x01\x09\x38\x81\x06\x05\x0c\x0a\x38\x02\x95\x01\x81\x06\xc0\xc0" +
		"\x05\x0c\x09\x01\xa1\x01\x85\x03\x75\x10\x95\x02\x15\x01\x26\xff\x02\x19\x01\x2a\xff\x02\x81\x00\xc0"
	gamepadReports = "\x05\x01\x09\x05\xa1\x01\x15\x00\x26\xff\x00\x75\x08\x95\x02\x09\x30\x09\x31\x81\x02\xc0"
)

func TestPointReports(t *testing.T) {
	for _, test := range []struct {
		name, reports string
		report        []byte
		want          Pointed
	}{
		{"tablet", tabletReports, []byte{2, 0xff, 0x7f, 0, 0x40, 0xff}, Pointed{Buttons: 2, Absolute: true, X: 32767, Y: 16384, Wheel: -1}},
		{"receiver", receiverReports, []byte{2, 1, 0, 0xff, 0x2f, 0x00, 1, 0xfe}, Pointed{Buttons: 1, X: -1, Y: 2, Wheel: 1, Pan: -2}},
		{"mouse of three", circuitReports, []byte{2, 5, 0x81, 0x7f}, Pointed{Buttons: 5, X: -127, Y: 127}},
	} {
		var r pointReport
		if !r.parse([]byte(test.reports)) {
			t.Errorf("%s: not found", test.name)
			continue
		}
		if got, ok := r.read(test.report); !ok || got != test.want {
			t.Errorf("%s: %+v, %+v", test.name, got, r)
		}
		if _, ok := r.read(test.report[:len(test.report)-2]); ok {
			t.Errorf("%s: read a short report", test.name)
		}
		if r.id != 0 {
			if _, ok := r.read(slices.Repeat([]byte{9}, 64)); ok {
				t.Errorf("%s: read another report", test.name)
			}
		}
	}
	for _, other := range []string{gamepadReports, boltDescriptor, mouseReports} {
		var r pointReport
		if r.parse([]byte(other)) {
			t.Errorf("found a mouse: %+v", r)
		}
	}
}

// pointHost has a mouse, alone or beside a keyboard.
type pointHost struct {
	keyboardHost
	keyboard bool
	reports  string
	queue    [][]byte
	set      []Request
}

func (h *pointHost) Reset(byte) Speed { h.changed = false; return Full }

func (h *pointHost) Control(d *Device, r Request, b []byte) int {
	switch {
	case r.Type == 0x80 && r.Value == 0x100:
		return copy(b, []byte{18, 1, 0, 2, 0, 0, 0, 64, 0x6d, 4, 0x2b, 0xc5, 0, 1, 1, 2, 0, 1})
	case r.Type == 0x80 && r.Value == 0x200:
		c := []byte{9, 2, 0, 0, 1, 1, 0, 0x80, 50}
		if h.keyboard {
			c = append(c, 9, 4, 0, 0, 1, 3, 1, 1, 0, 9, 0x21, 0x11, 1, 0, 1, 0x22, 59, 0, 7, 5, 0x81, 3, 8, 0, 8)
			c[4]++
		}
		c = append(c, 9, 4, 1, 0, 1, 3, 1, 2, 0, 9, 0x21, 0x11, 1, 0, 1, 0x22, byte(len(h.reports)), 0, 7, 5, 0x82, 3, 20, 0, 2)
		c[2] = byte(len(c))
		return copy(b, c)
	case r == Request{0x81, 6, 0x2200, 1}:
		return copy(b, h.reports)
	case r.Type == 0 && r.Code == 9:
		return 0
	case r.Type == 0x21:
		h.set = append(h.set, r)
		return 0
	}
	return Stalled
}

func (h *pointHost) Transfer(_ *Device, ep *Endpoint, b []byte, _ bool) int {
	if ep.Address != 0x82 || len(h.queue) == 0 {
		return Again
	}
	n := copy(b, h.queue[0])
	h.queue = h.queue[1:]
	return n
}

func TestPointers(t *testing.T) {
	for _, keyboard := range []bool{false, true} {
		h := &pointHost{keyboard: keyboard, reports: receiverReports}
		h.present = true
		var b Bus
		b.Scan(h, 1)
		if d := b.Device(0); b.Errors != 0 || (b.Keyboard != nil) != keyboard || d.Out.Address != 0x82 || !keyboard && d.Kind() != "mouse" {
			t.Fatalf("keyboard %v: errors %d, %+v", keyboard, b.Errors, d)
		}
		if !slices.Contains(h.set, Request{0x21, 11, 1, 1}) {
			t.Error("the mouse stays with the boot protocol")
		}
		var got []Pointed
		feed := func(p Pointed) { got = append(got, p) }
		h.queue = [][]byte{{2, 0, 0, 1, 0, 0, 0, 0}, {3, 0xe9, 0, 0, 0}, {2, 1, 0, 0, 0, 0, 0, 0}}
		b.Pointers(100, feed, false)
		if len(got) != 2 || got[0].X != 1 || got[1].Buttons != 1 {
			t.Fatalf("keyboard %v: %+v", keyboard, got)
		}
		h.present, h.changed = false, true
		b.CheckPorts(1000)
		if !b.Released || b.Count != 0 {
			t.Error("nobody lets go of the button")
		}
	}
}

// boltPointHost is a Logi Bolt receiver with a keyboard and a mouse.
type boltPointHost struct {
	boltHost
	reports string
	queue   [][]byte
}

func (h *boltPointHost) Control(d *Device, r Request, b []byte) int {
	switch r {
	case Request{0x80, 6, 0x200, 0}:
		config := slices.Clone(boltConfig)
		config[9+25+9+7] = byte(len(h.reports)) // of the second interface
		return copy(b, config)
	case Request{0x81, 6, 0x2200, 1}:
		return copy(b, h.reports)
	case Request{0x21, 11, 1, 1}, Request{0x21, 10, 0, 1}:
		return 0
	}
	return h.boltHost.Control(d, r, b)
}

func (h *boltPointHost) Transfer(d *Device, ep *Endpoint, b []byte, in bool) int {
	if ep.Address != 0x82 {
		return h.boltHost.Transfer(d, ep, b, in)
	}
	if len(h.queue) == 0 {
		return Again
	}
	n := copy(b, h.queue[0])
	h.queue = h.queue[1:]
	return n
}

// The receiver's keyboard keeps its own format with a mouse beside it.
func TestBoltMouse(t *testing.T) {
	h := &boltPointHost{boltHost: boltHost{descriptor: boltDescriptor}, reports: receiverReports}
	h.present = true
	var b Bus
	b.Scan(h, 1)
	d := b.Keyboard
	if b.Errors != 0 || d == nil || d.ReportSize() != 16 || d.In.Address != 0x81 || d.Out.Address != 0x82 {
		t.Fatalf("errors %d, %+v", b.Errors, d)
	}
	var moved []Pointed
	var typed []byte
	h.queue = [][]byte{{2, 1, 0, 0xff, 0x2f, 0, 1, 0}, {2, 0, 0, 0, 0, 0, 0, 0}}
	h.rx = make([]byte, 16)
	h.rx[2] = 1 << 1 // j
	b.Pointers(10, func(p Pointed) { moved = append(moved, p) }, false)
	b.PollKeys(10, func(c byte) { typed = append(typed, c) })
	if string(typed) != "j" || !slices.Equal(moved, []Pointed{{Buttons: 1, X: -1, Y: 2, Wheel: 1}, {}}) {
		t.Errorf("typed %q, moved %+v", typed, moved)
	}
}

func TestWatch(t *testing.T) {
	var b Bus
	type change struct {
		key  byte
		down bool
	}
	var got []change
	take := false
	watch := func(key byte, down bool) bool { got = append(got, change{key, down}); return take }
	b.Watch(watch, watch)
	var text []byte
	feed := func(c byte) { text = append(text, c) }
	b.keys.Report([]byte{2, 0, 4, 0, 0, 0, 0, 0}, 0, feed)
	take = true
	b.keys.Report([]byte{2, 0, 5, 4, 0, 0, 0, 0}, 1, feed)
	b.Quiet()
	b.keys.Repeat(5000, feed)
	b.keys.Report([]byte{0, 0, 5, 0, 0, 0, 0, 0}, 1, feed)
	b.keys.reset()
	want := []change{{0xe1, true}, {4, true}, {5, true}, {0xe1, false}, {4, false}, {5, false}}
	if string(text) != "A" || !slices.Equal(got, want) {
		t.Fatalf("%q %v", text, got)
	}
	got, take = nil, false
	for _, c := range []byte("\xe0\x38\x1e\x9e\xe0\xb8") {
		b.PS2.Code(c, 0, feed)
	}
	if want := []change{{0xe6, true}, {4, true}, {4, false}, {0xe6, false}}; !slices.Equal(got, want) {
		t.Fatal(got)
	}
}

func FuzzPointReports(f *testing.F) {
	f.Add([]byte(tabletReports), []byte{0, 1, 2, 3, 4, 5})
	f.Add([]byte(receiverReports), []byte{2, 1, 2, 3, 4, 5, 6, 7})
	f.Add([]byte(circuitReports), []byte{2, 1, 2, 3})
	f.Fuzz(func(t *testing.T, desc, report []byte) {
		var r pointReport
		if r.parse(desc) {
			if r.size > 64 {
				t.Fatalf("%+v", r)
			}
			if p, ok := r.read(report); ok && p.Absolute && (p.X < 0 || p.X > pointedMax || p.Y < 0 || p.Y > pointedMax) {
				t.Fatalf("%+v %+v", r, p)
			}
		}
	})
}
