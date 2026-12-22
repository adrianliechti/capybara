package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

func TestCreationIsExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.img")
	if err := create(path); err != nil {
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
	if err := create(path); err == nil {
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
