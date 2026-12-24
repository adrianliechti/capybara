package sdhci

import (
	"slices"
	"testing"
)

func TestModes(t *testing.T) {
	// What a real Pi 4 reports, as in many logs of Linux.
	pi4 := HostModes(0x0000a525)
	if pi4 != 1<<SDR50|1<<DDR50 {
		t.Fatalf("%b", pi4)
	}
	for _, tc := range []struct {
		host, card Modes
		want       Mode
	}{
		{LowVoltage, 0x1f, SDR104},
		{LowVoltage, 0x17, DDR50},
		{LowVoltage, 0x07, SDR50},
		{LowVoltage, 0x03, Default},
		{pi4, 0x1f, DDR50},
		{pi4, 0x0f, SDR50},
		{0, 0x1f, Default},
	} {
		if got := Fastest(tc.host, tc.card); got != tc.want {
			t.Errorf("%b and %b: %v, want %v", tc.host, tc.card, got, tc.want)
		}
	}
}

func TestDivider(t *testing.T) {
	for _, clock := range []uint32{100000000, 150000000, 200000000, 250000000, 500000000} {
		for _, hz := range []uint32{400000, Default.Hz(), HighSpeed.Hz(), SDR50.Hz(), SDR104.Hz()} {
			d := Divider(clock, hz)
			if got := Divided(clock, d); got > hz {
				t.Errorf("%d for %d: divider %d gives %d", clock, hz, d, got)
			}
			if d > 0 && Divided(clock, d-1) <= hz {
				t.Errorf("%d for %d: divider %d is not the fastest", clock, hz, d)
			}
		}
	}
	if Divider(200000000, SDR104.Hz()) != 0 || Divider(200000000, 50000000) != 2 || Divider(100000000, 50000000) != 1 {
		t.Error("wrong divider")
	}
}

func TestRetunePeriod(t *testing.T) {
	for capabilities, want := range map[uint32]uint64{0: 0, 0x100: 1, 0x500: 16, 0xb00: 1024, 0xf00: 0, 0xa525: 0} {
		if got := RetunePeriod(capabilities); got != want {
			t.Errorf("%#x: %d, want %d", capabilities, got, want)
		}
	}
}

func TestWindow(t *testing.T) {
	for _, tc := range []struct {
		name       string
		w          Window
		addr, size uint64
		want       uint32
		ok         bool
	}{
		{"B0", BCM2711(0x27110010), 32 << 20, 2 << 20, 0xc2000000, true},
		{"B0", BCM2711(0x27110010), 1<<30 - 512, 512, 0xfffffe00, true},
		{"B0", BCM2711(0x27110010), 1<<30 - 512, 1024, 0, false},
		{"B0", BCM2711(0x27110010), 2 << 30, 512, 0, false},
		{"C0", BCM2711(0x27110020), 32 << 20, 2 << 20, 32 << 20, true},
		{"C0", BCM2711(0x27110020), 0xfc000000, 512, 0, false},
		{"Pi 5", Direct(), 4<<30 - 512, 512, 0xfffffe00, true},
		{"Pi 5", Direct(), 4 << 30, 512, 0, false},
		{"Pi 5", Direct(), ^uint64(0), 512, 0, false},
	} {
		if got, ok := tc.w.Map(tc.addr, tc.size); got != tc.want || ok != tc.ok {
			t.Errorf("%s: %#x + %#x: %#x %v", tc.name, tc.addr, tc.size, got, ok)
		}
	}
}

func TestDescribe(t *testing.T) {
	for _, tc := range []struct {
		size int
		wide bool
		want []uint32
	}{
		{512, false, []uint32{0x0200_0023, 0x1000, 9, 9, 9, 9}},
		{32 << 10, false, []uint32{0x8000_0023, 0x1000, 9, 9, 9, 9}},
		{64 << 10, false, []uint32{0x8000_0021, 0x1000, 0x8000_0023, 0x9000, 9, 9}},
		{512, true, []uint32{0x0200_0023, 0x1000, 0, 9, 9, 9}},
		{64 << 10, true, []uint32{0x8000_0021, 0x1000, 0, 0x8000_0023, 0x9000, 0}},
		{33 << 10, true, []uint32{0x8000_0021, 0x1000, 0, 0x0400_0023, 0x9000, 0}},
	} {
		table := []uint32{9, 9, 9, 9, 9, 9}
		Describe(table[:TableWords], 0x1000, tc.size, tc.wide)
		if !slices.Equal(table, tc.want) {
			t.Errorf("%d %v: %#x, want %#x", tc.size, tc.wide, table, tc.want)
		}
	}
}
