package vm

import "testing"

func TestHWCAP(t *testing.T) {
	none := ^uint64(0)
	for _, test := range []struct {
		name        string
		features    ARM64Features
		caps, caps2 uint64
	}{
		{"baseline", ARM64Features{}, 3, 0},
		{"AES", ARM64Features{ISAR0: 0x10}, 3 | 1<<3, 0},
		{"PMULL", ARM64Features{ISAR0: 0x20}, 3 | 1<<3 | 1<<4, 0},
		{"Cortex-A72", ARM64Features{ISAR0: 0x11120, PFR0: 0x2222}, 0xfb, 0},
		{"SHA512 and atomics", ARM64Features{ISAR0: 0x212120}, 0x1fb | 1<<21, 0},
		{"SHA3", ARM64Features{ISAR0: 1<<32 | 3<<20}, 3 | 1<<17 | 1<<8, 0},
		{"Cortex-A76", ARM64Features{ISAR0: 0x100010211120, ISAR1: 0x100001, PFR0: 0x1100000011112222, MMFR2: 0x1011},
			0xfb | 1<<8 | 1<<9 | 1<<10 | 1<<12 | 1<<15 | 1<<16 | 1<<20, 0},
		{"Armv8.7", ARM64Features{ISAR0: 2 << 52, ISAR1: 1<<52 | 1<<44 | 1<<32 | 2, MMFR1: 1 << 44, MMFR2: 1 << 32},
			3 | 1<<16 | 1<<25 | 1<<27, 1<<0 | 1<<7 | 1<<8 | 1<<13 | 1<<14 | 1<<20},
		{"unknown", ARM64Features{none, none, none, none, none}, 3, 0},
	} {
		if caps, caps2 := test.features.HWCAP(); caps != test.caps || caps2 != test.caps2 {
			t.Errorf("%s: HWCAP %#x, %#x, want %#x, %#x", test.name, caps, caps2, test.caps, test.caps2)
		}
	}
}
