// Command disk creates and inspects WFS1 images from the host.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

type image struct {
	file     *os.File
	sectors  uint64
	readOnly bool
}

func (d image) Sectors() uint64 { return d.sectors }
func (d image) ReadOnly() bool  { return d.readOnly }
func (d image) Read(sector uint64, dst []byte) bool {
	if !block.Valid(d.sectors, sector, len(dst)) {
		return false
	}
	n, err := d.file.ReadAt(dst, int64(sector)*block.SectorSize)
	return err == nil && n == len(dst)
}
func (d image) Write(sector uint64, src []byte) bool {
	if d.readOnly || !block.Valid(d.sectors, sector, len(src)) {
		return false
	}
	n, err := d.file.WriteAt(src, int64(sector)*block.SectorSize)
	return err == nil && n == len(src)
}
func (d image) Flush() bool { return d.file.Sync() == nil }

func create(path string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".capybara-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := f.Truncate(fs.Sectors * block.SectorSize); err != nil {
		return err
	}
	if result := fs.Format(image{f, fs.Sectors, false}); result != fs.OK {
		return fmt.Errorf("format %s: %s", path, result)
	}
	// Publish only the completed image and never replace an existing file.
	return os.Link(f.Name(), path)
}

func run(args []string) error {
	if !(len(args) == 2 && (args[0] == "create" || args[0] == "ls" || args[0] == "check") ||
		len(args) == 3 && args[0] == "cat") {
		return fmt.Errorf("usage: disk {create|ls|check} IMAGE  or  disk cat IMAGE NAME")
	}
	path := args[1]
	if args[0] == "create" {
		return create(path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	var vol fs.Volume
	if result := vol.Mount(image{f, uint64(info.Size()) / block.SectorSize, true}); result != fs.OK {
		return fmt.Errorf("mount %s: %s", path, result)
	}
	if args[0] == "cat" {
		data, result := vol.Read([]byte(args[2]))
		if result != fs.OK {
			return fmt.Errorf("%s: %s", args[2], result)
		}
		_, err := os.Stdout.Write(data)
		return err
	}
	count := 0
	for i := 0; i < fs.MaxFiles; i++ {
		name, size := vol.Entry(i)
		if name == nil {
			continue
		}
		count++
		if args[0] == "ls" {
			fmt.Printf("%6d  %s\n", size, name)
		} else if _, result := vol.Read(name); result != fs.OK {
			return fmt.Errorf("%s: %s", name, result)
		}
	}
	if args[0] == "check" {
		fmt.Printf("WFS1 OK, %d files verified\n", count)
	}
	return nil
}
func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
