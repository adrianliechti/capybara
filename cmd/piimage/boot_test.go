package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestBootPartition(t *testing.T) {
	files := []bootFile{
		{"kernel8.img", bytes.Repeat([]byte("Arm64"), 600)},
		{"config.txt", []byte("kernel=kernel8.img\n")},
	}
	disk, err := fat32(files)
	if err != nil {
		t.Fatal(err)
	}
	const sector = 512
	u16 := binary.LittleEndian.Uint16
	u32 := binary.LittleEndian.Uint32
	first := int(u32(disk[454:]))
	sectors := int(u32(disk[458:]))
	if len(disk) != 64<<20 || u16(disk[510:]) != 0xaa55 || disk[450] != 0x0c ||
		first != 2048 || (first+sectors)*sector != len(disk) {
		t.Fatal("invalid MBR")
	}
	part := disk[first*sector:]
	if u16(part[11:]) != sector || part[13] != 1 || part[16] != 2 ||
		int(u32(part[32:])) != sectors || u32(part[44:]) != 2 || u16(part[510:]) != 0xaa55 {
		t.Fatal("invalid FAT32 boot sector")
	}
	backup := int(u16(part[50:])) * sector
	if !bytes.Equal(part[:2*sector], part[backup:backup+2*sector]) {
		t.Fatal("backup boot sector or FSInfo differs")
	}
	start, length := int(u16(part[14:])), int(u32(part[36:]))
	firstData := start + 2*length
	clusters := sectors - firstData
	fat := part[start*sector:][:length*sector]
	if clusters < 65525 || len(fat) < (clusters+2)*4 ||
		!bytes.Equal(fat, part[(start+length)*sector:firstData*sector]) {
		t.Fatal("insufficient FAT capacity or inconsistent copies")
	}
	data := part[firstData*sector:]
	if string(data[:11]) != "CAPYBARA   " || data[11] != 8 {
		t.Fatal("missing volume label")
	}
	used := 1 // root directory
	for i, name := range []string{"KERNEL8 IMG", "CONFIG  TXT"} {
		entry := data[32*(i+1):]
		if string(entry[:11]) != name || int(u32(entry[28:])) != len(files[i].data) {
			t.Fatalf("invalid directory entry for %s", name)
		}
		var contents []byte
		next := uint32(u16(entry[20:]))<<16 | uint32(u16(entry[26:]))
		for next < 0x0ffffff8 {
			if next < 3 || next >= uint32(clusters+2) || len(contents) >= len(files[i].data) {
				t.Fatalf("bad cluster chain for %s", name)
			}
			contents = append(contents, data[(next-2)*sector:(next-1)*sector]...)
			used++
			next = u32(fat[next*4:])
		}
		want := files[i].data
		if len(contents) < len(want) || !bytes.Equal(contents[:len(want)], want) {
			t.Fatalf("boot file mismatch for %s", name)
		}
	}
	info := part[int(u16(part[48:]))*sector:]
	if int(u32(info[488:])) != clusters-used || int(u32(info[492:])) != used+2 {
		t.Fatal("FSInfo free cluster count or hint is wrong")
	}
}

func TestBadManifest(t *testing.T) {
	file := bootFile{"config.txt", []byte{1}}
	for _, name := range []string{"CONFIG.txt", "nö.txt", "a.a.a", "a", ".txt", "abc/def.x", "longfield.txt", "a.txt!"} {
		if _, err := shortNames([]bootFile{file, {name, []byte{1}}}); err == nil {
			t.Errorf("accepted invalid or duplicate name %q", name)
		}
	}
}

func TestFirmwareOffline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bootcode.bin")
	content := []byte("fixture")
	hash := fmt.Sprintf("%x", sha256.Sum256(content))
	if _, err := firmware(path, "", hash, true); err == nil {
		t.Fatal("accepted missing firmware")
	}
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := firmware(path, "", "different", true); err == nil {
		t.Fatal("accepted modified firmware")
	}
	if got, err := firmware(path, "", hash, true); err != nil || !bytes.Equal(got, content) {
		t.Fatal("expected cached firmware", err)
	}
}

// The firmware must enter the shell even on a fresh card with no script.
func TestStandaloneConfig(t *testing.T) {
	for _, b := range []struct{ board, kernel string }{{"pi2", "kernel7.img"}, {"pi5", "kernel8.img"}} {
		cfg, err := os.ReadFile(filepath.Join("..", "..", "kernel", "pi", b.board, "config.txt"))
		if err != nil {
			t.Fatal(err)
		}
		cfg = bytes.ReplaceAll(cfg, []byte("\r\n"), []byte("\n"))
		if !bytes.Contains(cfg, []byte("kernel="+b.kernel+"\n")) || bytes.Contains(cfg, []byte("ramfs")) || bytes.Contains(cfg, []byte("run.txt")) {
			t.Fatalf("unexpected %s config: %s", b.board, cfg)
		}
	}
}
