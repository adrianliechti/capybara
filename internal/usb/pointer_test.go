package usb

import (
	"bytes"
	"testing"
)

type mouseHost struct{ keyboardHost }

func (h *mouseHost) Control(d *Device, r Request, b []byte) int {
	if r.Type == 0x80 && r.Code == 6 && r.Value == 0x200 {
		return copy(b, []byte{9, 2, 25, 0, 1, 1, 0, 0x80, 30,
			9, 4, 0, 0, 1, 3, 1, 2, 0, 7, 5, 0x81, 3, 4, 0, 10})
	}
	return h.keyboardHost.Control(d, r, b)
}

func TestBootMouse(t *testing.T) {
	var b Bus
	var h mouseHost
	h.present = true
	b.Scan(&h, 1)
	if !h.boot || b.Mouse == nil || b.Keyboard != nil {
		t.Fatal("missing mouse")
	}
	check := func(now uint32, want byte, x, y int8) {
		t.Helper()
		if buttons, dx, dy := b.Pointer(now); buttons != want || dx != x || dy != y {
			t.Fatal(now, buttons, dx, dy)
		}
	}
	h.rx = []byte{0x85, 254, 42, 1}
	check(0, 5, -2, 42)
	check(5, 5, 0, 0)
	h.rx = nil
	check(10, 5, 0, 0)
	h.rx = []byte{0, 8}
	check(20, 5, 0, 0)
	h.rx = []byte{2, 0, 0}
	check(30, 2, 0, 0)
	h.present, h.changed = false, true
	b.CheckPorts(500)
	check(501, 0, 0, 0)
}

func TestPhysicalKeyboard(t *testing.T) {
	var b Bus
	var h keyboardHost
	var keys, text bytes.Buffer
	capture := true
	b.Input().Handle = func(code byte, down bool) bool {
		if down {
			keys.WriteByte('+')
		} else {
			keys.WriteByte('-')
		}
		keys.WriteByte(code)
		return capture
	}
	h.present = true
	b.Scan(&h, 1)
	feed := func(c byte) { text.WriteByte(c) }
	h.rx = []byte{1, 0, 4, 0, 0, 0, 0, 0}
	b.Keys(0, feed, false)
	b.Keys(500, feed, false)
	h.rx[2] = 1 // rollover
	b.Keys(510, feed, false)
	h.rx[2] = 4
	b.Keys(520, feed, false)
	h.present, h.changed = false, true
	b.CheckPorts(550)
	if !bytes.Equal(keys.Bytes(), []byte{'+', 224, '+', 4, '-', 224, '-', 4}) || text.Len() != 0 {
		t.Fatal(keys.Bytes(), text.Bytes())
	}
	capture = false
	b.Input().Key(5, true, 600, feed)
	b.Input().Key(5, false, 610, feed)
	if text.String() != "b" || keys.Len() != 12 {
		t.Fatal(keys.Bytes(), text.Bytes())
	}
}
