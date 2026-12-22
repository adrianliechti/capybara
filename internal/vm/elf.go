package vm

const (
	MachineARM64 = 183
	MachineAMD64 = 62
)

// Image describes a static little-endian 64-bit ELF. File bytes remain
// in the loader's staging area, so faults can populate pages on demand.
type Image struct {
	Entry    uint64
	segments [8]segment
	count    int
}

type segment struct {
	start, end, prot uint64
	data             []byte
}

func u16(p []byte) uint64 { return uint64(p[0]) | uint64(p[1])<<8 }
func u32(p []byte) uint64 { return u16(p) | u16(p[2:])<<16 }
func u64(p []byte) uint64 { return u32(p) | u32(p[4:])<<32 }

func (img *Image) Parse(file []byte) bool { return img.ParseMachine(file, MachineARM64) }

func (img *Image) ParseMachine(file []byte, machine uint64) bool {
	img.count = 0
	if machine != MachineARM64 && machine != MachineAMD64 || len(file) < 64 || u32(file) != 0x464c457f || file[4] != 2 || file[5] != 1 || file[6] != 1 ||
		u16(file[16:]) != 2 || u16(file[18:]) != machine ||
		u32(file[20:]) != 1 || u16(file[52:]) != 64 || u16(file[54:]) != 56 {
		return false
	}
	length := uint64(len(file))
	offset, n := u64(file[32:]), u16(file[56:])
	if offset < 64 || offset > length || n > (length-offset)/56 {
		return false
	}
	img.Entry = u64(file[24:])
	for i := uint64(0); i < n; i++ {
		p := file[offset+i*56:]
		switch u32(p) {
		case 2, 3:
			return false // PT_DYNAMIC or PT_INTERP
		case 1: // PT_LOAD
		default:
			continue
		}
		flags, pos, start, filesz, memsz := u32(p[4:]), u64(p[8:]), u64(p[16:]), u64(p[32:]), u64(p[40:])
		// Small programs start at 64 KiB. Large static programs can
		// link above the MMIO window, but may never map devices or RAM.
		limit := uint64(0x08000000)
		if start >= 0x10000000 {
			limit = 0x40000000
		}
		if img.count == len(img.segments) || start%Page != 0 || start < 0x10000 ||
			start >= limit || memsz > limit-start || filesz > memsz ||
			pos > length || filesz > length-pos || flags&3 == 3 {
			return false
		}
		for _, other := range img.segments[:img.count] {
			if start < other.end && start+memsz > other.start {
				return false
			}
		}
		prot := (flags&4)>>2 | flags&2 | (flags&1)<<2
		img.segments[img.count] = segment{start, start + Length(memsz), prot, file[pos : pos+filesz]}
		img.count++
	}
	prot, data := img.Lookup(img.Entry)
	alignment := uint64(4)
	if machine == MachineAMD64 {
		alignment = 1
	}
	return img.Entry%alignment == 0 && prot&Exec != 0 && (img.Entry%Page)+alignment <= uint64(len(data))
}

// Lookup returns the permissions and file-backed prefix of a page.
// The remainder (including BSS) is zero.
func (img *Image) Lookup(addr uint64) (uint64, []byte) {
	for _, seg := range img.segments[:img.count] {
		if addr >= seg.start && addr < seg.end {
			offset := (addr - seg.start) &^ (Page - 1)
			if size := uint64(len(seg.data)); offset < size {
				return seg.prot, seg.data[offset:min(offset+Page, size)]
			}
			return seg.prot, nil
		}
	}
	return 0, nil
}
