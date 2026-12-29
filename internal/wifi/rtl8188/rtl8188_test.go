package rtl8188

import (
	"bytes"
	"testing"
)

type fake struct {
	in  []byte
	out []byte
}

func (*fake) Read(uint16, []byte) bool  { return true }
func (*fake) Write(uint16, []byte) bool { return true }
func (f *fake) Send(b []byte) bool      { f.out = append([]byte(nil), b...); return true }
func (f *fake) Receive(b []byte) int    { n := copy(b, f.in); f.in = nil; return n }
func (*fake) Wait(uint32)               {}
func (*fake) Random([]byte)             {}

type unplugged struct{ fake }

func (*unplugged) Write(uint16, []byte) bool { return false }

func TestSetMAC(t *testing.T) {
	address := [6]byte{2, 3, 4, 5, 6, 7}
	d := &Driver{bus: &unplugged{}}
	if d.SetMAC(address) || d.MAC == address {
		t.Fatal("accepted an address after a failed transfer")
	}
	d = &Driver{bus: &fake{}}
	if !d.SetMAC(address) || d.MAC != address {
		t.Fatal("could not set the address")
	}
}

// line makes a received frame, with 32 bytes about its signal.
func line(frame []byte, rate byte, flags uint32, signal [32]byte) []byte {
	b := make([]byte, 24)
	put32(b, uint32(len(frame))|4<<16|1<<26|flags)
	b[12] = rate
	b = append(append(b, signal[:]...), frame...)
	return append(b, make([]byte, -len(b)&127)...)
}

func TestReceive(t *testing.T) {
	one, two := bytes.Repeat([]byte{1}, 30), bytes.Repeat([]byte{2}, 200)
	batch := line(one, 11, 0, [32]byte{4: 100})
	batch = append(batch, line(one, 11, 1<<14, [32]byte{})...) // damaged
	batch = append(batch, line(two, 0, 0, [32]byte{5: 0x80 | 20})...)
	d := &Driver{bus: &fake{in: batch}}
	if f, s := d.Receive(); !bytes.Equal(f, one) || s != -60 {
		t.Errorf("first: %x, %d dBm", f, s)
	}
	if f, s := d.Receive(); !bytes.Equal(f, two) || s != -46 {
		t.Errorf("second: %x, %d dBm", f, s)
	}
	if f, _ := d.Receive(); f != nil {
		t.Errorf("a third: %x", f)
	}
}

func FuzzReceive(f *testing.F) {
	f.Add(line(make([]byte, 40), 1, 0, [32]byte{}))
	f.Fuzz(func(t *testing.T, b []byte) {
		d := &Driver{bus: &fake{in: b}}
		for n := 0; ; n++ {
			if frame, _ := d.Receive(); frame == nil {
				return
			}
			if n > len(d.in)/statusLine {
				t.Fatal("no end")
			}
		}
	})
}

func TestSend(t *testing.T) {
	bus := &fake{}
	d := &Driver{bus: bus}
	data := make([]byte, 60)
	data[0] = 8
	for _, frame := range [][]byte{data, make([]byte, 30)} {
		if !d.Send(frame) {
			t.Fatal("not sent")
		}
		var sum uint16
		for i := 0; i < headerSize; i += 2 {
			sum ^= uint16(bus.out[i]) | uint16(bus.out[i+1])<<8
		}
		if sum != 0 || int(get32(bus.out)&0xffff) != len(frame) || !bytes.Equal(bus.out[headerSize:], frame) {
			t.Errorf("sent %x", bus.out)
		}
	}
	if d.Send(make([]byte, 2100)) {
		t.Error("sent a frame that is too long")
	}
}
