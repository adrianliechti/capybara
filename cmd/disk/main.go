// Command disk creates and inspects Capybara disks from the host: the shell's
// files (WFS1) and the volumes of virtual machines behind them.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

type image struct {
	file     *os.File
	first    uint64 // on an SD card for a Raspberry Pi, see block.CardStart
	sectors  uint64
	readOnly bool
}

func (d image) Sectors() uint64 { return d.sectors }
func (d image) ReadOnly() bool  { return d.readOnly }
func (d image) Read(sector uint64, dst []byte) bool {
	if !block.Valid(d.sectors, sector, len(dst)) {
		return false
	}
	n, err := d.file.ReadAt(dst, int64(d.first+sector)*block.SectorSize)
	return err == nil && n == len(dst)
}
func (d image) Write(sector uint64, src []byte) bool {
	if d.readOnly || !block.Valid(d.sectors, sector, len(src)) {
		return false
	}
	n, err := d.file.WriteAt(src, int64(d.first+sector)*block.SectorSize)
	return err == nil && n == len(src)
}
func (d image) Flush() bool { return d.file.Sync() == nil }

func open(f *os.File, readOnly bool) (image, error) {
	info, err := f.Stat()
	if err != nil {
		return image{}, err
	}
	d := image{file: f, sectors: uint64(info.Size()) / block.SectorSize, readOnly: readOnly}
	var sector [block.SectorSize]byte
	if d.Read(0, sector[:]) {
		if first := block.CardStart(sector[:]); first < d.sectors {
			d.first, d.sectors = first, d.sectors-first
		}
	}
	return d, nil
}

// create makes a disk of a number of MiB. Zero is one without volumes.
func create(path string, mib uint64) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".capybara-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	sectors := max(fs.Sectors, mib<<20/block.SectorSize)
	if err := f.Truncate(int64(sectors) * block.SectorSize); err != nil {
		return err
	}
	d := image{file: f, sectors: sectors}
	result := fs.Format(d)
	if result == fs.OK && mib != 0 {
		result = new(fs.Store).Format(d)
	}
	if result != fs.OK {
		return fmt.Errorf("format %s: %s", path, result)
	}
	// Publish only the completed image and never replace an existing file.
	return os.Link(f.Name(), path)
}

func mount(d image) (*fs.Store, error) {
	s := new(fs.Store)
	memory := make([]byte, fs.StoreChunks(d.sectors)*8+block.MaxTransfer)
	if result := s.Mount(d, memory); result != fs.OK {
		return nil, fmt.Errorf("volumes: %s", result)
	}
	return s, nil
}

// grow makes a disk larger, and adds volumes to one that had none.
func grow(path string, mib uint64) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	d, err := open(f, false)
	if err != nil {
		return err
	}
	if result := new(fs.Volume).Mount(d); result != fs.OK {
		return fmt.Errorf("mount %s: %s", path, result)
	}
	sectors := mib << 20 / block.SectorSize
	if sectors < d.first+d.sectors {
		return fmt.Errorf("%s has %d MiB already", path, (d.first+d.sectors)*block.SectorSize>>20)
	}
	had := d.sectors >= fs.StoreSectors
	if err := f.Truncate(int64(sectors) * block.SectorSize); err != nil {
		return err
	}
	d.sectors = sectors - d.first
	if !had || new(fs.Store).Blank(d) {
		if result := new(fs.Store).Format(d); result != fs.OK {
			return fmt.Errorf("volumes: %s", result)
		}
	}
	_, err = mount(d)
	return err
}

// importVolume copies a file to a new volume, or a program's image.
func importVolume(path, name, source string, kind fs.VolumeKind) error {
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	d, err := open(f, false)
	if err != nil {
		return err
	}
	s, err := mount(d)
	if err != nil {
		return err
	}
	if result := s.Create([]byte(name), kind, uint64(info.Size())); result != fs.OK {
		return fmt.Errorf("%s: %s", name, result)
	}
	index, _ := s.Find([]byte(name))
	h := new(fs.Handle)
	if result := s.Open(h, index, make([]uint32, fs.TableSize(h.Size()+uint64(info.Size())))); result != fs.OK {
		return fmt.Errorf("%s: %s", name, result)
	}
	buf := make([]byte, block.MaxTransfer)
	for at := uint64(0); at < uint64(info.Size()); at += block.MaxTransfer {
		clear(buf)
		n, err := io.ReadFull(src, buf)
		if err != nil && err != io.ErrUnexpectedEOF {
			s.Remove([]byte(name))
			return err
		}
		n = (n + block.SectorSize - 1) &^ (block.SectorSize - 1)
		if result := s.Write(h, at, buf[:n]); result != fs.OK {
			s.Remove([]byte(name))
			return fmt.Errorf("%s: %s", name, result)
		}
	}
	if result := s.Flush(); result != fs.OK {
		return fmt.Errorf("%s: %s", name, result)
	}
	return nil
}

// exportVolume copies a volume to a new file. Parts that were never written
// stay holes.
func exportVolume(d image, name, target string) error {
	s, err := mount(d)
	if err != nil {
		return err
	}
	index, result := s.Find([]byte(name))
	if result != fs.OK {
		return fmt.Errorf("%s: %s", name, result)
	}
	_, _, size, _ := s.Volume(index)
	h := new(fs.Handle)
	if result := s.Open(h, index, make([]uint32, fs.TableSize(size))); result != fs.OK {
		return fmt.Errorf("%s: %s", name, result)
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	buf := make([]byte, block.MaxTransfer)
	for at := uint64(0); at < size && err == nil; at += uint64(len(buf)) {
		if !s.Mapped(h, at) {
			continue
		}
		n := min(size-at, uint64(len(buf)))
		sectors := (n + block.SectorSize - 1) &^ (block.SectorSize - 1)
		if result := s.Read(h, at, buf[:sectors]); result != fs.OK {
			err = fmt.Errorf("%s: %s", name, result)
			break
		}
		_, err = f.WriteAt(buf[:n], int64(at))
	}
	if err == nil {
		err = f.Truncate(int64(size))
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		os.Remove(target)
	}
	return err
}

func listVolumes(d image) error {
	s, err := mount(d)
	if err != nil {
		return err
	}
	for i := range fs.MaxVolumes {
		if name, kind, size, used := s.Volume(i); name != nil {
			fmt.Printf("%-5s  %s  %d bytes, %d used\n", []string{"disk", "image"}[kind&1], name, size, used)
		}
	}
	fmt.Printf("free   %d of %d bytes\n", s.Free(), s.Total())
	return nil
}

const usage = `usage: disk create IMAGE [MIB]
       disk grow IMAGE MIB
       disk {ls|check|volumes} IMAGE
       disk cat IMAGE NAME
       disk {import|import-image} IMAGE VOLUME FILE
       disk export IMAGE NAME FILE`

func run(args []string) error {
	op := ""
	if len(args) > 1 {
		op = args[0]
	}
	switch {
	case op == "create" && len(args) == 2:
		return create(args[1], 0)
	case (op == "create" || op == "grow") && len(args) == 3:
		mib, err := strconv.ParseUint(args[2], 10, 32)
		if err != nil {
			return err
		}
		if op == "grow" {
			return grow(args[1], mib)
		}
		return create(args[1], mib)
	case op == "import" && len(args) == 4:
		return importVolume(args[1], args[2], args[3], fs.DiskVolume)
	case op == "import-image" && len(args) == 4:
		return importVolume(args[1], args[2], args[3], fs.ImageVolume)
	case (op == "ls" || op == "check" || op == "volumes") && len(args) == 2, op == "cat" && len(args) == 3, op == "export" && len(args) == 4:
	default:
		return errors.New(usage)
	}
	path := args[1]
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	d, err := open(f, true)
	if err != nil {
		return err
	}
	if op == "volumes" {
		return listVolumes(d)
	}
	if op == "export" {
		return exportVolume(d, args[2], args[3])
	}
	var vol fs.Volume
	if result := vol.Mount(d); result != fs.OK {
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
