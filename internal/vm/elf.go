package vm

const (
	MachineARM64 = 183
	MachineAMD64 = 62
	MaxImageSize = 1 << 30 // kernel image volume table
	// Executables and interpreters read from a native files volume.
	MaxExecSize = 288 << 20
	// Keep both objects above the devices and below kernel RAM. Only
	// programs that request an interpreter reserve the upper 128 MiB.
	pieBase    = 0x10000000
	interpBase = 0x38000000
	imageEnd   = 0x40000000
	maxLoads   = 8 // per ELF object
)

// Image describes a little-endian ELF64 program and its optional interpreter.
// Both files must remain alive while their pages can fault in.
type Image struct {
	Entry, PHDR, PHNum uint64 // main program, even when an interpreter starts first
	Interpreter        []byte // absolute PT_INTERP path without its terminator
	Base, Start        uint64 // interpreter load bias and initial PC
	machine            uint64
	segments           [2 * maxLoads]segment
	count              int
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
		return "expected ET_EXEC or ET_DYN"
	case badHeaders:
		return "invalid program header table"
	case interpreter:
		return "invalid PT_INTERP or nested interpreter"
	case badDynamic:
		return "invalid dynamic table, unmapped headers or missing PIE flag"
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
	*img = Image{machine: machine}
	return img.parse(file, false)
}

// AddInterpreter validates an independent, self-relocating ET_DYN object.
// Only publish the additional mappings after every check has succeeded.
func (img *Image) AddInterpreter(file []byte) ImageResult {
	if img.Start == 0 || len(img.Interpreter) == 0 || img.Base != 0 {
		return interpreter
	}
	ld := Image{machine: img.machine}
	if r := ld.parse(file, true); r != ImageOK {
		return r
	}
	for i := 0; i < ld.count; i++ {
		img.segments[img.count] = ld.segments[i]
		img.count++
	}
	img.Base, img.Start = interpBase, ld.Entry
	return ImageOK
}

func (img *Image) parse(file []byte, loader bool) ImageResult {
	machine := img.machine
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
		if loader {
			return badType
		}
	case 3: // ET_DYN
		bias = pieBase
		if loader {
			bias = interpBase
		}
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
			pos, size := u64(p[8:]), u64(p[32:])
			if loader || img.Interpreter != nil || size < 3 || size > 4096 || pos > length || size > length-pos ||
				file[pos] != '/' || file[pos+size-1] != 0 {
				return interpreter
			}
			img.Interpreter = file[pos : pos+size-1]
			for _, b := range img.Interpreter {
				if b == 0 {
					return interpreter
				}
			}
			continue
		case 2: // PT_DYNAMIC
			pos, addr, size := u64(p[8:]), u64(p[16:]), u64(p[32:])
			if dynamic != nil || addr >= imageEnd-bias ||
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
		case img.count == maxLoads:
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
	if img.Interpreter != nil {
		for _, seg := range img.segments[:img.count] {
			if seg.end > interpBase {
				return badWindow
			}
		}
	} else if bias == 0 && dynamic != nil {
		return badDynamic
	}
	if bias != 0 || img.Interpreter != nil {
		if img.PHDR == 0 {
			return badDynamic
		}
		if r := img.checkDynamic(dynamicAddr, dynamic, loader); r != ImageOK {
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
	img.Start = img.Entry
	return ImageOK
}

// Only accept a dynamic table that is actually mapped at the advertised
// address. Standalone PIEs and the interpreter must relocate themselves.
// The interpreter resolves the main program's dependencies in user space.
func (img *Image) checkDynamic(addr uint64, table []byte, loader bool) ImageResult {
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
				if !loader && img.Interpreter == nil && !pie {
					return badDynamic
				}
				return ImageOK
			case 1, 0x7ffffffd, 0x7fffffff: // DT_NEEDED, DT_AUXILIARY, DT_FILTER
				if img.Interpreter == nil {
					return sharedLibrary
				}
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
