package usb

import (
	"bytes"
	"testing"
)

func TestBootKeyboard(t *testing.T) {
	var k Keyboard
	var got bytes.Buffer
	feed := func(c byte) { got.WriteByte(c) }
	report := func(now uint32, mods, key byte) {
		k.Report([]byte{mods, 0, key, 0, 0, 0, 0, 0}, now, feed)
	}
	report(0, 2, 4)
	report(10, 2, 4)
	k.Repeat(449, feed)
	k.Repeat(450, feed)
	report(460, 0, 0)
	k.Repeat(1000, feed)
	for _, v := range [][2]byte{{0, 57}, {0, 5}, {2, 6}, {0, 40}, {2, 30}, {0, 56}, {0, 42}, {0, 82}, {1, 6}, {0x10, 24}, {8, 22}} {
		report(1100, v[0], v[1])
	}
	if got.String() != "AABc\r!/\b\x1b[A\x03\x15" {
		t.Fatalf("key stream %q", got.String())
	}
	got.Reset()
	report(1200, 0, 27)
	report(1300, 0, 1) // rollover must stop repeat
	k.Repeat(2100, feed)
	report(2200, 0, 27)
	if got.String() != "X" {
		t.Fatalf("rollover repeated a held key: %q", got.String())
	}
}

func TestTranslator(t *testing.T) {
	hub := Device{Speed: High, Address: 1}
	sub := Device{Speed: Full, Address: 2, Parent: &hub, Port: 3}
	key := Device{Speed: Low, Address: 3, Parent: &sub, Port: 4}
	if d, p := key.Translator(); d != &hub || p != 3 {
		t.Fatal("wrong high speed hub/port")
	}
	sub.Speed = High
	if d, p := key.Translator(); d != &sub || p != 4 {
		t.Fatal("wrong direct hub")
	}
	if d, _ := sub.Translator(); d != nil {
		t.Fatal("high speed endpoint used a split")
	}
}

func TestCompositeKeyboard(t *testing.T) {
	// Mouse, then keyboard with an OUT endpoint before the input endpoint.
	buf := []byte{9, 2, 48, 0, 2, 1, 0, 0x80, 10,
		9, 4, 0, 0, 1, 3, 1, 2, 0, 7, 5, 0x81, 3, 4, 0, 10,
		9, 4, 2, 0, 2, 3, 1, 1, 0, 7, 5, 1, 3, 1, 0, 10, 7, 5, 0x82, 3, 8, 0, 10}
	var d Device
	if !d.selectConfig(buf, &reportOptions{}) || d.kind != keyboard || d.iface != 2 || d.In.Address != 0x82 {
		t.Fatal("wrong keyboard interface")
	}
	for i := 9; i < len(buf); i++ {
		b := bytes.Clone(buf[:i])
		b[2] = byte(i)
		if new(Device).selectConfig(b, &reportOptions{}) {
			t.Fatalf("accepted truncated configuration at %d", i)
		}
	}
	buf[9] = 0
	if new(Device).selectConfig(buf, &reportOptions{}) {
		t.Fatal("accepted zero length descriptor")
	}
}

type testHost struct {
	sent [][]byte
	rx   []byte
}

func (*testHost) Connected(byte) (bool, bool)     { return false, false }
func (*testHost) Reset(byte) Speed                { return Disconnected }
func (*testHost) Release(*Device)                 {}
func (*testHost) Delay(uint32)                    {}
func (*testHost) Address(*Device) bool            { return true }
func (*testHost) Configure(*Device) bool          { return true }
func (*testHost) Restart(*Device, *Endpoint) bool { return true }
func (h *testHost) Control(_ *Device, r Request, b []byte) int {
	switch {
	case r.Type == 0x80 && r.Code == 6 && r.Value == 0x305: // MAC address string
		b[0], b[1] = 26, 3
		for i, c := range []byte("5254001234aB") {
			b[2+i*2], b[3+i*2] = c, 0
		}
		return len(b)
	case r.Type == 0x21 && r.Code == 0x43: // packet filter
		return 0
	}
	return Failed
}
func (h *testHost) Transfer(_ *Device, ep *Endpoint, b []byte, _ bool) int {
	if ep.Address == 0x81 {
		return copy(b, h.rx)
	}
	if ep.Address != 2 {
		return Failed
	}
	h.sent = append(h.sent, bytes.Clone(b))
	return len(b)
}

func TestEthernet(t *testing.T) {
	var h testHost
	d := Device{Host: &h, Speed: High}
	cfg := []byte{9, 2, 0, 0, 2, 1, 0, 0x80, 0,
		9, 4, 0, 0, 0, 2, 6, 0, 0, 5, 0x24, 0x0f, 5, 0,
		9, 4, 1, 0, 2, 10, 0, 0, 0, 7, 5, 0x81, 2, 0, 2, 0, 7, 5, 2, 2, 0, 2, 0}
	cfg[2] = byte(len(cfg))
	if !d.selectConfig(cfg, &reportOptions{}) || d.kind != ecm {
		t.Fatal("adapter not selected")
	}
	for _, size := range []uint16{0, 17, 128, 511, 513} {
		bad := bytes.Clone(cfg)
		bad[36], bad[37] = byte(size), byte(size>>8)
		if new(Device).selectConfig(bad, &reportOptions{}) {
			t.Fatalf("accepted invalid bulk packet size %d", size)
		}
	}
	var e Ethernet
	if e.Init(nil) || !e.Init(&d) || e.MAC != [6]byte{0x52, 0x54, 0, 0x12, 0x34, 0xab} || !e.LinkUp() {
		t.Fatalf("bad setup, MAC %x", e.MAC)
	}
	// A frame that fills its last packet ends with an empty one.
	for size, packets := range map[int]int{14: 1, 512: 2, 1024: 2, 1514: 1} {
		h.sent = nil
		frame := bytes.Repeat([]byte{0x23}, size)
		if !e.Send(frame) || len(h.sent) != packets || !bytes.Equal(h.sent[0], frame) {
			t.Fatalf("frame of %d bytes sent as %d transfers", size, len(h.sent))
		}
	}
	if e.Send(make([]byte, 13)) || e.Send(make([]byte, 1515)) {
		t.Fatal("sent a frame of a bad size")
	}
	for _, size := range []int{13, 14, 1514, 1515} {
		h.rx = bytes.Repeat([]byte{0x42}, size)
		if got := e.Receive(); (got != nil) != (size >= 14 && size <= 1514) || got != nil && !bytes.Equal(got, h.rx) {
			t.Fatalf("frame of %d bytes received as %d", size, len(got))
		}
	}
}

type keyboardHost struct {
	testHost
	present, changed, boot bool
	releases               int
}

func (h *keyboardHost) Connected(byte) (bool, bool) { return h.present, h.changed }
func (h *keyboardHost) Reset(byte) Speed {
	h.changed, h.boot = false, false
	return Low
}
func (h *keyboardHost) Release(*Device) { h.releases++ }

func (h *keyboardHost) Control(d *Device, r Request, b []byte) int {
	switch {
	case r.Type == 0x80 && r.Code == 6 && r.Value == 0x100:
		return copy(b, []byte{18, 1, 0x10, 1, 0, 0, 0, 8, 1, 2, 3, 4, 0, 1, 0, 0, 0, 1})
	case r.Type == 0x80 && r.Code == 6 && r.Value == 0x200:
		return copy(b, []byte{9, 2, 25, 0, 1, 1, 0, 0x80, 30,
			9, 4, 0, 0, 1, 3, 1, 1, 0, 7, 5, 0x81, 3, 8, 0, 10})
	case r.Type == 0 && r.Code == 9 && r.Value == 1:
		return 0
	case r.Type == 0x21 && r.Code == 11 && r.Value == 0:
		h.boot = true
		return 0
	case r.Type == 0x21 && r.Code == 10:
		return 0
	}
	return Failed
}

func TestKeyboardReconnect(t *testing.T) {
	var b Bus
	var h keyboardHost
	var input bytes.Buffer
	feed := func(c byte) { input.WriteByte(c) }
	b.Scan(&h, 1)
	h.rx = []byte{0, 0, 4, 0, 0, 0, 0, 0}
	// Cycle through more keyboards than there are device slots. Unplug
	// with a key held and ensure no phantom auto-repeat survives removal.
	for i := uint32(0); i < 20; i++ {
		h.present, h.changed = true, true
		b.PollKeys(i*1000, feed)
		if !h.boot || b.Keyboard == nil || b.Keyboard.Address != 1 || b.Count != 1 {
			t.Fatalf("keyboard missing at cycle %d", i)
		}
		h.present, h.changed = false, true
		b.PollKeys(i*1000+500, feed)
		if b.Keyboard != nil || b.Count != 0 || input.Len() != int(i+1) || h.releases != int(i+1) {
			t.Fatalf("disconnect failed at cycle %d: %q", i, input.String())
		}
	}
	if b.Errors != 0 || !bytes.Equal(input.Bytes(), bytes.Repeat([]byte("a"), 20)) {
		t.Fatalf("errors %d, input %q", b.Errors, input.String())
	}
}
