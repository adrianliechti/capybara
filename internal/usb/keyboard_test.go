package usb

import (
	"bytes"
	"testing"
)

// Configuration read from a full-speed Logi Bolt receiver (046d:c548,
// bcdDevice 0501). Keyboard, mouse and vendor interfaces all have 64-byte
// interrupt endpoints. The actual keyboard input report is only 16 bytes.
var boltConfig = []byte{
	9, 2, 84, 0, 3, 1, 4, 0xa0, 49,
	9, 4, 0, 0, 1, 3, 1, 1, 0, 9, 0x21, 0x11, 1, 0, 1, 0x22, 67, 0, 7, 5, 0x81, 3, 64, 0, 1,
	9, 4, 1, 0, 1, 3, 1, 2, 0, 9, 0x21, 0x11, 1, 0, 1, 0x22, 133, 0, 7, 5, 0x82, 3, 64, 0, 1,
	9, 4, 2, 0, 1, 3, 0, 0, 0, 9, 0x21, 0x11, 1, 0, 1, 0x22, 54, 0, 7, 5, 0x83, 3, 64, 0, 1,
}

type boltHost struct {
	keyboardHost
	descriptor string
	protocol   uint16
	idle       uint16
	snapshot   []byte
	denyReport bool
}

func (h *boltHost) Reset(byte) Speed {
	h.changed = false
	return Full
}

func (h *boltHost) Control(d *Device, r Request, b []byte) int {
	switch r {
	case Request{0x80, 6, 0x100, 0}:
		return copy(b, []byte{18, 1, 0, 2, 0, 0, 0, 64, 0x6d, 4, 0x48, 0xc5, 1, 5, 1, 2, 0, 1})
	case Request{0x80, 6, 0x200, 0}:
		return copy(b, boltConfig)
	case Request{0x81, 6, 0x2200, 0}:
		return copy(b, h.descriptor)
	case Request{0x21, 11, 1, 0}, Request{0x21, 11, 0, 0}:
		if h.denyReport && r.Value == 1 {
			return Failed
		}
		h.protocol = r.Value
		return 0
	case Request{0x21, 10, 25 << 8, 0}:
		h.idle = r.Value
		return 0
	case Request{0xa1, 1, 0x100, 0}:
		if h.snapshot == nil {
			return Failed
		}
		return copy(b, h.snapshot)
	}
	return h.keyboardHost.Control(d, r, b)
}

func (h *boltHost) Transfer(d *Device, ep *Endpoint, b []byte, _ bool) int {
	if ep.Address != 0x81 || len(b) != 64 {
		return Failed
	}
	if h.rx == nil {
		return Again
	}
	return copy(b, h.rx)
}

func TestFunctionKeys(t *testing.T) {
	var b Bus
	h := &keyboardHost{present: true}
	b.Scan(h, 1)
	unexpected := func(c byte) { t.Fatalf("function key sent %q to the terminal", c) }
	for i, tc := range []struct{ mods, key, want byte }{
		{0, 59, 2}, {0, 59, 0}, {0, 0, 0}, {2, 59, 0}, {0, 0, 0},
		{0, 69, 12}, {0, 58, 1}, {0, 59, 2},
	} {
		h.rx = []byte{tc.mods, 0, tc.key, 0, 0, 0, 0, 0}
		if got := b.Keys(uint32(i*500), unexpected, i%2 == 1); got != tc.want {
			t.Fatalf("report %d returned F%d, want F%d", i, got, tc.want)
		}
	}
	var bolt Bus
	r := &boltHost{descriptor: boltDescriptor}
	r.present, r.rx = true, make([]byte, 16)
	bolt.Scan(r, 1)
	r.rx[7] = 1 << 7 // usage 59 is bit 55 of the key bitmap
	if bolt.Keys(0, unexpected, false) != 2 || bolt.Keys(500, unexpected, false) != 0 {
		t.Fatal("Bolt F2 missing or repeated")
	}
}

func TestBoltReceiver(t *testing.T) {
	h := &boltHost{descriptor: boltDescriptor}
	h.present = true
	var b Bus
	b.Scan(h, 1)
	if b.Errors != 0 || b.Keyboard == nil || b.Keyboard.ReportSize() != 16 || h.protocol != 1 || h.idle != 25<<8 ||
		b.Keyboard.In.Address != 0x81 || b.Keyboard.iface != 0 {
		t.Fatalf("bad Bolt configuration: %+v", b.Keyboard)
	}
	var input bytes.Buffer
	feed := func(c byte) { input.WriteByte(c) }
	h.rx = make([]byte, 16)
	h.rx[0], h.rx[1] = 2, 1 // Shift+A, bit zero of the first key byte
	b.PollKeys(0, feed)
	b.PollKeys(2, feed)
	h.rx[0], h.rx[1], h.rx[2] = 0, 0, 1<<1 // j
	b.PollKeys(3, feed)
	h.rx[2], h.rx[5] = 0, 1<<4 // Enter
	b.PollKeys(4, feed)
	h.rx[5], h.rx[10] = 0, 1<<6 // up arrow
	b.PollKeys(5, feed)
	h.rx[10], h.rx[0], h.rx[1] = 0, 1, 4 // Ctrl+C
	b.PollKeys(6, feed)
	h.rx[0], h.rx[1], h.rx[15] = 0, 0, 0xff // international keys
	b.PollKeys(7, feed)
	if got := input.String(); got != "Aj\r\x1b[A\x03" || b.HID.Presses != 5 || b.HID.Reports != 7 {
		t.Fatalf("unexpected input %q, stats %+v", got, b.HID)
	}
	h.rx = []byte{0, 0, 4, 0, 0, 0, 0, 0} // a truncated bitmap is not a boot report
	b.PollKeys(8, feed)
	if b.HID.Short != 1 || input.Len() != 7 {
		t.Fatal("truncated report emitted input")
	}
	h.present = false
	b.PollKeys(500, feed)
	if b.Keyboard != nil || b.HID != (KeyboardStats{}) {
		t.Fatal("unplug retained keyboard state")
	}
}

func TestBoltControlRecovery(t *testing.T) {
	h := &boltHost{descriptor: boltDescriptor}
	h.present = true
	var b Bus
	b.Scan(h, 1)
	var out bytes.Buffer
	feed := func(c byte) { out.WriteByte(c) }
	h.rx = make([]byte, 16) // an initial empty interrupt, then silence
	b.PollKeys(0, feed)
	h.rx = nil
	b.PollKeys(1400, feed)
	if b.HID.Probes != 0 {
		t.Fatal("probed before waiting for interrupts")
	}
	h.snapshot = make([]byte, 16)
	b.PollKeys(1500, feed)
	if b.HID.Control || out.Len() != 0 {
		t.Fatal("empty snapshot selected fallback")
	}
	h.snapshot[1] = 1 // a short tap just after the first empty snapshot
	for now := uint32(1501); now < 1541; now++ {
		b.PollKeys(now, feed)
	}
	if !b.HID.Control || out.String() != "a" {
		t.Fatalf("no control fallback: %+v", b.HID)
	}
	b.PollKeys(1612, feed)
	h.snapshot[1] = 0
	b.PollKeys(1624, feed)
	h.snapshot[1] = 2
	b.PollKeys(1636, feed)
	h.snapshot = nil
	b.PollKeys(1648, feed)
	h.rx = make([]byte, 16)
	h.rx[1] = 8
	b.PollKeys(1660, feed)
	if b.HID.Control || out.String() != "abd" || b.HID.ProbeErrors != 1 {
		t.Fatalf("recovery %q %+v", out.String(), b.HID)
	}
}

func TestBoltStaleControlReport(t *testing.T) {
	h := &boltHost{descriptor: boltDescriptor, snapshot: make([]byte, 16)}
	h.present = true
	var b Bus
	b.Scan(h, 1)
	var out bytes.Buffer
	feed := func(c byte) { out.WriteByte(c) }
	b.PollKeys(0, feed)
	h.snapshot[1] = 1
	// The receiver keeps returning the first press in response to
	// GET_REPORT. Only its interrupt endpoint has the release and 'b'.
	for now := uint32(1500); now < 5000; now++ {
		b.PollKeys(now, feed)
	}
	if out.String() != "a" || !b.HID.Control || b.HID.Probes < 100 {
		t.Fatalf("stale snapshot repeated: %q %+v", out.String(), b.HID)
	}
	h.rx = make([]byte, 16)
	b.PollKeys(5012, feed)
	h.rx[1] = 2
	b.PollKeys(5024, feed)
	h.rx[1] = 0
	b.PollKeys(5036, feed)
	if out.String() != "ab" || b.HID.Control || b.HID.Reports != 3 {
		t.Fatalf("interrupt input did not resume: %q %+v", out.String(), b.HID)
	}
}

func TestBoltLostRelease(t *testing.T) {
	h := &boltHost{descriptor: boltDescriptor}
	h.present, h.rx = true, make([]byte, 16)
	var b Bus
	b.Scan(h, 1)
	var out bytes.Buffer
	feed := func(c byte) { out.WriteByte(c) }
	h.rx[1] = 1
	b.PollKeys(0, feed)
	h.rx = nil
	b.PollKeys(450, feed)
	b.PollKeys(1000, feed)
	if out.String() != "a" {
		t.Fatalf("one press repeated without confirmation: %q", out.String())
	}
	h.rx = make([]byte, 16)
	b.PollKeys(1001, feed)
	h.rx[1] = 2
	for now := uint32(1100); now <= 1500; now += 100 {
		b.PollKeys(now, feed)
	}
	h.rx = nil
	b.PollKeys(1550, feed) // holding with fresh reports still repeats
	b.PollKeys(1900, feed) // stale after a lost release
	if out.String() != "abb" {
		t.Fatalf("repeat did not track the last confirmed report: %q", out.String())
	}
}

func TestBoltNoControlSupport(t *testing.T) {
	h := &boltHost{descriptor: boltDescriptor}
	h.present = true
	var b Bus
	b.Scan(h, 1)
	var out bytes.Buffer
	feed := func(c byte) { out.WriteByte(c) }
	b.PollKeys(0, feed)
	b.PollKeys(1500, feed) // receiver rejects GET_REPORT
	b.PollKeys(6499, feed)
	if b.HID.Control || b.HID.Probes != 1 || b.HID.ProbeErrors != 1 {
		t.Fatalf("failed request did not back off: %+v", b.HID)
	}
	h.rx = make([]byte, 16)
	h.rx[1] = 1
	b.PollKeys(6500, feed)
	if b.HID.Probes != 1 || out.String() != "a" {
		t.Fatalf("interrupt input after failed probe: %q %+v", out.String(), b.HID)
	}
}

func TestBoltConcurrentKeys(t *testing.T) {
	var k Keyboard
	var out bytes.Buffer
	feed := func(c byte) { out.WriteByte(c) }
	var bitmap [16]byte
	bitmap[1] = 0xff
	k.boltReport(bitmap[:], 10, feed)
	k.boltReport(bitmap[:], 100, feed)
	k.Repeat(460, feed)
	bitmap[1] = 1
	k.boltReport(bitmap[:], 470, feed)
	k.Repeat(1000, feed)
	if got := out.String(); got != "abcdefghh" {
		t.Fatalf("multiple held keys and repeat: %q", got)
	}
}

func TestBoltBootFallback(t *testing.T) {
	for _, h := range []*boltHost{{descriptor: "different layout"}, {descriptor: boltDescriptor, denyReport: true}} {
		var b Bus
		h.present = true
		h.protocol = 99
		b.Scan(h, 1)
		if b.Keyboard == nil || b.Keyboard.ReportSize() != 8 || h.protocol != 0 {
			t.Fatal("no boot fallback")
		}
		h.rx = make([]byte, 64)
		h.rx[2], h.rx[8] = 4, 5
		var out bytes.Buffer
		b.PollKeys(0, func(c byte) { out.WriteByte(c) })
		if out.String() != "a" {
			t.Fatal("bad padded boot input")
		}
	}
}

// Each layout with its letters, shift, the right Alt key and Caps Lock.
func TestLayouts(t *testing.T) {
	type key struct{ mods, code byte }
	const shift, right, control = 0x02, 0x40, 0x01
	for _, c := range []struct {
		name string
		keys []key
		want string
	}{
		{"us", []key{{0, 28}, {0, 29}, {shift, 31}, {0, 47}, {shift, 56}, {right, 31}, {0, 100}}, "yz@[?\\"},
		{"uk", []key{{0, 28}, {shift, 31}, {shift, 32}, {0, 50}, {shift, 52}, {0, 100}, {shift, 100}}, "y\"£#@\\|"},
		{"de", []key{{0, 28}, {shift, 29}, {right, 20}, {right, 36}, {right, 39}, {right, 45}, {shift, 36}, {0, 47}, {shift, 51}, {0, 45}, {right, 100}, {0, 56}}, "zY@{}\\/üÖß|-"},
		{"ch", []key{{0, 28}, {0, 29}, {right, 31}, {right, 32}, {right, 47}, {right, 48}, {right, 52}, {right, 49}, {0, 47}, {shift, 47}, {0, 51}, {shift, 48}, {0, 49}, {shift, 30}, {right, 100}, {0, 53}}, "zy@#[]{}üèö!$+\\§"},
		{"ch", []key{{0, 57}, {0, 28}, {0, 47}, {0, 45}, {0, 57}, {0, 28}}, "ZÜ'z"},
		{"ch", []key{{control, 6}, {control, 23}, {control, 28}, {control, 48}, {0, 43}, {0, 79}, {0, 80}, {0x04, 4}, {0x08, 4}, {right, 4}}, "\x03\x14\x1a\x1d\t\x1b[C\x1b[D"},
	} {
		var b Bus
		if !b.SetLayout([]byte(c.name)) {
			t.Fatal(c.name)
		}
		var out bytes.Buffer
		for _, k := range c.keys {
			b.keys.Report([]byte{k.mods, 0, k.code, 0, 0, 0, 0, 0}, 0, func(ch byte) { out.WriteByte(ch) })
			b.keys.Report(make([]byte, 8), 0, nil)
		}
		if out.String() != c.want {
			t.Errorf("%s: %q, want %q", c.name, out.String(), c.want)
		}
	}
	for i := range layouts {
		if l := &layouts[i]; len(l.plain) != 23 || len(l.shift) != 23 || len(l.right) != 0 && len(l.right) != 23 {
			t.Error(l.name, len(l.plain), len(l.shift), len(l.right))
		}
	}
	var b Bus
	if b.SetLayout([]byte("fr")) || b.Layout() != "US" {
		t.Error("a layout that does not exist")
	}
}
