package main

import (
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/adrianliechti/capybara/internal/bootimage"
	"github.com/adrianliechti/capybara/internal/bootlayout"
	"github.com/adrianliechti/capybara/internal/update"
)

const (
	ramStart  = bootlayout.EntryMin // where the kernel's file begins in memory
	toolLimit = 0x41fff000 - 0x41000000
	elfLimit  = 0x54000000 - 0x42000000

	stamp = 176 // where the kernel finds its slot, in the first page
)

// card makes an SD card that starts Capybara on a Raspberry Pi 4 or 5, and the
// file for an update of one.
func card(version, kernel, tool, firmware, output, guests, launcher, notices string) error {
	image, err := bundle(kernel, tool, guests, launcher)
	if err != nil {
		return err
	}
	files := []bootimage.File{{Name: kernelName, Data: image}}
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
		if path == "kernel/pi/notice.txt" && notices != "" {
			extra, err := os.ReadFile(notices)
			if err != nil {
				return err
			}
			data = append(append(data, '\n'), extra...)
		}
		files = append(files, bootimage.File{Name: filepath.Base(path), Data: data})
	}
	slot, places, err := bootimage.FAT32("CAPYBOOT", files, update.SlotSectors, 2)
	if err != nil {
		return err
	}
	if !update.Seal(slot, "pi", version, uint32(places[0]+stamp), update.A) {
		return fmt.Errorf("version %q does not fit", version)
	}
	disk, err := bootimage.Disk(nil, bootimage.FAT, bootimage.FAT, slot)
	if err != nil {
		return err
	}

	boot := strings.TrimSuffix(output, ".img")
	if err := os.MkdirAll(boot, 0755); err != nil {
		return err
	}
	for i, file := range files {
		// The kernel has got its stamp.
		if err := bootimage.Save(filepath.Join(boot, file.Name), slot[places[i]:][:len(file.Data)]); err != nil {
			return err
		}
	}
	if err := bootimage.Save(boot+".update", slot); err != nil {
		return err
	}
	return bootimage.Save(output, disk)
}

// bundle makes the one file that the firmware loads. Its first page tells
// piStart, in kernel/pi_arm64.s, where everything is.
func bundle(kernel, tool, guests, launcher string) ([]byte, error) {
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
		if p.Type == elf.PT_LOAD && (p.Memsz != 0 || p.Filesz != 0) {
			if p.Vaddr < ramStart || !bootlayout.Fits(p.Vaddr, p.Filesz, p.Memsz) {
				return nil, fmt.Errorf("the kernel is not between %#x and %#x", ramStart, bootlayout.KernelLimit)
			}
			if p.Filesz != 0 {
				end = max(end, p.Vaddr+p.Filesz)
			}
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
	if guests != "" {
		if err := add(152, launcher, elfLimit); err != nil {
			return nil, err
		}
		mask, err := bootimage.Guests(guests)
		if err != nil {
			return nil, err
		}
		raw[168] = byte(mask)
	}
	binary.LittleEndian.PutUint32(raw, 0x10000014) // ADR x20, .
	binary.LittleEndian.PutUint32(raw[4:], 0x14000000|uint32(start-ramStart-4)/4)
	return raw, nil
}
