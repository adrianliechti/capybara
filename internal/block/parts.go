package block

// A Part is a partition, or a file system that has the whole disk.
type Part struct {
	First, Sectors uint64
	System         string // what is on it, or nothing if that is unknown
}

const partBuffer = 8 * SectorSize

// Parts tells what is on a disk, for somebody who is about to erase it. It
// fills the list, and returns how many parts there are, which can be more. The
// buffer has at least 4 KiB.
func Parts(d Device, buf []byte, list []Part) int {
	buf = buf[:partBuffer]
	n := 0
	add := func(first, sectors uint64) {
		if n < len(list) {
			list[n] = Part{First: first, Sectors: sectors}
		}
		n++
	}
	whole := system(d, 0, buf)
	switch {
	case whole != "":
		add(0, d.Sectors())
	case !d.Read(0, buf[:SectorSize]) || little(buf[510:], 2) != 0xaa55:
		return 0
	default:
		var table [4][16]byte
		for i := range table {
			copy(table[i][:], buf[446+16*i:])
		}
		for i := range table {
			e := table[i][:]
			kind, first, sectors := e[4], little(e[8:], 4), little(e[12:], 4)
			if kind == 0xee && d.Read(1, buf[:SectorSize]) && string(buf[:8]) == "EFI PART" {
				at, count, size := little(buf[72:], 8), little(buf[80:], 4), little(buf[84:], 4)
				if size < 128 || size > 4096 || size&(size-1) != 0 || at > d.Sectors() {
					return n
				}
				last := ^uint64(0)
				for i := range min(count, 128) {
					if sector := at + i*size/SectorSize; sector != last {
						if last = sector; !d.Read(sector, buf[:SectorSize]) {
							break
						}
					}
					e := buf[i*size%SectorSize:]
					if start, end := little(e[32:], 8), little(e[40:], 8); little(e, 8)|little(e[8:], 8) != 0 && end >= start {
						add(start, end-start+1)
					}
				}
				break
			}
			if kind != 0 && sectors != 0 && first < d.Sectors() {
				add(first, sectors)
			}
		}
	}
	for i := range list[:min(n, len(list))] {
		list[i].System = system(d, list[i].First, buf)
	}
	return n
}

// system finds out what is in the partition that starts at a sector.
func system(d Device, first uint64, buf []byte) string {
	if first >= d.Sectors() || d.Sectors()-first < partBuffer/SectorSize || !d.Read(first, buf) {
		return ""
	}
	at := func(offset int, text string) bool { return string(buf[offset:offset+len(text)]) == text }
	switch {
	case at(3, "EXFAT   "):
		return "exFAT"
	case at(3, "NTFS    "):
		return "NTFS"
	case at(54, "FAT") || at(82, "FAT32"):
		return "FAT"
	case at(1024+56, "\x53\xef"):
		return "ext4"
	case at(1024, "H+") || at(1024, "HX"):
		return "HFS+"
	case at(32, "NXSB"):
		return "APFS"
	case at(0, "XFSB"):
		return "XFS"
	case at(0, "LUKS\xba\xbe"):
		return "LUKS"
	case at(4086, "SWAPSPACE2"):
		return "swap"
	}
	// The image of a CD has its first words after 32 KiB.
	if d.Sectors()-first > 64 && d.Read(first+64, buf[:SectorSize]) && at(1, "CD001") {
		return "ISO 9660"
	}
	return ""
}

func little(b []byte, size int) (v uint64) {
	for i := size - 1; i >= 0; i-- {
		v = v<<8 | uint64(b[i])
	}
	return v
}

// Blank tells whether the first MiB of a disk has only zeros. That is where
// every partition table and file system begins.
func Blank(d Device, buf []byte) bool {
	return BlankRange(d, buf, 0, min(d.Sectors(), 1<<20/SectorSize))
}

// BlankRange checks that all sectors in [first, end) read as zeros.
func BlankRange(d Device, buf []byte, first, end uint64) bool {
	if first > end || end > d.Sectors() || len(buf) < SectorSize {
		return false
	}
	for at := first; at < end; {
		n := min(uint64(len(buf)/SectorSize), end-at, MaxTransfer/SectorSize)
		if !d.Read(at, buf[:n*SectorSize]) {
			return false
		}
		for _, b := range buf[:n*SectorSize] {
			if b != 0 {
				return false
			}
		}
		at += n
	}
	return true
}
