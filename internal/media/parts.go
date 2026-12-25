package media

import (
	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

// Partition carries the read-only attribute from GPT.
type Partition struct {
	block.Part
	ReadOnly bool
	skip     bool // reserved metadata or another storage layer
}

// Partitions is deliberately stricter than block.Parts (which supplies
// hints before an erase). Validate the *whole* layout, including partitions
// we won't mount, before exposing any writable block range. The caller
// supplies at least one page of transfer space. Partition tables count in
// the device's logical sector size. The returned offsets use block.SectorSize.
func Partitions(d block.Device, logical uint64, buf []byte, list []Partition) (int, fs.Result) {
	if logical < sector || logical > pageSize || logical&(logical-1) != 0 {
		return 0, fs.Unsupported
	}
	scale := logical / sector
	if len(buf) < pageSize || len(list) == 0 || d.Sectors() < pageSize/sector {
		return 0, fs.NoVolume
	}
	if d.Sectors()%scale != 0 {
		return 0, fs.Corrupt
	}
	buf = buf[:pageSize]
	if !d.Read(0, buf) {
		return 0, fs.IOError
	}
	var all [128]Partition
	n := 0
	whole := mediaType(buf)
	switch {
	case buf[450] == 0xee && u16(buf[510:]) == 0xaa55 || logical < pageSize && string(buf[logical:logical+8]) == "EFI PART":
		if u16(buf[510:]) != 0xaa55 || buf[450] != 0xee || u32(buf[454:]) != 1 || !zeroBytes(buf[462:510]) {
			return 0, fs.Corrupt
		}
		var r fs.Result
		n, r = readGPT(d, logical, buf, all[:])
		if r != fs.OK {
			return 0, r
		}
	case whole == "exFAT" || whole == "NTFS" || whole == "APFS" || whole == "ext4" && (u16(buf[510:]) != 0xaa55 || zeroBytes(buf[446:510])):
		list[0] = Partition{Part: block.Part{Sectors: d.Sectors(), System: whole}}
		return 1, fs.OK
	case u16(buf[510:]) == 0xaa55:
		var r fs.Result
		n, r = readMBR(d, scale, buf, all[:])
		if r != fs.OK {
			return 0, r
		}
	default:
		return 0, fs.NoVolume
	}
	for i, p := range all[:n] {
		for _, q := range all[:i] {
			if p.First < q.First+q.Sectors && q.First < p.First+p.Sectors {
				return 0, fs.Corrupt
			}
		}
	}
	count := 0
	for _, p := range all[:n] {
		if p.skip || p.Sectors < pageSize/sector {
			continue
		}
		if !d.Read(p.First, buf) {
			return 0, fs.IOError
		}
		p.System = mediaType(buf)
		if p.System == "" {
			continue
		}
		if count >= len(list) {
			return 0, fs.Full
		}
		list[count] = p
		count++
	}
	if count == 0 {
		return 0, fs.NoVolume
	}
	return count, fs.OK
}

// Each logical partition is relative to its EBR. The link to the next EBR
// is relative to the original extended partition instead. Include all EBR
// sectors in the overlap check, even when the record carries only a link.
func readMBR(d block.Device, scale uint64, buf []byte, all []Partition) (int, fs.Result) {
	at, base, end := uint64(0), uint64(0), d.Sectors()
	n := 0
	for {
		next, limit := uint64(0), uint64(0)
		for i := 0; i < 4; i++ {
			p := buf[446+i*16:][:16]
			if zeroBytes(p) {
				continue
			}
			first, size := uint64(u32(p[8:]))*scale, uint64(u32(p[12:]))*scale
			if p[0]&0x7f != 0 || p[4] == 0 || p[4] == 0xee || first == 0 || size == 0 {
				return 0, fs.Corrupt
			}
			if p[4] == 0x05 || p[4] == 0x0f || p[4] == 0x85 {
				if next != 0 || first >= end-base || size > end-base-first {
					return 0, fs.Corrupt
				}
				next, limit = base+first, base+first+size
				continue
			}
			if first >= end-at || size > end-at-first {
				return 0, fs.Corrupt
			}
			if n == len(all) {
				return 0, fs.Unsupported
			}
			all[n].First, all[n].Sectors = at+first, size
			switch p[4] {
			case 0x42, 0x82, 0x8e, 0xfd: // dynamic, swap, LVM, RAID
				all[n].skip = true
			}
			n++
		}
		if next == 0 {
			return n, fs.OK
		}
		if at == 0 {
			base, end = next, limit
		} else {
			limit = next + scale
		}
		for _, p := range all[:n] {
			if p.First < limit && next < p.First+p.Sectors {
				return 0, fs.Corrupt
			}
		}
		if n == len(all) {
			return 0, fs.Unsupported
		}
		at = next
		all[n].First, all[n].Sectors, all[n].skip = at, scale, true
		n++
		if !d.Read(at, buf[:scale*sector]) {
			return 0, fs.IOError
		}
		if u16(buf[510:]) != 0xaa55 {
			return 0, fs.Corrupt
		}
	}
}

func mediaType(b []byte) string {
	switch string(b[3:11]) {
	case "EXFAT   ":
		return "exFAT"
	case "NTFS    ":
		return "NTFS"
	}
	if string(b[32:36]) == "NXSB" {
		return "APFS"
	}
	if u16(b[1080:]) == 0xef53 {
		return "ext4"
	}
	return ""
}

func gptHeader(b []byte, self, other uint64) bool {
	n := int(u32(b[12:]))
	if string(b[:8]) != "EFI PART" || u32(b[8:]) != 1<<16 || n < 92 || n > len(b) ||
		u64(b[24:]) != self || u64(b[32:]) != other || u32(b[20:]) != 0 {
		return false
	}
	sum := u32(b[16:])
	put32(b[16:], 0)
	return fs.Checksum(0, b[:n]) == sum
}

func readGPT(d block.Device, logical uint64, buf []byte, all []Partition) (int, fs.Result) {
	scale := logical / sector
	h := buf[:logical]
	end := d.Sectors()/scale - 1
	if !d.Read(scale, h) {
		return 0, fs.IOError
	}
	if !gptHeader(h, 1, end) {
		return 0, fs.BadData
	}
	first, last, table := u64(h[40:]), u64(h[48:]), u64(h[72:])
	entries, stride := uint64(u32(h[80:])), uint64(u32(h[84:]))
	want := u32(h[88:])
	if entries == 0 || entries > uint64(len(all)) || stride < 128 || stride > pageSize || stride&(stride-1) != 0 {
		return 0, fs.Unsupported
	}
	span := ceil(entries*stride, logical)
	if table < 2 || table >= first || span > first-table || last < first || last >= end || span >= end-last {
		return 0, fs.Corrupt
	}
	var identity [32]byte
	copy(identity[:], h[40:72])
	if !d.Read(end*scale, h) {
		return 0, fs.IOError
	}
	if !gptHeader(h, end, 1) || string(identity[:]) != string(buf[40:72]) ||
		uint64(u32(buf[80:])) != entries || uint64(u32(buf[84:])) != stride || u32(buf[88:]) != want {
		return 0, fs.BadData
	}
	backup := u64(buf[72:])
	if backup <= last || backup > end-span {
		return 0, fs.Corrupt
	}
	n := 0
	for _, start := range [...]uint64{table, backup} {
		var sum uint32
		for off := uint64(0); off < entries*stride; off += pageSize {
			size := min(entries*stride-off, pageSize)
			if !d.Read(start*scale+off/sector, buf[:ceil(size, logical)*logical]) {
				return 0, fs.IOError
			}
			sum = fs.Checksum(sum, buf[:size])
			if start != table {
				continue
			}
			for j := uint64(0); j < size; j += stride {
				p := buf[j : j+stride]
				if zeroBytes(p[:16]) {
					continue
				}
				lo, hi := u64(p[32:]), u64(p[40:])
				if lo < first || hi < lo || hi > last {
					return 0, fs.Corrupt
				}
				all[n].Part = block.Part{First: lo * scale, Sectors: (hi - lo + 1) * scale}
				all[n].ReadOnly = u64(p[48:])&(1<<60) != 0
				// RAID members can carry a perfectly valid filesystem signature.
				// Never edit a member as if it were the assembled volume.
				switch string(p[:16]) {
				case "\x0f\x88\x9d\xa1\xfc\x05\x3b\x4d\xa0\x06\x74\x3f\x0f\x84\x91\x1e", // Linux RAID
					"\x79\xd3\xd6\xe6\x07\xf5\xc2\x44\xa2\x3c\x23\x8f\x2a\x3d\xf9\x28", // Linux LVM
					"\x6d\xfd\x57\x06\xab\xa4\xc4\x43\x84\xe5\x09\x33\xc8\x4b\x4f\x4f": // Linux swap
					all[n].skip = true
				}
				n++
			}
		}
		if sum != want {
			return 0, fs.BadData
		}
	}
	return n, fs.OK
}
