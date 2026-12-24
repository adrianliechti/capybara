// usbimage DIR OUT puts the boot files of a card into boot.img, which rpiboot
// sends to a Raspberry Pi 5 over USB.
package main

import (
	"encoding/binary"
	"log"
	"os"
	"path/filepath"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/bootimage"
)

// stamp is where the kernel finds its slot, see cmd/piimage. This one is in no
// slot of a disk.
const stamp = 176

func main() {
	log.SetFlags(0)
	if len(os.Args) != 3 {
		log.Fatal("usage: usbimage DIR OUT")
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		log.Fatal(err)
	}
}

func run(dir, out string) error {
	var files []bootimage.File
	size := 0
	for _, name := range []string{"config.txt", "kernel8.img", "notice.txt"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if name == "kernel8.img" {
			clear(data[stamp:][:8])
		}
		size += len(data)
		files = append(files, bootimage.File{Name: name, Data: data})
	}
	const first = 2048
	sectors := max(40<<11, (size>>20+4)<<11) // FAT32 has a least size
	part, _, err := bootimage.FAT32("CAPYBARA", files, sectors, 1)
	if err != nil {
		return err
	}
	disk := make([]byte, (first+sectors)*block.SectorSize)
	copy(disk[first*block.SectorSize:], part)
	bootimage.Partition(disk[446:462], bootimage.FAT, first, sectors)
	disk[446] = 0x80
	binary.LittleEndian.PutUint16(disk[510:], 0xaa55)
	return os.WriteFile(out, disk, 0o644)
}
