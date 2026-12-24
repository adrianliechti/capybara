package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/bootimage"
	"github.com/adrianliechti/capybara/internal/update"
	"github.com/adrianliechti/capybara/test/firmware"
)

// A card whose versions are both gone starts again, and keeps its files.
func TestRepair(t *testing.T) {
	dir := t.TempDir()
	version := func(name, machine string) []byte {
		slot, _, err := bootimage.FAT32("CAPYBOOT", []bootimage.File{
			{Name: "kernel8.img", Data: []byte(name)},
			{Name: "config.txt", Data: []byte("kernel=kernel8.img\n")},
		}, update.SlotSectors, 2)
		if err != nil || !update.Seal(slot, machine, name, 0, update.A) {
			t.Fatal("no version", err)
		}
		return slot
	}
	save := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	image, err := bootimage.Disk(nil, bootimage.FAT, bootimage.FAT, version("one", "pi"))
	if err != nil {
		t.Fatal(err)
	}
	card := save("card.img", image)
	note := save("note", []byte("kept"))
	if err := run([]string{"put", card, note, "note"}); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(card, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var state [block.SectorSize]byte
	(&update.State{Start: update.B}).Encode(state[:]) // where there is nothing
	f.WriteAt(state[:], update.StateSector*block.SectorSize)
	f.WriteAt(make([]byte, 1<<20), (update.SlotStart+1000)*block.SectorSize)

	damaged := version("two", "pi")
	short := save("short.update", damaged[:1<<16])
	damaged[1<<16] ^= 1
	for file, want := range map[string]string{
		save("pc.update", version("two", "pc")): "kind of machine",
		short:                                   "damaged",
		save("damaged.update", damaged):         "damaged",
	} {
		if err := run([]string{"update", card, file}); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", file, err)
		}
	}
	good := save("two.update", version("two", "pi"))
	if err := run([]string{"update", note, good}); err == nil {
		t.Fatal("wrote to something that is no card")
	}
	if err := run([]string{"update", card, good}); err != nil {
		t.Fatal(err)
	}
	start, err := firmware.Choose(f, "pi5", false)
	if err != nil || start.Partition != 2 || string(start.Kernel) != "two" {
		t.Fatal(start, err)
	}
	d, err := open(f, true)
	if err != nil {
		t.Fatal(err)
	}
	v, err := files(d)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := show(v, "note", &out); err != nil || out.String() != "kept" {
		t.Fatal(out.String(), err)
	}
}
