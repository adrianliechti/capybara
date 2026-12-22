// Command piimage flattens a Go-linked kernel and builds a Raspberry Pi SD
// image. All outputs are regular files. It never opens a physical disk.
package main

import (
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
)

func main() {
	log.SetFlags(0)
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(args []string) error {
	switch {
	case len(args) == 3 && args[0] == "kernel":
		f, err := elf.Open(args[1])
		if err != nil {
			return err
		}
		defer f.Close()
		raw, err := flatten(f)
		if err != nil {
			return err
		}
		return save(args[2], raw)
	case len(args) == 4 && args[0] == "image":
		return image(args[1], args[2], args[3])
	}
	return errors.New("usage: piimage kernel input.elf kernel.img | piimage image pi2|pi5 build-dir firmware-dir")
}

// Publish only complete outputs, including after an interrupted firmware fetch.
func save(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".piimage-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// The firmware jumps to byte zero of a flat binary. Reserve the page before
// .text for a single unconditional branch. ARM reads PC as the current
// instruction plus 8, while AArch64 branches relative to the instruction.
func flatten(f *elf.File) ([]byte, error) {
	var base, pc, branch uint64
	switch {
	case f.Machine == elf.EM_ARM && f.Class == elf.ELFCLASS32:
		base, pc, branch = 0x8000, 8, 0xea000000
	case f.Machine == elf.EM_AARCH64 && f.Class == elf.ELFCLASS64:
		base, branch = 0x80000, 0x14000000
	default:
		return nil, fmt.Errorf("unexpected Pi architecture %v", f.Machine)
	}
	text := f.Section(".text")
	if f.Type != elf.ET_EXEC || f.Data != elf.ELFDATA2LSB || text == nil || text.Addr != base+4096 ||
		f.Entry%4 != 0 || f.Entry < text.Addr || f.Entry-text.Addr >= text.Size {
		return nil, errors.New("invalid Pi kernel layout or entry point")
	}
	const stack = 14 << 20
	var end uint64
	var executable bool
	for _, p := range f.Progs {
		if p.Type != elf.PT_LOAD {
			continue
		}
		if p.Paddr != p.Vaddr || p.Vaddr < base || p.Vaddr >= stack ||
			p.Memsz > stack-p.Vaddr || p.Filesz > p.Memsz {
			return nil, errors.New("kernel segment outside image or overlapping stack")
		}
		if p.Flags&elf.PF_X != 0 && p.Vaddr <= f.Entry && f.Entry+4 <= p.Vaddr+p.Filesz {
			executable = true
		}
		if p.Filesz > 0 {
			end = max(end, p.Vaddr+p.Filesz)
		}
	}
	if !executable {
		return nil, errors.New("entry point is not backed by executable data")
	}
	raw := make([]byte, end-base)
	for _, p := range f.Progs {
		if p.Type == elf.PT_LOAD && p.Filesz != 0 {
			start := p.Vaddr - base
			if _, err := io.ReadFull(p.Open(), raw[start:start+p.Filesz]); err != nil {
				return nil, err
			}
		}
	}
	clear(raw[:4096])
	binary.LittleEndian.PutUint32(raw, uint32(branch|(f.Entry-base-pc)/4))
	return raw, nil
}
