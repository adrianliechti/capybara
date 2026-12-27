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
	"strings"

	"github.com/adrianliechti/capybara/internal/bootimage"
	"github.com/adrianliechti/capybara/internal/hostboot"
)

func main() {
	log.SetFlags(0)
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(args []string) error {
	switch {
	case len(args) == 1 && args[0] == "applets":
		fmt.Println(strings.Join(hostboot.Applets[:], " "))
		return nil
	case len(args) == 4 && args[0] == "tools":
		return tools(args[1], args[2], args[3])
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
		return bootimage.Save(args[2], raw)
	case len(args) == 2 && args[0] == "image":
		return image(args[1])
	case (len(args) == 6 || len(args) == 8 || len(args) == 9) && args[0] == "card":
		var guests, launcher, notices string
		if len(args) >= 8 {
			guests, launcher = args[6], args[7]
		}
		if len(args) == 9 {
			notices = args[8]
		}
		return card(args[1], args[2], args[3], args[4], args[5], guests, launcher, notices)
	}
	return errors.New(`usage: piimage kernel input.elf kernel.img
       piimage image build-dir
       piimage applets
       piimage tools guests.elf tools-dir output.bin
       piimage card VERSION kernel.elf nettool.elf firmware-dir card.img [mola,timmy guests.elf [notices.txt]]`)
}

// The firmware jumps to byte zero of a flat binary. Reserve the page before
// .text for a single unconditional branch.
func flatten(f *elf.File) ([]byte, error) {
	const base, branch = 0x80000, 0x14000000
	if f.Machine != elf.EM_AARCH64 || f.Class != elf.ELFCLASS64 {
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
	binary.LittleEndian.PutUint32(raw, uint32(branch|(f.Entry-base)/4))
	return raw, nil
}
