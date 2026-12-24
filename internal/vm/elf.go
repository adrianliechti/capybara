package vm

const (
	MachineARM64 = 183
	MachineAMD64 = 62
	MaxImageSize = 1 << 30 // kernel image volume table
	// Static PIEs relocate themselves. Keep their entire image in the
	// second executable window, above the devices and below kernel RAM.
	pieBase  = 0x10000000
	imageEnd = 0x40000000
)

// Image describes a static little-endian 64-bit ELF. File bytes remain
// in the loader's staging area, so faults can populate pages on demand.
type Image struct {
	Entry uint64
	// PHDR is the virtual address of the program headers, when mapped.
	// Static C runtimes use these to locate the initial TLS template.
	PHDR, PHNum uint64
	segments    [8]segment
	count       int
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
	return img.CheckMachine(file, machine) == ImageOK
}

// ImageResult lets the disk tool explain the kernel's load decisions
// without needing a second ELF parser.
type ImageResult uint8

const (
	ImageOK ImageResult = iota
	badELF
	badMachine
	badType
	badHeaders
	interpreter
	badDynamic
	sharedLibrary
	badAlignment
	badSegment
	badWindow
	tooManySegments
	writableText
	overlap
	badEntry
)

func (r ImageResult) String() string {
	switch r {
	case ImageOK:
		return "ok"
	case badMachine:
		return "wrong CPU architecture"
	case badType:
		return "expected ET_EXEC or a static PIE"
	case badHeaders:
		return "invalid program header table"
	case interpreter:
		return "PT_INTERP requires a dynamic loader"
	case badDynamic:
		return "only static PIEs with mapped headers and DF_1_PIE may have a dynamic table"
	case sharedLibrary:
		return "requires a shared library"
	case badAlignment:
		return "invalid PT_LOAD alignment or page offset"
	case badSegment:
		return "invalid PT_LOAD file range or memory size"
	case badWindow:
		return "PT_LOAD outside the executable address windows"
	case tooManySegments:
		return "more than eight PT_LOAD segments"
	case writableText:
		return "PT_LOAD requests both write and execute permissions"
	case overlap:
		return "PT_LOAD segments share a page"
	case badEntry:
		return "entry point must be aligned and in file-backed executable code"
	}
	return "expected a little-endian ELF64 executable"
}

// CheckMachine initializes img on success. The returned image refers
// directly to the original file bytes.
func (img *Image) CheckMachine(file []byte, machine uint64) ImageResult {
	img.count, img.PHDR, img.PHNum, img.Entry = 0, 0, 0, 0
	if len(file) < 64 || u32(file) != 0x464c457f || file[4] != 2 || file[5] != 1 || file[6] != 1 ||
		u32(file[20:]) != 1 || u16(file[52:]) != 64 || u16(file[54:]) != 56 {
		return badELF
	}
	if machine != MachineARM64 && machine != MachineAMD64 || u16(file[18:]) != machine {
		return badMachine
	}
	var bias, dynamicAddr uint64
	var dynamic []byte
	switch u16(file[16:]) {
	case 2: // ET_EXEC
	case 3: // ET_DYN with DF_1_PIE, checked below
		bias = pieBase
	default:
		return badType
	}
	length := uint64(len(file))
	offset, n := u64(file[32:]), u16(file[56:])
	if offset < 64 || offset > length || n > (length-offset)/56 {
		return badHeaders
	}
	if u64(file[24:]) >= imageEnd-bias {
		return badEntry
	}
	img.Entry = u64(file[24:]) + bias
	entryInText := false
	for i := uint64(0); i < n; i++ {
		p := file[offset+i*56:]
		switch u32(p) {
		case 3: // PT_INTERP
			return interpreter
		case 2: // PT_DYNAMIC
			pos, addr, size := u64(p[8:]), u64(p[16:]), u64(p[32:])
			if bias == 0 || dynamic != nil || addr >= imageEnd-bias ||
				size < 16 || size%16 != 0 || size > u64(p[40:]) || pos > length || size > length-pos {
				return badDynamic
			}
			dynamicAddr, dynamic = addr+bias, file[pos:pos+size]
			continue
		case 1: // PT_LOAD
		default:
			continue
		}
		flags, pos, start, filesz, memsz := u32(p[4:]), u64(p[8:]), u64(p[16:]), u64(p[32:]), u64(p[40:])
		if start >= imageEnd-bias {
			return badWindow
		}
		start += bias
		if align := u64(p[48:]); align > 1 && (align&(align-1) != 0 || bias%align != 0 || start%align != pos%align) {
			return badAlignment
		}
		// Small programs start at 64 KiB. Large static programs can
		// link above the MMIO window, but may never map devices or RAM.
		limit := uint64(0x08000000)
		if start >= pieBase {
			limit = imageEnd
		}
		switch {
		case img.count == len(img.segments):
			return tooManySegments
		case start%Page != pos%Page:
			return badAlignment
		case start < 0x10000 || start >= limit || memsz > limit-start:
			return badWindow
		case filesz > memsz || pos > length || filesz > length-pos:
			return badSegment
		case flags&3 == 3:
			return writableText
		}
		if memsz == 0 {
			continue
		}
		if flags&1 != 0 && img.Entry >= start && img.Entry < start+filesz {
			entryInText = true
		}
		if img.PHDR == 0 && flags&4 != 0 && pos <= offset && offset+n*56 <= pos+filesz {
			img.PHDR, img.PHNum = start+(offset-pos), n
		}
		// Like mmap, map from the preceding page boundary. Linkers such
		// as lld can place PT_LOAD at an offset inside the first page.
		// Check overlap after rounding so each page has a single owner.
		prefix := start % Page
		start, pos, filesz, memsz = start-prefix, pos-prefix, filesz+prefix, memsz+prefix
		for _, other := range img.segments[:img.count] {
			if start < other.end && start+memsz > other.start {
				return overlap
			}
		}
		prot := (flags&4)>>2 | flags&2 | (flags&1)<<2
		img.segments[img.count] = segment{start, start + Length(memsz), prot, file[pos : pos+filesz]}
		img.count++
	}
	if bias != 0 {
		if img.PHDR == 0 {
			return badDynamic
		}
		if r := img.staticPIE(dynamicAddr, dynamic); r != ImageOK {
			return r
		}
	}
	prot, data := img.Lookup(img.Entry)
	alignment := uint64(4)
	if machine == MachineAMD64 {
		alignment = 1
	}
	if !entryInText || img.Entry%alignment != 0 || prot&Exec == 0 || (img.Entry%Page)+alignment > uint64(len(data)) {
		return badEntry
	}
	return ImageOK
}

// Only accept a dynamic table that is actually mapped at the advertised
// address. The startup code uses the relocated AT_PHDR and AT_ENTRY to
// find its load bias. The kernel never resolves symbols or loads libraries.
func (img *Image) staticPIE(addr uint64, table []byte) ImageResult {
	if len(table) == 0 {
		return badDynamic
	}
	for _, s := range img.segments[:img.count] {
		at := addr - s.start
		if s.prot&Read == 0 || at >= uint64(len(s.data)) || len(table) > len(s.data)-int(at) || &s.data[at] != &table[0] {
			continue
		}
		pie := false
		for len(table) >= 16 {
			switch u64(table) {
			case 0: // DT_NULL
				if !pie {
					return badDynamic
				}
				return ImageOK
			case 1, 0x7ffffffd, 0x7fffffff: // DT_NEEDED, DT_AUXILIARY, DT_FILTER
				return sharedLibrary
			case 0x6ffffffb: // DT_FLAGS_1
				pie = u64(table[8:])&0x08000000 != 0
			}
			table = table[16:]
		}
	}
	return badDynamic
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

// ProtectImage lets a runtime seal part of its own static data after
// initialization. A change must stay within one load and cannot exceed
// the original permissions, even if the page has not faulted in yet.
func (s *Space) ProtectImage(img *Image, start, size, prot uint64) bool {
	if start%Page != 0 || size == 0 || size%Page != 0 {
		return false
	}
	for _, seg := range img.segments[:img.count] {
		if start >= seg.start && start < seg.end && size <= seg.end-start && prot&^seg.prot == 0 {
			return s.set(start, size, prot, prot == seg.prot)
		}
	}
	return false
}

func (s *Space) LookupImage(img *Image, addr uint64) (uint64, []byte) {
	prot, data := img.Lookup(addr)
	return s.protection(addr, prot) & prot, data
}
