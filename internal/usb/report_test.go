package usb

import (
	"bytes"
	"testing"
)

// What CircuitPython has by default: a keyboard, a mouse and the volume keys in
// one interface without the boot protocol, each with a report of its own.
const circuitReports = "\x05\x01\x09\x06\xa1\x01\x85\x01\x05\x07\x19\xe0\x29\xe7\x15\x00\x25\x01\x75\x01\x95\x08\x81\x02" +
	"\x95\x01\x75\x08\x81\x01\x95\x03\x75\x01\x05\x08\x19\x01\x29\x05\x91\x02\x95\x01\x75\x05\x91\x01" +
	"\x95\x06\x75\x08\x15\x00\x26\xff\x00\x05\x07\x19\x00\x2a\xff\x00\x81\x00\xc0" +
	"\x05\x01\x09\x02\xa1\x01\x09\x01\xa1\x00\x85\x02\x05\x09\x19\x01\x29\x05\x15\x00\x25\x01\x95\x05\x75\x01\x81\x02" +
	"\x95\x01\x75\x03\x81\x01\x05\x01\x09\x30\x09\x31\x15\x81\x25\x7f\x75\x08\x95\x02\x81\x06\xc0\xc0" +
	"\x05\x0c\x09\x01\xa1\x01\x85\x03\x75\x10\x95\x01\x15\x01\x26\x8c\x02\x19\x01\x2a\x8c\x02\x81\x00\xc0"

const mouseReports = "\x05\x01\x09\x02\xa1\x01\x05\x09\x19\x01\x29\x08\x15\x00\x25\x01\x95\x08\x75\x01\x81\x02\xc0"

type reportHost struct {
	keyboardHost
	reports    string
	disk       bool
	mouseFirst bool
}

func (h *reportHost) Reset(byte) Speed { h.changed = false; return Full }

func (h *reportHost) Control(d *Device, r Request, b []byte) int {
	switch {
	case r.Type == 0x80 && r.Value == 0x100:
		return copy(b, []byte{18, 1, 0, 2, 0xef, 2, 1, 64, 0x9a, 0x23, 0xf4, 0x80, 0, 1, 1, 2, 3, 1})
	case r.Type == 0x80 && r.Value == 0x200:
		c := []byte{9, 2, 0, 0, 4, 1, 0, 0x80, 50,
			8, 11, 0, 2, 2, 2, 0, 0, 9, 4, 0, 0, 1, 2, 2, 0, 4, 5, 0x24, 0, 0x10, 1, 7, 5, 0x81, 3, 64, 0, 16,
			9, 4, 1, 0, 2, 10, 0, 0, 5, 7, 5, 2, 2, 64, 0, 0, 7, 5, 0x82, 2, 64, 0, 0}
		if h.disk {
			c = append(c, 9, 4, 2, 0, 2, 8, 6, 0x50, 6, 7, 5, 0x83, 2, 64, 0, 0, 7, 5, 3, 2, 64, 0, 0)
		}
		if h.mouseFirst {
			c = append(c, 9, 4, 4, 0, 1, 3, 0, 0, 0, 9, 0x21, 0x11, 1, 0, 1, 0x22, byte(len(mouseReports)), 0,
				7, 5, 0x85, 3, 64, 0, 8)
			c[4]++
		}
		c = append(c, 9, 4, 3, 0, 2, 3, 0, 0, 7, 9, 0x21, 0x11, 1, 0, 1, 0x22, byte(len(h.reports)), 0,
			7, 5, 0x84, 3, 64, 0, 8, 7, 5, 4, 3, 64, 0, 8)
		c[2] = byte(len(c))
		return copy(b, c)
	case r == Request{0x81, 6, 0x2200, 4}:
		return copy(b, mouseReports)
	case r == Request{0x81, 6, 0x2200, 3}:
		return copy(b, h.reports)
	case r.Type == 0 && r.Code == 9:
		return 0
	}
	return Stalled // such as SET_PROTOCOL and SET_IDLE
}

func (h *reportHost) Transfer(_ *Device, ep *Endpoint, b []byte, _ bool) int {
	if ep.Address != 0x84 || h.rx == nil {
		return Again
	}
	n := copy(b, h.rx)
	h.rx = nil
	return n
}

func TestKeyboardWithoutBootProtocol(t *testing.T) {
	for _, disk := range []bool{false, true} {
		h := &reportHost{reports: circuitReports, disk: disk}
		h.present = true
		var b Bus
		var input bytes.Buffer
		b.Scan(h, 1)
		if b.Errors != 0 || b.Keyboard == nil || b.Keyboard.keys != (keyReport{1, 1, 3, 6}) {
			t.Fatalf("errors %d, %+v", b.Errors, b.Keyboard)
		}
		now := uint32(0)
		for _, report := range [][]byte{
			{1, 2, 0, 4, 0, 0, 0, 0, 0}, {3, 0xe9, 0}, {1, 0, 0, 0, 0, 0, 0, 0, 0}, {2, 1, 4, 5},
			{1, 0, 0, 5, 6, 0, 0, 0, 0}, {1, 0}, {1, 0, 0, 0, 0, 0, 0, 0, 0}, {1, 0, 0, 40, 0, 0, 0, 0, 0},
		} {
			h.rx = report
			now += 20
			b.Keys(now, func(c byte) { input.WriteByte(c) }, false)
		}
		if input.String() != "Abc\r" || b.HID.Presses != 4 {
			t.Errorf("typed %q, %+v", &input, b.HID)
		}
	}
}

func TestMouseBeforeKeyboard(t *testing.T) {
	h := &reportHost{reports: circuitReports, disk: true, mouseFirst: true}
	h.present = true
	var b Bus
	b.Scan(h, 1)
	if b.Errors != 0 || b.Keyboard == nil || b.Keyboard.iface != 3 || b.Keyboard.In.Address != 0x84 {
		t.Fatal("did not find the keyboard after another HID interface")
	}
}

func TestNoKeyboard(t *testing.T) {
	for _, disk := range []bool{false, true} {
		h := &reportHost{reports: mouseReports, disk: disk}
		h.present = true
		var b Bus
		b.Scan(h, 1)
		if d := b.NextDisk(); b.Errors != 0 || b.Keyboard != nil || (d != nil) != disk || disk && (d.In.Address != 0x83 || d.iface != 2) {
			t.Errorf("disk %v: errors %d, keyboard %v, found %+v", disk, b.Errors, b.Keyboard, d)
		}
	}
}

func TestKeyboardReportID(t *testing.T) {
	// An unrelated input report inside a global push/pop must not change
	// which keyboard report owns the array that follows it.
	desc := []byte("\x85\xf1\x05\x07\x19\xe0\x75\x01\x95\x08\x81\x02" +
		"\xa4\x85\x02\x05\x01\x75\x08\x95\x01\x81\x02\xb4" +
		"\x75\x08\x95\x06\x81\x00")
	var keys keyReport
	if !keys.parse(desc) || keys != (keyReport{0xf1, 1, 2, 6}) {
		t.Fatal(keys)
	}
}

func FuzzReports(f *testing.F) {
	f.Add([]byte(circuitReports), []byte{1, 0, 0, 4, 0, 0, 0, 0, 0})
	f.Add([]byte(boltDescriptor), []byte{0})
	f.Fuzz(func(t *testing.T, desc, report []byte) {
		var r keyReport
		var out [8]byte
		if r.parse(desc) {
			if r.count == 0 || r.count > 6 || r.size() > 64 {
				t.Fatalf("%+v", r)
			}
			r.boot(report, &out)
		}
	})
}
