package vm

import "testing"

func TestHWCAP(t *testing.T) {
	for _, test := range []struct{ isar0, want uint64 }{
		{0, 3},
		{0x10, 3 | 1<<3},
		{0x20, 3 | 1<<3 | 1<<4},
		{0x11120, 0xfb},
		{0x212120, 0x1fb | 1<<21},
		{1<<32 | 3<<20, 3 | 1<<17 | 1<<8},
		{^uint64(0), 3},
	} {
		if got := HWCAP(test.isar0); got != test.want {
			t.Fatalf("ISAR0 %#x: HWCAP %#x, want %#x", test.isar0, got, test.want)
		}
	}
}
