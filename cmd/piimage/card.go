package main

import (
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

const (
	bootSectors = 257 << 20 / sector // of the first partition's end

	ramStart  = 0x40080000 // where the kernel's file begins in memory
	imageEnd  = 0x40200000
	toolLimit = 0x41fff000 - 0x41000000
	elfLimit  = 0x54000000 - 0x42000000
)

// card makes an SD card that starts Capybara on a Raspberry Pi 4 or 5.
func card(kernel, tool, firmware, output, kind, guest string) error {
	image, err := bundle(kernel, tool, kind, guest)
	if err != nil {
		return err
	}
	files := []bootFile{{name: kernelName, data: image}}
	for _, path := range []string{
		"kernel/pi/config.txt",
		"kernel/pi/notice.txt",
		filepath.Join(firmware, "start4.elf"),
		filepath.Join(firmware, "fixup4.dat"),
		filepath.Join(firmware, "broadcom.txt"),
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files = append(files, bootFile{filepath.Base(path), data})
	}
	disk, err := fat32(files, bootSectors, 4)
	if err != nil {
		return err
	}
	// The shell's files are ready. The kernel finds zeros where the volumes
	// belong and formats them for the size of the card.
	shell := make(memory, 9<<20)
	if result := fs.Format(shell); result != fs.OK {
		return errors.New(result.String())
	}
	partition(disk[462:478], block.CardPartition, bootSectors, len(shell)/sector)
	disk = append(disk, shell...)

	boot := strings.TrimSuffix(output, ".img")
	if err := os.MkdirAll(boot, 0755); err != nil {
		return err
	}
	for _, file := range files {
		if err := save(filepath.Join(boot, file.name), file.data); err != nil {
			return err
		}
	}
	return save(output, disk)
}

type memory []byte

func (m memory) Sectors() uint64 { return uint64(len(m) / block.SectorSize) }
func (m memory) ReadOnly() bool  { return false }
func (m memory) Flush() bool     { return true }
func (m memory) Read(at uint64, dst []byte) bool {
	return block.Valid(m.Sectors(), at, len(dst)) && copy(dst, m[at*block.SectorSize:]) == len(dst)
}
func (m memory) Write(at uint64, src []byte) bool {
	return block.Valid(m.Sectors(), at, len(src)) && copy(m[at*block.SectorSize:], src) == len(src)
}

// bundle makes the one file that the firmware loads. Its first page tells
// piStart, in kernel/pi_arm64.s, where everything is.
func bundle(kernel, tool, kind, guest string) ([]byte, error) {
	f, err := elf.Open(kernel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if f.Machine != elf.EM_AARCH64 || f.Class != elf.ELFCLASS64 || f.Type != elf.ET_EXEC {
		return nil, fmt.Errorf("%s is no ARM64 kernel", kernel)
	}
	symbols, err := f.Symbols()
	if err != nil {
		return nil, err
	}
	var start uint64
	for _, s := range symbols {
		if s.Name == "piStart" {
			start = s.Value
		}
	}
	var end uint64
	for _, p := range f.Progs {
		if p.Type == elf.PT_LOAD && p.Filesz != 0 {
			if p.Vaddr < ramStart || p.Vaddr+p.Filesz > imageEnd {
				return nil, errors.New("the kernel is not between 0x40080000 and 0x40200000")
			}
			end = max(end, p.Vaddr+p.Filesz)
		}
	}
	if start < ramStart+4096 || start >= end {
		return nil, errors.New("the kernel has no piStart")
	}
	raw := make([]byte, end-ramStart)
	for _, p := range f.Progs {
		if p.Type == elf.PT_LOAD && p.Filesz != 0 {
			if _, err := io.ReadFull(p.Open(), raw[p.Vaddr-ramStart:][:p.Filesz]); err != nil {
				return nil, err
			}
		}
	}
	raw = append(raw, make([]byte, -len(raw)&15)...)
	put := binary.LittleEndian.PutUint64
	add := func(field int, path string, limit int) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if len(data) == 0 || len(data) > limit {
			return fmt.Errorf("%s has %d bytes, and the limit is %d", path, len(data), limit)
		}
		put(raw[field:], uint64(len(raw)))
		put(raw[field+8:], uint64(len(data)))
		raw = append(raw, data...)
		raw = append(raw, make([]byte, -len(raw)&15)...)
		return nil
	}
	clear(raw[:4096])
	put(raw[128:], uint64(len(raw)))
	if err := add(136, tool, toolLimit); err != nil {
		return nil, err
	}
	switch kind {
	case "":
	case "roomette", "debian":
		if err := add(152, guest, elfLimit); err != nil {
			return nil, err
		}
		raw[168] = 1
		if kind == "debian" {
			raw[168] = 2
		}
	default:
		return nil, fmt.Errorf("unknown guest %q", kind)
	}
	built, err := buildTime()
	if err != nil {
		return nil, err
	}
	put(raw[176:], built)
	binary.LittleEndian.PutUint32(raw, 0x10000014) // ADR x20, .
	binary.LittleEndian.PutUint32(raw[4:], 0x14000000|uint32(start-ramStart-4)/4)
	return raw, nil
}

// The clock of a board without a battery starts here.
func buildTime() (uint64, error) {
	if text := os.Getenv("SOURCE_DATE_EPOCH"); text != "" {
		return strconv.ParseUint(text, 10, 63)
	}
	return uint64(time.Now().Unix()), nil
}
