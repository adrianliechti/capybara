package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Use a matched set of the same firmware files as the original Pi 2 boot.
const firmwareURL = "https://raw.githubusercontent.com/raspberrypi/firmware/12eeaa12865869b07db760f4bbb7507ec6f1976c/boot/"

var pi2Firmware = []struct{ name, onCard, hash string }{
	{"bootcode.bin", "bootcode.bin", "e8b59fe10a4daa3cd2b127479f40b9856cfe3677154e8f24ae2aa70e3bb7c8eb"},
	{"start.elf", "start.elf", "55049e2e35d6ddff3e5b93d6cface5cdc6df4e7ab1474af78d1af6ce8db4c9df"},
	{"fixup.dat", "fixup.dat", "b2d19b8c300b5a4ddbd0fcff3a0f7de61a171046269d8724e74f616058417d4b"},
	{"LICENCE.broadcom", "licence.txt", "c7283ff51f863d93a275c66e3b4cb08021a5dd4d8c1e7acc47d872fbe52d3d6b"},
}

func firmware(path, name, hash string, offline bool) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err == nil && fmt.Sprintf("%x", sha256.Sum256(data)) == hash {
		return data, nil
	}
	if offline {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("incorrect SHA-256 for %s", path)
	}
	fmt.Println("Fetching", name)
	client := http.Client{Timeout: 45 * time.Second}
	r, err := client.Get(firmwareURL + name)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetching %s: %s", name, r.Status)
	}
	data, err = io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != hash {
		return nil, fmt.Errorf("incorrect SHA-256 for downloaded %s", name)
	}
	return data, nil
}

func image(board, build, local string) error {
	boot := filepath.Join(build, "boot")
	if err := os.MkdirAll(boot, 0755); err != nil {
		return err
	}
	var files []bootFile
	var kernel string
	switch board {
	case "pi2":
		kernel = "kernel7.img"
		for _, file := range pi2Firmware {
			path := filepath.Join(boot, file.onCard)
			if local != "" {
				path = filepath.Join(local, file.name)
			}
			data, err := firmware(path, file.name, file.hash, local != "")
			if err != nil {
				return fmt.Errorf("Pi 2 firmware (set PI_FIRMWARE for an offline build): %w", err)
			}
			files = append(files, bootFile{file.onCard, data})
		}
	case "pi5":
		// BCM2712 has its own EEPROM firmware.
		kernel = "kernel8.img"
	default:
		return fmt.Errorf("unknown board %q", board)
	}
	for _, path := range []string{
		filepath.Join(build, kernel),
		filepath.Join("kernel/pi", board, "config.txt"),
		"kernel/pi/notice.txt",
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name := filepath.Base(path)
		if name == "config.txt" {
			if !strings.Contains("\n"+strings.ReplaceAll(string(data), "\r\n", "\n")+"\n", "\nkernel="+kernel+"\n") {
				return fmt.Errorf("%s must select %s", path, kernel)
			}
		}
		files = append(files, bootFile{name, data})
	}
	disk, err := fat32(files)
	if err != nil {
		return err
	}
	for _, file := range files {
		if err := save(filepath.Join(boot, file.name), file.data); err != nil {
			return err
		}
	}
	return save(filepath.Join(build, "capybara-"+board+".img"), disk)
}
