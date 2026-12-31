package input

import "testing"

func TestCodes(t *testing.T) {
	// From linux/input-event-codes.h, beside usages of the HID tables.
	for usage, code := range map[byte]uint16{
		4: 30, 0x10: 50, 0x1d: 44, 0x1e: 2, 0x27: 11, 0x28: 28, 0x29: 1, 0x2a: 14, 0x2c: 57, 0x2d: 12,
		0x31: 43, 0x33: 39, 0x38: 53, 0x39: 58, 0x3a: 59, 0x45: 88, 0x46: 99, 0x4c: 111, 0x4f: 106,
		0x50: 105, 0x51: 108, 0x52: 103, 0x53: 69, 0x54: 98, 0x58: 96, 0x59: 79, 0x62: 82, 0x63: 83,
		0x64: 86, 0x65: 127, 0x68: 183, 0x73: 194, 0xe0: 29, 0xe1: 42, 0xe3: 125, 0xe6: 100, 0: 0, 0xff: 0,
	} {
		if got := Code(usage); got != code {
			t.Errorf("usage %#x is %d, not %d", usage, got, code)
		}
		if usage != 0 && usage != 0xff && usage != 0x31 && Usage(code) != usage {
			t.Errorf("code %d is usage %#x, not %#x", code, Usage(code), usage)
		}
	}
	seen := map[uint16]byte{}
	for u := range 256 {
		if c := Code(byte(u)); c != 0 && c != 43 {
			if seen[c] != 0 {
				t.Errorf("%#x and %#x have the same code", u, seen[c])
			}
			seen[c] = byte(u)
		}
	}
}

func read(d *Device, pos *uint64) (events []Event) {
	for {
		e, ok := d.Next(pos)
		if !ok {
			return
		}
		events = append(events, e)
	}
}

func TestRing(t *testing.T) {
	var d Device
	pos := d.Now()
	d.Key(30, true)
	d.Key(30, true)
	if d.Ready(pos) {
		t.Fatal("ready before the end of the event")
	}
	if !d.Sync(7) || d.Sync(8) || !d.Ready(pos) || !d.Down(30) {
		t.Fatal("sync")
	}
	got := read(&d, &pos)
	if len(got) != 2 || got[0] != (Event{7, Key, 30, 1}) || got[1] != (Event{Time: 7}) {
		t.Fatal(got)
	}
	d.Key(48, true)
	if !d.Release(9) || d.Down(30) || d.Down(48) {
		t.Fatal("release")
	}
	if got = read(&d, &pos); len(got) != 4 {
		t.Fatal(got)
	}
	for range ring {
		d.Move(X, 1)
		d.Sync(10)
	}
	if got = read(&d, &pos); len(got) != 1 || got[0].Code != Dropped {
		t.Fatal(got)
	}
	d.Point(Y, 2*Max)
	d.Point(Y, Max)
	d.Sync(11)
	if got = read(&d, &pos); len(got) != 2 || got[0] != (Event{11, Absolute, Y, Max}) || d.Place(Y) != Max {
		t.Fatal(got)
	}
}
