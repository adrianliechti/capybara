package block

import (
	"encoding/binary"
	"slices"
	"testing"
)

type memory []byte

func (m memory) Sectors() uint64 { return uint64(len(m) / SectorSize) }
func (m memory) ReadOnly() bool  { return false }
func (m memory) Flush() bool     { return true }
func (m memory) Read(sector uint64, dst []byte) bool {
	return Valid(m.Sectors(), sector, len(dst)) && copy(dst, m[sector*SectorSize:]) == len(dst)
}
func (m memory) Write(sector uint64, src []byte) bool {
	return Valid(m.Sectors(), sector, len(src)) && copy(m[sector*SectorSize:], src) == len(src)
}

func (m memory) put(offset int, text string) { copy(m[offset:], text) }

func (m memory) entry(i int, kind byte, first, sectors uint32) {
	m.put(510, "\x55\xaa")
	e := m[446+16*i:]
	e[4] = kind
	binary.LittleEndian.PutUint32(e[8:], first)
	binary.LittleEndian.PutUint32(e[12:], sectors)
}

func TestParts(t *testing.T) {
	const size = 2 << 20
	const sectors = size / SectorSize
	for name, test := range map[string]struct {
		prepare func(m memory)
		want    []Part
	}{
		"zeros":   {func(m memory) {}, nil},
		"unknown": {func(m memory) { m.put(100, "something") }, nil},
		"stick": {func(m memory) {
			m.entry(0, 7, 64, 1000)
			m.put(64*512+3, "EXFAT   ")
			m.entry(2, 0x83, 2048, 1024)
			m.put(2048*512+1024+56, "\x53\xef")
			m.entry(3, 0x83, sectors+5, 1024) // behind the end
		}, []Part{{64, 1000, "exFAT"}, {2048, 1024, "ext4"}}},
		"file system without a partition": {func(m memory) {
			m.put(82, "FAT32   ")
			m.entry(0, 0x72, 0x20202020, 0x20202020) // its program, not a table
		}, []Part{{0, sectors, "FAT"}}},
		"image of a CD": {func(m memory) { m.put(64*512+1, "CD001") }, []Part{{0, sectors, "ISO 9660"}}},
		"GPT": {func(m memory) {
			m.entry(0, 0xee, 1, sectors-1)
			m.put(512, "EFI PART")
			binary.LittleEndian.PutUint64(m[512+72:], 2)
			binary.LittleEndian.PutUint32(m[512+80:], 128)
			binary.LittleEndian.PutUint32(m[512+84:], 128)
			for i, p := range [...][2]uint64{{40, 99}, {}, {100, 199}, {}, {200, 4000}} {
				if p[0] != 0 {
					e := m[1024+128*i:]
					e[0] = 1
					binary.LittleEndian.PutUint64(e[32:], p[0])
					binary.LittleEndian.PutUint64(e[40:], p[1])
				}
			}
			m.put(100*512+3, "NTFS    ")
			m.put(200*512+32, "NXSB")
		}, []Part{{40, 60, ""}, {100, 100, "NTFS"}, {200, 3801, "APFS"}}},
		"GPT that makes no sense": {func(m memory) {
			m.entry(0, 0xee, 1, sectors-1)
			for i := range 1024 {
				m[512+i] = 0xff
			}
			m.put(512, "EFI PART")
		}, nil},
	} {
		m := make(memory, size)
		test.prepare(m)
		var list [8]Part
		buf := make([]byte, 4096)
		n := Parts(m, buf, list[:])
		if !slices.Equal(list[:n], test.want) {
			t.Errorf("%s: %+v, want %+v", name, list[:n], test.want)
		}
		if few := Parts(m, buf, list[:1]); few != n || n > 0 && list[0] != test.want[0] {
			t.Errorf("%s: %d with a short list", name, few)
		}
		if blank := Blank(m, make([]byte, MaxTransfer)); blank != (name == "zeros") {
			t.Errorf("%s: blank %v", name, blank)
		}
	}
	m := make(memory, 3<<20)
	m[1<<20-1] = 1
	if Blank(m, make([]byte, 3*512)) {
		t.Error("the end of the first MiB does not count")
	}
	m[1<<20-1], m[1<<20] = 0, 1
	if !Blank(m, make([]byte, 3*512)) || !Blank(make(memory, 1024), make([]byte, MaxTransfer)) {
		t.Error("a blank disk is not blank")
	}
	const start = 1 << 20 / SectorSize
	buf := make([]byte, 3*SectorSize)
	if BlankRange(m, buf, start, m.Sectors()) || !BlankRange(m, buf, start+1, m.Sectors()) ||
		BlankRange(m, buf, start+1, m.Sectors()+1) || BlankRange(m, nil, start, m.Sectors()) {
		t.Error("incorrect blank range")
	}
}
