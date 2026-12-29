package usb

import "testing"

type radioHost struct {
	keyboardHost
	broken bool
}

func (h *radioHost) Reset(byte) Speed       { h.changed = false; return High }
func (h *radioHost) Configure(*Device) bool { return !h.broken }

func (h *radioHost) Control(d *Device, r Request, b []byte) int {
	switch r {
	case Request{0x80, 6, 0x100, 0}:
		return copy(b, []byte{18, 1, 0, 2, 0, 0, 0, 64, 0xda, 0x0b, 0x76, 0x81, 0, 1, 1, 2, 3, 1})
	case Request{0x80, 6, 0x200, 0}:
		return copy(b, []byte{9, 2, 39, 0, 1, 1, 0, 0x80, 50,
			9, 4, 0, 0, 3, 0xff, 0xff, 0xff, 0,
			7, 5, 2, 2, 0, 2, 0, 7, 5, 3, 2, 0, 2, 0, 7, 5, 0x81, 2, 0, 2, 0})
	case Request{0, 9, 1, 0}:
		return 0
	}
	return Failed
}

func TestRadio(t *testing.T) {
	var h radioHost
	h.present = true
	var b Bus
	b.Scan(&h, 1)
	if b.NextRadio() != nil || b.Device(0).Kind() != "not used" {
		t.Fatal("claimed a device without a driver")
	}
	b.MatchRadio = func(vendor, product uint16) bool { return vendor == 0x0bda && product == 0x8176 }
	h.changed, h.broken = true, true
	b.CheckPorts(500)
	if b.Errors == 0 || b.NextRadio() != nil {
		t.Fatal("offered an unconfigured device")
	}
	h.changed, h.broken = true, false
	b.CheckPorts(1000)
	d := b.NextRadio()
	if d == nil || d.Out.Address != 2 || d.In.Address != 0x81 {
		t.Fatal("missing first bulk pair")
	}
	var r Radio
	r.Open(d)
	if b.NextRadio() != nil || !r.Send(make([]byte, 512)) || len(h.sent) != 2 || len(h.sent[1]) != 0 {
		t.Fatal("expected exclusive access and a terminating empty packet")
	}
	h.present = false
	b.CheckPorts(1500)
	if !r.Gone() || b.Device(0) != nil || r.Send([]byte{1}) {
		t.Fatal("still using an unplugged adapter")
	}
	r.Close()
	b.CheckPorts(2000)
	if b.Count != 0 {
		t.Fatal("device slot not released")
	}
}
