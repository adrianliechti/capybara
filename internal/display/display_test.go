package display

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestBlit(t *testing.T) {
	// A 3x2 image scaled 2x. Extra pixels on all four edges
	// and padding at the end of each scanline must stay untouched.
	for _, tt := range []struct {
		name          string
		half, swapped bool
		red, blue     uint32
	}{
		{"XRGB", false, false, 0xffff0000, 0xff0000ff},
		{"XBGR", false, true, 0xff0000ff, 0xffff0000},
		{"RGB565", true, false, 0xf800, 0x001f},
		{"BGR565", true, true, 0x001f, 0xf800},
	} {
		t.Run(tt.name, func(t *testing.T) {
			size := 4
			if tt.half {
				size = 2
			}
			s := Surface{Width: 8, Height: 7, Pitch: 9 * size, Half: tt.half, Swapped: tt.swapped}
			s.Data = bytes.Repeat([]byte{0xa5}, s.Height*s.Pitch)
			want := bytes.Clone(s.Data)
			for y := 1; y <= 4; y++ {
				for x := 1; x <= 6; x++ {
					c := tt.red
					if (x > 2) != (y > 2) {
						c = tt.blue
					}
					pos := want[y*s.Pitch+x*size:]
					if tt.half {
						binary.LittleEndian.PutUint16(pos, uint16(c))
					} else {
						binary.LittleEndian.PutUint32(pos, c)
					}
				}
			}
			s.Blit([]uint32{0xff0000, 0xff, 0xff, 0xff, 0xff0000, 0xff0000}, 3, 2)
			if !bytes.Equal(s.Data, want) {
				t.Fatalf("blit: %x, want %x", s.Data, want)
			}
			if tt.half && s.Color(0x00ff00) != 0x07e0 {
				t.Fatal("green channel")
			}
		})
	}
}

func TestQueue(t *testing.T) {
	var q Queue
	var dst [MaxEvents]Event
	for i := range 2 * MaxEvents {
		q.Push(Event{Kind: Motion, Value: int32(i)})
		if i%16 == 15 {
			if n := q.Read(dst[:16]); n != 16 {
				t.Fatal(n)
			}
			for j, e := range dst[:16] {
				if e.Kind != Motion || e.Value != int32(i-15+j) {
					t.Fatal(i, j, e)
				}
			}
		}
	}
	for range MaxEvents {
		q.Push(Event{Kind: Key, Code: 4, Value: 1})
	}
	last := Event{Kind: Button, Code: 2}
	q.Push(last)
	if q.Read(nil) != 0 || q.Read(dst[:]) != 2 || dst[0] != (Event{Kind: Reset}) || dst[1] != last || q.Read(dst[:]) != 0 {
		t.Fatal(dst[:2])
	}
}
