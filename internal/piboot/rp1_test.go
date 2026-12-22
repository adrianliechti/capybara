package piboot

import "testing"

func TestRP1Windows(t *testing.T) {
	// Test the usual Linux mapping and a firmware layout with a nonzero
	// BAR in a different window. Unrelated bus ranges must be ignored.
	reg := map[uintptr]uint32{
		0x4070: 0xfff00000, 0x4080: 0x1f, 0x4084: 0x1f,
		0x4034: 21, 0x4038: 0x10, 0x40b4: 1,
	}
	read := func(at uintptr) uint32 { return reg[at] }
	if cpu, dma := RP1Windows(0, read); cpu != 0x1f00000000 || dma != 0x1000000000 {
		t.Fatalf("base %#x, DMA %#x", cpu, dma)
	}
	reg[0x4010], reg[0x40b4] = 4, 0
	reg[0x4014] = 0x80000000
	reg[0x4074], reg[0x4088], reg[0x408c] = 0x10f01000, 0x1c, 0x1c
	reg[0x40d4], reg[0x40d8], reg[0x410c] = 17, 0x10, 1
	if cpu, dma := RP1Windows(0x80400000, read); cpu != 0x1c10400000 || dma != 0x1000000000 {
		t.Fatalf("relocated base %#x, DMA %#x", cpu, dma)
	}
	for _, bad := range []struct {
		at uintptr
		v  uint32
	}{
		{0x40d4, 0}, {0x40d4, 9}, {0x40d4, 0x100000 | 17}, // missing, too small, misaligned
		{0x410c, 0}, {0x410c, 0x1001}, {0x4110, 1}, // disabled or wrong RAM
		{0x4088, 0x1b}, {0x408c, 0x20}, {0x4074, 0x10601000}, // outside or truncated
	} {
		saved := reg[bad.at]
		reg[bad.at] = bad.v
		if cpu, _ := RP1Windows(0x80400000, read); cpu != 0 {
			t.Errorf("accepted %#x at register %#x", bad.v, bad.at)
		}
		reg[bad.at] = saved
	}
}
