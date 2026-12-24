package bootimage

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/update"
	"github.com/adrianliechti/capybara/test/firmware"
)

func TestFAT32(t *testing.T) {
	files := []File{
		{"kernel8.img", bytes.Repeat([]byte("Arm64"), 600)},
		{"config.txt", []byte("kernel=kernel8.img\n")},
		{"efi/boot/bootx64.efi", bytes.Repeat([]byte("x"), 1025)},
		{"efi/boot/other.efi", []byte("y")},
	}
	for _, perCluster := range []int{1, 2} {
		sectors := perCluster * 66600
		part, places, err := FAT32("LABEL", files, sectors, perCluster)
		if err != nil {
			t.Fatal(err)
		}
		u16, u32 := binary.LittleEndian.Uint16, binary.LittleEndian.Uint32
		if u16(part[11:]) != sector || int(part[13]) != perCluster || part[16] != 2 ||
			int(u32(part[32:])) != sectors || u32(part[44:]) != 2 || u16(part[510:]) != 0xaa55 {
			t.Fatal("invalid boot sector")
		}
		backup := int(u16(part[50:])) * sector
		if !bytes.Equal(part[:2*sector], part[backup:backup+2*sector]) {
			t.Fatal("the backup of the boot sector or FSInfo differs")
		}
		start, length := int(u16(part[14:])), int(u32(part[36:]))
		first := start + 2*length
		clusters := (sectors - first) / perCluster
		fat := part[start*sector:][:length*sector]
		if clusters < 65525 || len(fat) < (clusters+2)*4 || !bytes.Equal(fat, part[(start+length)*sector:first*sector]) {
			t.Fatal("the FAT is too small, or its copies differ")
		}
		used := 0
		for i := 2; i < clusters+2; i++ {
			if u32(fat[4*i:]) != 0 {
				used++
			}
		}
		info := part[int(u16(part[48:]))*sector:]
		if int(u32(info[488:])) != clusters-used || int(u32(info[492:])) != used+2 || len(part) != (first+used*perCluster)*sector {
			t.Fatal("FSInfo or the size does not fit the clusters in use")
		}
		for i, file := range files {
			if !bytes.Equal(part[places[i]:][:len(file.Data)], file.Data) {
				t.Fatalf("%s is not at its place", file.Name)
			}
		}
	}
	for _, name := range []string{"CONFIG.txt", "nö.txt", "a.a.a", ".txt", "abc//def.x", "longfield.txt", "a.txt!", "config.txt/a"} {
		if _, _, err := FAT32("", []File{files[1], {name, []byte{1}}}, 66600, 1); err == nil {
			t.Errorf("accepted the name %q", name)
		}
	}
	if _, _, err := FAT32("", []File{{"a", make([]byte, 40<<20)}}, 66600, 1); err == nil {
		t.Error("accepted a file that does not fit")
	}
}

func TestDisk(t *testing.T) {
	files := []File{{"kernel8.img", bytes.Repeat([]byte("Arm64"), 600)}, {"config.txt", []byte("kernel=kernel8.img\n")}}
	slot, _, err := FAT32("CAPYBOOT", files, update.SlotSectors, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !update.Seal(slot, "pi", "1", 0, update.A) {
		t.Fatal("no header")
	}
	disk, err := Disk(nil, FAT, FAT, slot)
	if err != nil {
		t.Fatal(err)
	}
	if block.CardStart(disk) != update.DataStart || new(fs.Volume).Mount(memory(disk[update.DataStart*sector:]), make([]byte, fs.Memory)) != fs.OK {
		t.Fatal("no disk for Capybara")
	}
	start, err := firmware.Choose(bytes.NewReader(disk), "pi5", false)
	if err != nil || start.Partition != 2 || !bytes.Equal(start.Kernel, files[0].Data) {
		t.Fatal(start, err)
	}
}
