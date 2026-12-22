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
	if !d.selectConfig(buf) || d.kind != keyboard || d.iface != 2 || d.In.Address != 0x82 {
		t.Fatal("wrong keyboard interface")
	}
	for i := 9; i < len(buf); i++ {
		b := bytes.Clone(buf[:i])
		b[2] = byte(i)
		if new(Device).selectConfig(b) {
			t.Fatalf("accepted truncated configuration at %d", i)
		}
	}
	buf[9] = 0
	if new(Device).selectConfig(buf) {
		t.Fatal("accepted zero length descriptor")
	}
}

type testHost struct {
	registers map[uint16]uint32
	phy       [32]uint32
	tx, rx    []byte
}

func (*testHost) Connected(byte) (bool, bool) { return false, false }
func (*testHost) Reset(byte) Speed            { return Disconnected }
func (*testHost) Release(*Device)             {}
func (*testHost) Delay(uint32)                {}
func (*testHost) Address(*Device) bool        { return true }
func (*testHost) Configure(*Device) bool      { return true }
func (h *testHost) Control(_ *Device, r Request, b []byte) int {
	switch {
	case r.Type == 0x40 && r.Code == 0xa0 && len(b) == 4:
		h.registers[r.Index] = le32(b)
		if r.Index == 0x114 && le32(b)>>11 == 1 && le32(b)&3 == 1 {
			h.registers[0x118] = h.phy[le32(b)>>6&31]
			h.registers[r.Index] &^= 1
		}
	case r.Type == 0xc0 && r.Code == 0xa1 && len(b) == 4:
		if r.Index == 0x14 {
			h.registers[0x14] &^= 8
		}
		put32(b, h.registers[r.Index])
	default:
		return Failed
	}
	return len(b)
}
func (h *testHost) Transfer(_ *Device, ep *Endpoint, b []byte) int {
	if ep.Address == 0x81 {
		return copy(b, h.rx)
	}
	if ep.Address != 2 {
		return Failed
	}
	h.tx = bytes.Clone(b)
	return len(b)
}

func TestLAN9514(t *testing.T) {
	h := testHost{registers: make(map[uint16]uint32)}
	d := Device{Host: &h, Speed: High, Vendor: 0x0424, Product: 0xec00}
	cfg := []byte{9, 2, 39, 0, 1, 1, 0, 0x80, 0,
		9, 4, 0, 0, 3, 0xff, 0, 0, 0, 7, 5, 0x81, 2, 0, 2, 0, 7, 5, 2, 2, 0, 2, 0, 7, 5, 0x83, 3, 16, 0, 1}
	if !d.selectConfig(cfg) || d.kind != lan95 {
		t.Fatal("LAN9514 not selected")
	}
	for _, size := range []uint16{0, 17, 128, 511, 513} {
		bad := bytes.Clone(cfg)
		bad[22], bad[23] = byte(size), byte(size>>8)
		if d.selectConfig(bad) {
			t.Fatalf("accepted invalid bulk packet size %d", size)
		}
	}
	var e Ethernet
	mac := [6]byte{0xb8, 0x27, 0xeb, 0x12, 0x34, 0x56}
	if !e.Init(&d, mac) || h.registers[0x108] != 0x12eb27b8 || h.registers[0x104] != 0x5634 ||
		h.registers[0x100]&12 != 12 || h.registers[0x14]&0x1000 == 0 || h.registers[0x10] != 4 {
		t.Fatal("bad MAC configuration")
	}
	if e.LinkUp() {
		t.Fatal("reported carrier without a cable")
	}
	h.phy[1], h.phy[31] = 0x24, 0x1008
	if !e.LinkUp() || h.registers[0x100] != 0x80000c {
		t.Fatal("half duplex link")
	}
	h.phy[31] = 0x1018
	if !e.LinkUp() || h.registers[0x100] != 0x10000c {
		t.Fatal("full duplex link")
	}
	frame := bytes.Repeat([]byte{0x23}, 1514)
	if !e.Send(frame) || !bytes.Equal(h.tx[8:], frame) || le32(h.tx) != 0x3000|1514 || le32(h.tx[4:]) != 1514 {
		t.Fatal("invalid TX record")
	}
	h.rx = make([]byte, len(frame)+8)
	put32(h.rx, uint32(len(frame)+4)<<16)
	copy(h.rx[4:], frame)
	if !bytes.Equal(e.Receive(), frame) {
		t.Fatal("RX failed")
	}
	h.rx[1] = 0x80
	if e.Receive() != nil {
		t.Fatal("accepted frame with error summary")
	}
	h.rx[1] = 0
	h.rx = h.rx[:len(h.rx)-1]
	if e.Receive() != nil {
		t.Fatal("accepted truncated frame")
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
