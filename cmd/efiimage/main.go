// Command efiimage writes a UEFI program that contains the compiled loader
// kernel/efi/efi.c, the kernel and the network utility, and the image of a
// drive with it. Like cmd/bootrom it needs no host linker.
package main

import (
	"bytes"
	"debug/elf"
	"debug/pe"
	"encoding/binary"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/bootimage"
	"github.com/adrianliechti/capybara/internal/bootlayout"
	"github.com/adrianliechti/capybara/internal/update"
)

const (
	page = 4096
	base = 0x140000000
	// marker is payload_offset in efi.c.
	marker = 0x4341505942415241
)

func align(n, to int) int { return (n + to - 1) &^ (to - 1) }

// link lays out the sections of the object, .text.start first, and applies
// its relocations, which are all relative to the instruction. It also returns
// the CPU that the object is for.
func link(object []byte) ([]byte, elf.Machine, error) {
	f, err := elf.NewFile(bytes.NewReader(object))
	if err != nil {
		return nil, 0, err
	}
	if f.Machine != elf.EM_X86_64 && f.Machine != elf.EM_AARCH64 || f.Type != elf.ET_REL {
		return nil, 0, fmt.Errorf("the loader is not an x86-64 or ARM64 object")
	}
	address := map[int]int{}
	var image []byte
	for _, first := range []bool{true, false} {
		for i, s := range f.Sections {
			if s.Flags&elf.SHF_ALLOC == 0 || s.Size == 0 || (s.Name == ".text.start") != first || s.Type == elf.SectionType(0x70000001) ||
				strings.HasPrefix(s.Name, ".eh_frame") {
				continue
			}
			if s.Flags&elf.SHF_WRITE != 0 {
				return nil, 0, fmt.Errorf("the loader has writable data in %s", s.Name)
			}
			data, err := s.Data()
			if err != nil {
				return nil, 0, err
			}
			image = append(image, make([]byte, align(len(image), max(int(s.Addralign), 1))-len(image))...)
			address[i] = len(image)
			image = append(image, data...)
		}
	}
	symbols, err := f.Symbols()
	if err != nil {
		return nil, 0, err
	}
	for _, s := range f.Sections {
		target, ok := address[int(s.Info)]
		if s.Type != elf.SHT_RELA || !ok {
			continue
		}
		data, err := s.Data()
		if err != nil {
			return nil, 0, err
		}
		for ; len(data) >= 24; data = data[24:] {
			offset := binary.LittleEndian.Uint64(data)
			info := binary.LittleEndian.Uint64(data[8:])
			addend := int64(binary.LittleEndian.Uint64(data[16:]))
			symbol := symbols[info>>32-1]
			section, ok := address[int(symbol.Section)]
			at := target + int(offset)
			value := int64(section) + int64(symbol.Value) + addend - int64(at)
			if !ok || !relocate(f.Machine, uint32(info), image[at:], value) {
				return nil, 0, fmt.Errorf("unsupported relocation %d of %q", uint32(info), symbol.Name)
			}
		}
	}
	return image, f.Machine, nil
}

// relocate enters a distance into an instruction or a word.
func relocate(machine elf.Machine, kind uint32, b []byte, value int64) bool {
	word := binary.LittleEndian.Uint32(b)
	fits := func(bits uint) bool { return value>>(bits-1) == 0 || value>>(bits-1) == -1 }
	if machine == elf.EM_X86_64 {
		if k := elf.R_X86_64(kind); k != elf.R_X86_64_PC32 && k != elf.R_X86_64_PLT32 || !fits(32) {
			return false
		}
		word = uint32(value)
	} else {
		switch elf.R_AARCH64(kind) {
		case elf.R_AARCH64_PREL32:
			if !fits(32) {
				return false
			}
			word = uint32(value)
		case elf.R_AARCH64_CALL26, elf.R_AARCH64_JUMP26:
			if value&3 != 0 || !fits(28) {
				return false
			}
			word = word&^(1<<26-1) | uint32(value>>2)&(1<<26-1)
		case elf.R_AARCH64_LD_PREL_LO19:
			if value&3 != 0 || !fits(21) {
				return false
			}
			word = word&^((1<<19-1)<<5) | uint32(value>>2)&(1<<19-1)<<5
		case elf.R_AARCH64_ADR_PREL_LO21:
			if !fits(21) {
				return false
			}
			word = word&^(3<<29|(1<<19-1)<<5) | uint32(value)&3<<29 | uint32(value>>2)&(1<<19-1)<<5
		default:
			return false
		}
	}
	binary.LittleEndian.PutUint32(b, word)
	return true
}

func payload(machine elf.Machine, kernel, tool, launcher []byte, guests uint32) ([]byte, error) {
	f, err := elf.NewFile(bytes.NewReader(kernel))
	if err != nil {
		return nil, err
	}
	if f.Machine != machine || f.Entry < bootlayout.EntryMin || f.Entry >= bootlayout.KernelLimit {
		return nil, fmt.Errorf("no Capybara kernel for the CPU of the loader")
	}
	const fields = 7
	const header = 8*fields + 8*32
	out := make([]byte, header)
	put := func(i int, v uint64) { binary.LittleEndian.PutUint64(out[8*i:], v) }
	put(0, f.Entry)
	low := uint64(0x40000000)
	if machine == elf.EM_AARCH64 {
		low = bootlayout.EntryMin // leave room for the loader's temporary translation tables
	}
	n := 0
	for _, p := range f.Progs {
		if p.Type != elf.PT_LOAD || p.Memsz == 0 && p.Filesz == 0 {
			continue
		}
		if n == 8 || p.Paddr < low || !bootlayout.Fits(p.Paddr, p.Filesz, p.Memsz) {
			return nil, fmt.Errorf("invalid kernel segment at %#x", p.Paddr)
		}
		data := make([]byte, p.Filesz)
		if _, err := p.ReadAt(data, 0); err != nil {
			return nil, err
		}
		out = append(out, make([]byte, align(len(out), 16)-len(out))...)
		put(fields+4*n, p.Paddr)
		put(fields+1+4*n, uint64(len(out)))
		put(fields+2+4*n, p.Filesz)
		put(fields+3+4*n, p.Memsz)
		out = append(out, data...)
		n++
	}
	put(3, uint64(n))
	out = append(out, make([]byte, align(len(out), 16)-len(out))...)
	put(1, uint64(len(out)))
	put(2, uint64(len(tool)))
	out = append(out, tool...)
	out = append(out, make([]byte, align(len(out), 16)-len(out))...)
	put(4, uint64(len(out)))
	put(5, uint64(len(launcher)))
	put(6, uint64(guests))
	return append(out, launcher...), nil
}

func build(object, kernel, tool, launcher []byte, guests uint32) ([]byte, error) {
	code, machine, err := link(object)
	if err != nil {
		return nil, err
	}
	codeSize := align(len(code), page)
	var data []byte
	if kernel != nil {
		if data, err = payload(machine, kernel, tool, launcher, guests); err != nil {
			return nil, err
		}
		var mark [8]byte
		binary.LittleEndian.PutUint64(mark[:], marker)
		field := bytes.Index(code, mark[:])
		if field < 0 || bytes.Count(code, mark[:]) != 1 {
			return nil, fmt.Errorf("the loader has no place for the payload's address")
		}
		binary.LittleEndian.PutUint64(code[field:], uint64(codeSize-field))
	}
	code = append(code, make([]byte, codeSize-len(code))...)
	data = append(data, make([]byte, max(align(len(data), page), page)-len(data))...)

	h := new(bytes.Buffer)
	w := func(v ...any) {
		for _, v := range v {
			binary.Write(h, binary.LittleEndian, v)
		}
	}
	h.WriteString("MZ")
	h.Write(make([]byte, 58))
	w(uint32(64))
	h.WriteString("PE\x00\x00")
	cpu := uint16(pe.IMAGE_FILE_MACHINE_AMD64)
	if machine == elf.EM_AARCH64 {
		cpu = pe.IMAGE_FILE_MACHINE_ARM64
	}
	w(cpu, uint16(2), uint32(0), uint32(0), uint32(0), uint16(240), uint16(0x22))
	w(uint16(0x20b), uint16(0), uint32(len(code)), uint32(len(data)), uint32(0), uint32(page), uint32(page))
	w(uint64(base), uint32(page), uint32(page)) // file and memory layout are the same
	w(uint32(0), uint32(0), uint32(0), uint32(0))
	w(uint32(page+len(code)+len(data)), uint32(page), uint32(0), uint16(10), uint16(0x160)) // UEFI application, relocatable, NX
	w(uint64(1<<20), uint64(1<<20), uint64(0), uint64(0), uint32(0), uint32(16))
	h.Write(make([]byte, 16*8))
	section := func(name string, at, size int, flags uint32) {
		var b [8]byte
		copy(b[:], name)
		h.Write(b[:])
		w(uint32(size), uint32(at), uint32(size), uint32(at), uint64(0), uint32(0), flags)
	}
	section(".text", page, len(code), 0x60000020)
	section(".data", page+len(code), len(data), 0x40000040)
	h.Write(make([]byte, page-h.Len()))
	return append(append(h.Bytes(), code...), data...), nil
}

// disk makes the image of a drive for a PC, and the file for an update of one.
// The loader kernel/efi/choose.c starts the program in one of two slots.
func disk(object []byte, version string, program []byte) (image, slot []byte, err error) {
	loader, err := build(object, nil, nil, nil, 0)
	if err != nil {
		return nil, nil, err
	}
	const head = update.HeadSectors * block.SectorSize
	slot = append(make([]byte, head), program...)
	slot = append(slot, make([]byte, align(len(slot), block.SectorSize)-len(slot))...)
	if len(slot) > update.SlotSectors*block.SectorSize || !update.Seal(slot, "pc", version, 0, update.A) {
		return nil, nil, fmt.Errorf("version %q does not fit", version)
	}
	files := []bootimage.File{{Name: "efi/boot/bootx64.efi", Data: loader}}
	image, err = bootimage.Disk(files, bootimage.EFI, bootimage.Slot, slot)
	return image, slot, err
}

func main() {
	log.SetFlags(0)
	read := func(path string) []byte {
		b, err := os.ReadFile(path)
		if err != nil {
			log.Fatal(err)
		}
		return b
	}
	save := func(path string, data []byte, err error) {
		if err == nil {
			err = bootimage.Save(path, data)
		}
		if err != nil {
			log.Fatal(err)
		}
	}
	switch args := os.Args[1:]; {
	case len(args) == 5 && args[0] == "disk":
		image, slot, err := disk(read(args[2]), args[1], read(args[3]))
		save(strings.TrimSuffix(args[4], ".img")+".update", slot, err)
		save(args[4], image, err)
	case len(args) == 4:
		image, err := build(read(args[0]), read(args[1]), read(args[2]), nil, 0)
		save(args[3], image, err)
	case len(args) == 6:
		guests, err := bootimage.Guests(args[4])
		if err != nil {
			log.Fatal(err)
		}
		image, err := build(read(args[0]), read(args[1]), read(args[2]), read(args[5]), guests)
		save(args[3], image, err)
	default:
		log.Fatal("usage: efiimage efi.o kernel.elf nettool.elf BOOTX64.EFI [mola,timmy guests.elf]\n       efiimage disk VERSION choose.o BOOTX64.EFI disk.img")
	}
}
