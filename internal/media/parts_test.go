package media

import (
	"encoding/binary"
	"hash/crc32"
	"testing"

	"github.com/adrianliechti/capybara/internal/fs"
)

func partitionTable(gpt bool, logical uint64) *image {
	d := &image{data: make([]byte, 8192*logical)}
	p := d.data
	n := uint64(len(p)) / logical
	p[510], p[511] = 0x55, 0xaa
	copy(p[64*logical+3:], "EXFAT   ")
	copy(p[1024*logical+3:], "NTFS    ")
	if !gpt {
		for i, lba := range []uint32{64, 1024} {
			e := p[446+i*16:]
			e[4] = 7
			binary.LittleEndian.PutUint32(e[8:], lba)
			binary.LittleEndian.PutUint32(e[12:], 512)
		}
		return d
	}
	p[450] = 0xee
	binary.LittleEndian.PutUint32(p[454:], 1)
	binary.LittleEndian.PutUint32(p[458:], uint32(n-1))
	for i := range 2 {
		self, alt, at := uint64(1), n-1, uint64(2)
		if i == 1 {
			self, alt, at = alt, self, n-33
		}
		h := p[self*logical:][:logical]
		copy(h, "EFI PART")
		binary.LittleEndian.PutUint32(h[8:], 1<<16)
		binary.LittleEndian.PutUint32(h[12:], 92)
		binary.LittleEndian.PutUint64(h[24:], self)
		binary.LittleEndian.PutUint64(h[32:], alt)
		binary.LittleEndian.PutUint64(h[40:], 34)
		binary.LittleEndian.PutUint64(h[48:], n-34)
		copy(h[56:], "0123456789abcdef")
		binary.LittleEndian.PutUint64(h[72:], at)
		binary.LittleEndian.PutUint32(h[80:], 128)
		binary.LittleEndian.PutUint32(h[84:], 128)
		table := p[at*logical:][:128*128]
		for j, lba := range []uint64{64, 1024} {
			e := table[j*127*128:]
			e[0], e[16] = 0x80, byte(j+1)
			binary.LittleEndian.PutUint64(e[32:], lba)
			binary.LittleEndian.PutUint64(e[40:], lba+511)
			if j == 1 {
				binary.LittleEndian.PutUint64(e[48:], 1<<60)
			}
		}
		binary.LittleEndian.PutUint32(h[88:], crc32.ChecksumIEEE(table))
		binary.LittleEndian.PutUint32(h[16:], crc32.ChecksumIEEE(h[:92]))
	}
	return d
}

func TestDiscovery(t *testing.T) {
	var buf [4096]byte
	var list [8]Partition
	for _, gpt := range []bool{false, true} {
		d := partitionTable(gpt, sector)
		if n, r := Partitions(d, sector, buf[:], list[:]); n != 2 || r != fs.OK || list[0].First != 64 || list[0].System != "exFAT" ||
			list[1].System != "NTFS" || list[1].First != 1024 || list[1].Sectors != 512 || list[1].ReadOnly != gpt || list[0].ReadOnly {
			t.Fatalf("GPT %t: %d, %v, %v", gpt, n, r, list[:2])
		}
		reject := func() {
			t.Helper()
			if n, r := Partitions(d, sector, buf[:], list[:]); n != 0 || r == fs.OK || d.writes != 0 {
				t.Fatalf("unsafe layout accepted (%d %v)", n, r)
			}
		}
		if gpt {
			for _, at := range []int{512 + 16, 1024 + 33, len(d.data) - 1024, len(d.data) - 512 + 16} {
				d.data[at] ^= 1
				reject()
				d.data[at] ^= 1
			}
		} else {
			// An unknown or overlapping partition is still a boundary.
			d.data[466] = 0x99
			for _, start := range []uint32{0, 64, 575, 8000, 0xfffffffe} {
				binary.LittleEndian.PutUint32(d.data[470:], start)
				reject()
			}
		}
	}
	for _, kind := range []string{"exFAT", "ext4", "NTFS", "APFS"} {
		d := fixture(t, kind)
		if n, r := Partitions(d, sector, buf[:], list[:]); n != 1 || r != fs.OK || list[0].System != kind || list[0].First != 0 || list[0].Sectors != d.Sectors() || list[0].ReadOnly {
			t.Fatalf("whole %s: %d, %v, %v", kind, n, r, list[0])
		}
	}
}

func TestLargeSectorLayout(t *testing.T) {
	var buf [4096]byte
	var list [8]Partition
	for _, gpt := range []bool{true, false} {
		for _, size := range []uint64{1024, 2048, 4096} {
			d := partitionTable(gpt, size)
			n, r := Partitions(d, size, buf[:], list[:])
			if n != 2 || r != fs.OK || list[0].First*sector != 64*size || list[1].First*sector != 1024*size ||
				list[1].Sectors*sector != 512*size || list[1].ReadOnly != gpt {
				t.Fatal(gpt, size, n, r, list[:2])
			}
		}
	}
}

func TestExtendedPartitions(t *testing.T) {
	var buf [4096]byte
	var list [8]Partition
	for _, bad := range []string{"", "cycle", "escape", "overlap", "bad signature", "hidden EBR", "primary overlap"} {
		t.Run(bad, func(t *testing.T) {
			d := &image{data: make([]byte, 4<<20)}
			entry := func(at, slot int, kind byte, start, size uint32) {
				b := d.data[at*512:]
				b[510], b[511] = 0x55, 0xaa
				e := b[446+slot*16:]
				e[4] = kind
				binary.LittleEndian.PutUint32(e[8:], start)
				binary.LittleEndian.PutUint32(e[12:], size)
			}
			entry(0, 0, 0x0f, 100, 6000)
			entry(100, 0, 7, 100, 512)
			entry(100, 1, 0x05, 1000, 3000)
			entry(1100, 0, 0x83, 50, 512)
			entry(1100, 1, 0x05, 2000, 1000)
			entry(2100, 0, 0x83, 70, 512)
			copy(d.data[200*512+3:], "EXFAT   ")
			copy(d.data[1150*512+3:], "NTFS    ")
			copy(d.data[2170*512+3:], "NTFS    ")
			switch bad {
			case "cycle":
				entry(2100, 1, 0x05, 1000, 3000)
			case "escape":
				entry(2100, 0, 7, 4000, 1000)
			case "overlap":
				entry(1100, 2, 0x83, 100, 256)
			case "bad signature":
				d.data[1100*512+510] = 0
			case "hidden EBR":
				entry(100, 0, 7, 10, 1024)
			case "primary overlap":
				entry(0, 1, 0x83, 5000, 32)
			}
			n, r := Partitions(d, sector, buf[:], list[:])
			if bad == "" {
				if n != 3 || r != fs.OK || list[0].First != 200 || list[1].First != 1150 || list[2].First != 2170 {
					t.Fatal(n, r, list[:3])
				}
			} else if n != 0 || r != fs.Corrupt {
				t.Fatal("invalid EBR chain", n, r)
			}
		})
	}
}
