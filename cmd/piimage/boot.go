package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/bootimage"
)

// The Pi 5 has its firmware in an EEPROM. The card only needs these files.
const kernelName = "kernel8.img"

func image(build string) error {
	boot := filepath.Join(build, "boot")
	if err := os.MkdirAll(boot, 0755); err != nil {
		return err
	}
	var files []bootimage.File
	for _, path := range []string{
		filepath.Join(build, kernelName),
		"kernel/pi/pi5/config.txt",
		"kernel/pi/notice.txt",
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name := filepath.Base(path)
		if name == "config.txt" {
			if !strings.Contains("\n"+strings.ReplaceAll(string(data), "\r\n", "\n")+"\n", "\nkernel="+kernelName+"\n") {
				return fmt.Errorf("%s must select %s", path, kernelName)
			}
		}
		files = append(files, bootimage.File{Name: name, Data: data})
	}
	const first, sectors = 2048, 62 << 11
	part, _, err := bootimage.FAT32("CAPYBARA", files, sectors, 1)
	if err != nil {
		return err
	}
	disk := make([]byte, (first+sectors)*block.SectorSize)
	copy(disk[first*block.SectorSize:], part)
	bootimage.Partition(disk[446:462], bootimage.FAT, first, sectors)
	disk[446] = 0x80 // bootable
	binary.LittleEndian.PutUint16(disk[510:], 0xaa55)
	for _, file := range files {
		if err := bootimage.Save(filepath.Join(boot, file.Name), file.Data); err != nil {
			return err
		}
	}
	return bootimage.Save(filepath.Join(build, "capybara-pi5.img"), disk)
}
