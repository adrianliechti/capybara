package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

func TestCreationIsExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.img")
	if err := create(path, 0); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() != fs.Sectors*block.SectorSize {
		t.Fatal(info, err)
	}
	d := image{f, fs.Sectors, false}
	var vol fs.Volume
	if result := vol.Mount(d); result != fs.OK {
		t.Fatal(result)
	}
	if result := vol.Write([]byte("file"), []byte("preserved"), false); result != fs.OK {
		t.Fatal(result)
	}
	if err := create(path, 0); err == nil {
		t.Fatal("replaced existing image")
	}
	if err := run([]string{"check", path}); err != nil {
		t.Fatal(err)
	}
	if result := vol.Mount(d); result != fs.OK {
		t.Fatal(result)
	}
	if b, result := vol.Read([]byte("file")); result != fs.OK || string(b) != "preserved" {
		t.Fatal(result, string(b))
	}
}

func TestVolumes(t *testing.T) {
	dir := t.TempDir()
	path, source := filepath.Join(dir, "disk.img"), filepath.Join(dir, "program")
	data := bytes.Repeat([]byte("capybara"), 200000)[:1500001]
	if err := os.WriteFile(source, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := create(path, 0); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"import", path, "a", source}); err == nil {
		t.Fatal("imported to a disk without volumes")
	}
	if err := grow(path, 20); err != nil {
		t.Fatal(err)
	}
	if err := grow(path, 10); err == nil {
		t.Fatal("made a disk smaller")
	}
	if err := run([]string{"import-image", path, "a", source}); err != nil {
		t.Fatal(err)
	}
	if err := grow(path, 40); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"import", path, "a", source}); err == nil {
		t.Fatal("replaced a volume")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d, _ := open(f, true)
	s, err := mount(d)
	if err != nil {
		t.Fatal(err)
	}
	name, kind, size, used := s.Volume(0)
	if string(name) != "a" || kind != fs.ImageVolume || size != uint64(len(data)) || used != 2<<20 || s.Total() != 23<<20 {
		t.Fatalf("%s, kind %d, %d bytes, %d used of %d", name, kind, size, used, s.Total())
	}
	h, got := new(fs.Handle), make([]byte, 1500160)
	if s.Open(h, 0, make([]uint32, 2)) != fs.OK || s.Read(h, 0, got) != fs.OK || !bytes.Equal(got[:len(data)], data) {
		t.Fatal("wrong contents")
	}
}
