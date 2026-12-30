// Command bootrom packages a relocation-free x86 reset stub with the
// 64-bit kernel entry address. No host linker or objcopy is required.
package main

import (
	"debug/elf"
	"encoding/binary"
	"log"
	"os"

	"github.com/adrianliechti/capybara/internal/bootlayout"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) != 4 {
		log.Fatal("usage: bootrom reset.o kernel.elf image.bin")
	}
	stub, err := elf.Open(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	defer stub.Close()
	text := stub.Section(".text")
	if stub.Machine != elf.EM_X86_64 || text == nil || text.Size != 65536 ||
		stub.Section(".rela.text") != nil || stub.Section(".rel.text") != nil {
		log.Fatal("expected a 64 KiB x86 reset section without relocations")
	}
	rom, err := text.Data()
	if err != nil {
		log.Fatal(err)
	}
	kernel, err := elf.Open(os.Args[2])
	if err != nil {
		log.Fatal(err)
	}
	defer kernel.Close()
	if kernel.Machine != elf.EM_X86_64 || kernel.Entry < bootlayout.EntryMin || kernel.Entry >= bootlayout.KernelLimit {
		log.Fatal("invalid Capybara AMD64 kernel entry")
	}
	binary.LittleEndian.PutUint64(rom[len(rom)-8:], kernel.Entry)
	if err := os.WriteFile(os.Args[3], rom, 0644); err != nil {
		log.Fatal(err)
	}
}
