package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The Pi 5 has its firmware in an EEPROM. The card only needs these files.
const kernelName = "kernel8.img"

func image(build string) error {
	boot := filepath.Join(build, "boot")
	if err := os.MkdirAll(boot, 0755); err != nil {
		return err
	}
	var files []bootFile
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
		files = append(files, bootFile{name, data})
	}
	disk, err := fat32(files, 64<<20/sector, 1)
	if err != nil {
		return err
	}
	for _, file := range files {
		if err := save(filepath.Join(boot, file.name), file.data); err != nil {
			return err
		}
	}
	return save(filepath.Join(build, "capybara-pi5.img"), disk)
}
