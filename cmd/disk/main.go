// Command disk creates and inspects Capybara disks from the host: the shell's
// files (WFS2) and the volumes of virtual machines behind them.
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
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
	return createImage(path, mib, "")
}

func createImage(path string, mib uint64, root string) error {
	if root != "" && (mib < 8 || mib > fs.MaxNativeSize>>20) {
		return errors.New("native volume size must be between 8 MiB and 256 GiB")
	}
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
	var seed [16]byte
	rand.Read(seed[:])
	result := (&fs.Volume{UUID: fs.NewUUID(seed)}).Format(d)
	if result == fs.OK && mib != 0 && (root == "" || sectors >= fs.StoreSectors) {
		result = new(fs.Store).Format(d)
	}
	if result != fs.OK {
		return fmt.Errorf("format %s: %s", path, result)
	}
	if root != "" {
		if err := packNative(d, root); err != nil {
			return err
		}
	}
	// Publish only the completed image and never replace an existing file.
	return os.Link(f.Name(), path)
}

func mount(d image) (*fs.Store, error) {
	s := new(fs.Store)
	if result := s.Mount(d, make([]byte, fs.StoreMemory(fs.StoreChunks(d.sectors)))); result != fs.OK {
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
	if _, err := files(d); err != nil {
		return err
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
	_, err = files(d)
	return err
}

// files mounts the shell's files, with the store if there is one.
func files(d image) (*fs.Volume, error) {
	return mountFiles(d, false)
}

func mountFiles(d image, native bool) (*fs.Volume, error) {
	v := &fs.Volume{UnixNames: native}
	if result := v.Mount(d, make([]byte, fs.Memory)); result != fs.OK {
		return nil, fmt.Errorf("files: %s", result)
	}
	if s, err := mount(d); err == nil {
		n := fs.StoreChunks(d.sectors)
		result := v.Extend(s, make([]uint64, n*fs.ExtendWords), make([]uint32, n))
		if result != fs.OK && result != fs.ReadOnly {
			return nil, fmt.Errorf("files: %s", result)
		}
	}
	return v, nil
}

// walk calls a function for all files and directories, with their paths.
func walk(v *fs.Volume, dir int, prefix string, visit func(path string, e fs.Info) error) error {
	for e, ok := v.Next(dir, nil); ok; e, ok = v.Next(dir, e.Name) {
		path := prefix + string(e.Name)
		if err := visit(path, e); err != nil {
			return err
		}
		if e.Directory {
			if err := walk(v, e.Number, path+"/", visit); err != nil {
				return err
			}
		}
	}
	return nil
}

func list(v *fs.Volume) error {
	return walk(v, 0, "", func(path string, e fs.Info) error {
		if v.UnixNames {
			path = strconv.Quote(path)
		}
		if e.Directory {
			fmt.Printf("%6s  %s/\n", "dir", path)
		} else {
			fmt.Printf("%6d  %s\n", e.Size, path)
		}
		return nil
	})
}

func check(v *fs.Volume) error {
	if v.Damaged() {
		return errors.New("files are missing because the disk is damaged")
	}
	count := 0
	err := walk(v, 0, "", func(path string, e fs.Info) error {
		if e.Directory {
			return nil
		}
		count++
		if result := v.Verify([]byte(path)); result != fs.OK {
			return fmt.Errorf("%s: %s", path, result)
		}
		return nil
	})
	if err == nil {
		fmt.Printf("WFS2 OK, %d files verified\n", count)
	}
	return err
}

func show(v *fs.Volume, name string, w io.Writer) error {
	f, result := v.Open([]byte(name))
	if result != fs.OK {
		return fmt.Errorf("%s: %s", name, result)
	}
	if result := v.Verify([]byte(name)); result != fs.OK {
		return fmt.Errorf("%s: %s", name, result)
	}
	buf := make([]byte, 1<<20)
	for at := uint64(0); at < f.Size; at += uint64(len(buf)) {
		n, result := v.ReadAt(&f, at, buf)
		if result != fs.OK {
			return fmt.Errorf("%s: %s", name, result)
		}
		if _, err := w.Write(buf[:n]); err != nil {
			return err
		}
	}
	return nil
}

// put copies a file of the host to one on the disk.
func put(v *fs.Volume, source, name string) error {
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	return putFile(v, src, name, make([]byte, 1<<20))
}

func putFile(v *fs.Volume, src *os.File, name string, buf []byte) error {
	var result fs.Result
	if v.UnixNames {
		info, err := src.Stat()
		if err != nil {
			return err
		}
		result = v.CreateFile([]byte(name), uint64(info.Mode().Perm()), uint64(info.ModTime().UnixNano()), false)
	} else {
		result = v.Create([]byte(name), false)
	}
	for result == fs.OK {
		n, err := src.Read(buf)
		if n > 0 {
			result = v.Append(buf[:n])
			continue
		}
		if err != io.EOF {
			v.Abort()
			return err
		}
		result = v.Commit()
		break
	}
	if result != fs.OK {
		v.Abort()
		return fmt.Errorf("%s: %s", name, result)
	}
	return nil
}

func readImage(path string, loader bool) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() < 64 {
		return nil, fmt.Errorf("%s: expected an ELF64 executable", path)
	}
	if loader && info.Size() > vm.MaxExecSize {
		return nil, fmt.Errorf("%s: interpreter exceeds the %d MiB limit", path, vm.MaxExecSize>>20)
	}
	if info.Size() > vm.MaxImageSize {
		return nil, fmt.Errorf("%s: program image exceeds the 1 GiB limit", path)
	}
	if loader && info.Mode().Perm()&0111 == 0 {
		return nil, fmt.Errorf("%s: interpreter needs execute permission", path)
	}
	data := make([]byte, info.Size())
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, err
	}
	return data, nil
}

// Use the kernel's ELF parser. Only read files explicitly supplied by the
// caller. In particular, PT_INTERP names a guest path, never a host path.
func checkImage(path, target, interpreter string) error {
	if target != "" && target != "arm64" && target != "amd64" {
		return fmt.Errorf("unknown target %q, use arm64 or amd64", target)
	}
	data, err := readImage(path, false)
	if err != nil {
		return err
	}
	machine := uint64(binary.LittleEndian.Uint16(data[18:]))
	var img vm.Image
	if result := img.CheckMachine(data, machine); result != vm.ImageOK {
		return fmt.Errorf("%s: %s", path, result)
	}
	arch, kind, linkage := "arm64", "executable", "static"
	if machine == vm.MachineAMD64 {
		arch = "amd64"
	}
	if target != "" && arch != target {
		return fmt.Errorf("%s: built for %s, requested %s", path, arch, target)
	}
	if len(img.Interpreter) > fs.MaxPath {
		return fmt.Errorf("%s: interpreter path exceeds %d bytes", path, fs.MaxPath)
	}
	if binary.LittleEndian.Uint16(data[16:]) == 3 {
		kind = "PIE"
	}
	if interpreter != "" {
		if img.Interpreter == nil {
			return fmt.Errorf("%s: static program has no PT_INTERP", path)
		}
		ld, err := readImage(interpreter, true)
		if err != nil {
			return err
		}
		if result := img.AddInterpreter(ld); result != vm.ImageOK {
			return fmt.Errorf("%s: %s", interpreter, result)
		}
	}
	if img.Interpreter != nil {
		linkage = "dynamic"
	}
	fmt.Printf("%s: %s %s %s, %d bytes, entry %#x\n", path, arch, linkage, kind, len(data), img.Entry)
	if img.Interpreter != nil {
		fmt.Printf("interpreter %q", img.Interpreter)
		if interpreter != "" {
			fmt.Printf(" (checked %s, starts at %#x)", interpreter, img.Start)
		}
		fmt.Println()
		printLibraries(data)
	}
	return nil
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
	if result := s.Open(h, index, make([]uint32, fs.TableSize(uint64(info.Size())))); result != fs.OK {
		return fmt.Errorf("%s: %s", name, result)
	}
	buf := make([]byte, block.MaxTransfer)
	var zeros [block.MaxTransfer]byte
	for at := uint64(0); at < uint64(info.Size()); at += block.MaxTransfer {
		n, err := io.ReadFull(src, buf)
		if err != nil && err != io.ErrUnexpectedEOF {
			s.Remove([]byte(name))
			return err
		}
		// Keep sparse disks sparse. Always write the first transfer so
		// even an all-zero import is distinct from a new, empty volume.
		if kind == fs.DiskVolume && at != 0 && bytes.Equal(buf[:n], zeros[:n]) {
			continue
		}
		end := (n + block.SectorSize - 1) &^ (block.SectorSize - 1)
		clear(buf[n:end])
		if result := s.Write(h, at, buf[:end]); result != fs.OK {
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
		if name, kind, size, used := s.Volume(i); name != nil && kind == fs.FilesVolume {
			if used != 0 {
				fmt.Printf("files  %d used by large files\n", used)
			}
		} else if name != nil {
			fmt.Printf("%-5s  %s  %d bytes, %d used", []string{"disk", "image"}[kind&1], name, size, used)
			if common := s.Common(i); common != 0 {
				fmt.Printf(", %d of it shared", common)
			}
			fmt.Println()
		}
	}
	fmt.Printf("free   %d of %d bytes\n", s.Free(), s.Total())
	return nil
}

const usage = `usage: disk create IMAGE [MIB]
       disk grow IMAGE MIB
       disk uuid IMAGE [new]
       disk label IMAGE [NAME]
       disk check-image FILE [arm64|amd64 [INTERPRETER]]
       disk --native create IMAGE MIB DIRECTORY
       disk volumes IMAGE
       disk create-volume IMAGE NAME MIB
       disk [--native] {ls|check} IMAGE
       disk [--native] cat IMAGE NAME
       disk [--native] mkdir IMAGE NAME
       disk [--native] put IMAGE FILE NAME
       disk {import|import-image} IMAGE VOLUME FILE
       disk export IMAGE NAME FILE
       disk update CARD FILE    a version of Capybara, if neither starts`

func run(args []string) error {
	native := len(args) != 0 && args[0] == "--native"
	if native {
		args = args[1:]
	}
	op := ""
	if len(args) > 1 {
		op = args[0]
	}
	if native && op == "create" && len(args) == 4 && args[3] != "" {
		mib, err := strconv.ParseUint(args[2], 10, 32)
		if err != nil {
			return err
		}
		return createImage(args[1], mib, args[3])
	}
	if native && op != "ls" && op != "check" && op != "cat" && op != "mkdir" && op != "put" {
		return errors.New(usage)
	}
	switch {
	case op == "check-image" && len(args) <= 4:
		var target, interpreter string
		if len(args) >= 3 {
			target = args[2]
		}
		if len(args) == 4 {
			interpreter = args[3]
		}
		return checkImage(args[1], target, interpreter)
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
	case op == "update" && len(args) == 3:
		return repair(args[1], args[2])
	case op == "import" && len(args) == 4:
		return importVolume(args[1], args[2], args[3], fs.DiskVolume)
	case op == "import-image" && len(args) == 4:
		return importVolume(args[1], args[2], args[3], fs.ImageVolume)
	case (op == "uuid" || op == "label") && (len(args) == 2 || len(args) == 3),
		(op == "ls" || op == "check" || op == "volumes") && len(args) == 2,
		(op == "cat" || op == "mkdir") && len(args) == 3,
		(op == "create-volume" || op == "export" || op == "put") && len(args) == 4:
	default:
		return errors.New(usage)
	}
	path := args[1]
	flags := os.O_RDONLY
	if op == "create-volume" || op == "mkdir" || op == "put" || (op == "label" || op == "uuid") && len(args) == 3 {
		flags = os.O_RDWR
	}
	f, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	d, err := open(f, flags == os.O_RDONLY)
	if err != nil {
		return err
	}
	if op == "volumes" {
		return listVolumes(d)
	}
	if op == "create-volume" {
		mib, err := strconv.ParseUint(args[3], 10, 32)
		if err != nil {
			return err
		}
		s, err := mount(d)
		if err != nil {
			return err
		}
		if result := s.Create([]byte(args[2]), fs.DiskVolume, mib<<20); result != fs.OK {
			return fmt.Errorf("%s: %s", args[2], result)
		}
		return nil
	}
	if op == "export" {
		return exportVolume(d, args[2], args[3])
	}
	v, err := mountFiles(d, native)
	if err != nil {
		return err
	}
	switch op {
	case "label", "uuid":
		if len(args) == 3 {
			id, label := v.UUID, v.Label()
			if op == "label" {
				label = []byte(args[2])
			} else if args[2] != "new" {
				return errors.New(usage)
			}
			if op == "uuid" || !id.Valid() {
				var seed [16]byte
				rand.Read(seed[:])
				id = fs.NewUUID(seed)
			}
			if result := v.Identify(id, label); result != fs.OK {
				return fmt.Errorf("%s: %s", op, result)
			}
		}
		if op == "label" {
			fmt.Println(string(v.Label()))
		} else if v.UUID.Valid() {
			fmt.Println(string(v.UUID[:]))
		}
		return nil
	case "put":
		return put(v, args[2], args[3])
	case "mkdir":
		if result := v.MakeDirectory([]byte(args[2])); result != fs.OK {
			return fmt.Errorf("%s: %s", args[2], result)
		}
		return nil
	case "cat":
		return show(v, args[2], os.Stdout)
	case "ls":
		return list(v)
	}
	return check(v)
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
