package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

func TestCheckImage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hello.elf")
	// One loadable segment covers the header, its own program header
	// and the first instruction. No section headers are necessary.
	data := make([]byte, 124)
	copy(data, "\x7fELF\x02\x01\x01")
	le := binary.LittleEndian
	le.PutUint16(data[16:], 2)
	le.PutUint16(data[18:], vm.MachineARM64)
	le.PutUint32(data[20:], 1)
	le.PutUint64(data[24:], 0x10078)
	le.PutUint64(data[32:], 64)
	le.PutUint16(data[52:], 64)
	le.PutUint16(data[54:], 56)
	le.PutUint16(data[56:], 1)
	le.PutUint32(data[64:], 1)
	le.PutUint32(data[68:], 5)
	le.PutUint64(data[80:], 0x10000)
	le.PutUint64(data[96:], uint64(len(data)))
	le.PutUint64(data[104:], uint64(len(data)))
	check := func(want string, target ...string) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		err := run(append([]string{"check-image", path}, target...))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatalf("checking for %v, got %v, want %q", target, err, want)
		}
	}
	check("")
	check("", "arm64")
	check("static program has no PT_INTERP", "arm64", path)
	check("built for arm64", "amd64")
	check("unknown target", "arm")
	le.PutUint16(data[18:], vm.MachineAMD64)
	check("", "amd64")
	le.PutUint32(data[68:], 7)
	check("write and execute")
	le.PutUint32(data[64:], 3)
	check("PT_INTERP")
	data = data[:16]
	check("ELF64")
	if err := os.Truncate(path, vm.MaxImageSize+1); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"check-image", path}); err == nil || !strings.Contains(err.Error(), "1 GiB") {
		t.Fatal(err)
	}
}

func TestReadInterpreter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ld.so")
	if err := os.WriteFile(path, make([]byte, 64), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readImage(path, true); err == nil || !strings.Contains(err.Error(), "execute permission") {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := readImage(path, true); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, vm.MaxExecSize+1); err != nil {
		t.Fatal(err)
	}
	if _, err := readImage(path, true); err == nil || !strings.Contains(err.Error(), "interpreter exceeds") {
		t.Fatal(err)
	}
}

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
	d := image{file: f, sectors: fs.Sectors}
	var vol fs.Volume
	if result := vol.Mount(d, make([]byte, fs.Memory)); result != fs.OK {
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
	if result := vol.Mount(d, make([]byte, fs.Memory)); result != fs.OK {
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
	index, _ := s.Find([]byte("a"))
	name, kind, size, used := s.Volume(index)
	if string(name) != "a" || kind != fs.ImageVolume || size != uint64(len(data)) || used != 2<<20 || s.Total() != 31<<20 {
		t.Fatalf("%s, kind %d, %d bytes, %d used of %d", name, kind, size, used, s.Total())
	}
	h, got := new(fs.Handle), make([]byte, 1500160)
	if s.Open(h, index, make([]uint32, 2)) != fs.OK || s.Read(h, 0, got) != fs.OK || !bytes.Equal(got[:len(data)], data) {
		t.Fatal("wrong contents")
	}
}

func TestCreateVolume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disk.img")
	if err := create(path, 40); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"create-volume", path, "target", "16"}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"create-volume", path, "target", "8"},
		{"create-volume", path, "bad", "0"},
		{"create-volume", path, "bad", "-1"},
		{"create-volume", path, "bad", "18446744073709551616"},
	} {
		if err := run(args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d, err := open(f, true)
	if err != nil {
		t.Fatal(err)
	}
	s, err := mount(d)
	if err != nil {
		t.Fatal(err)
	}
	i, _ := s.Find([]byte("target"))
	if _, kind, size, used := s.Volume(i); kind != fs.DiskVolume || size != 16<<20 || used != 0 {
		t.Fatalf("kind %d, size %d, used %d", kind, size, used)
	}
}

func TestPut(t *testing.T) {
	dir := t.TempDir()
	path, source := filepath.Join(dir, "disk.img"), filepath.Join(dir, "in")
	want := bytes.Repeat([]byte("capybara"), 300000)
	if err := os.WriteFile(source, want, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"create", path, "40"}, {"put", path, source, "big"}, {"put", path, source, "again"}, {"put", path, os.DevNull, "again"}, {"check", path}} {
		if err := run(args); err != nil {
			t.Fatal(args, err)
		}
	}
	if err := run([]string{"put", path, source, "none/big"}); err == nil {
		t.Fatal("wrote to a missing directory")
	}
	for _, args := range [][]string{{"mkdir", path, "lib"}, {"mkdir", path, "lib/data"}, {"put", path, source, "lib/data/in"}} {
		if err := run(args); err != nil {
			t.Fatal(args, err)
		}
	}
	if err := run([]string{"mkdir", path, "lib/data/in"}); err == nil {
		t.Fatal("replaced a file with a directory")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d, _ := open(f, true)
	v, err := files(d)
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := show(v, "big", &got); err != nil || !bytes.Equal(got.Bytes(), want) {
		t.Fatal(err, got.Len())
	}
	if e, result := v.Stat([]byte("again")); result != fs.OK || e.Size != 0 {
		t.Fatal(result, e.Size)
	}
	if e, result := v.Stat([]byte("lib/data/in")); result != fs.OK || e.Size != uint64(len(want)) {
		t.Fatal(result, e.Size)
	}
}

func TestExport(t *testing.T) {
	dir := t.TempDir()
	path, source, target := filepath.Join(dir, "disk.img"), filepath.Join(dir, "in"), filepath.Join(dir, "out")
	want := make([]byte, 3<<20+100) // with a hole, and not a whole sector
	copy(want, "start")
	copy(want[len(want)-3:], "end")
	if err := os.WriteFile(source, want, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"create", path, "64"}, {"import", path, "v", source}, {"export", path, "v", target}} {
		if err := run(args); err != nil {
			t.Fatal(args, err)
		}
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimRight(got, "\x00"), want) || len(got) < len(want) || len(got) >= len(want)+1<<20 {
		t.Fatalf("got %d bytes back, want %d", len(got), len(want))
	}
	if run([]string{"export", path, "v", target}) == nil {
		t.Error("replaced a file")
	}
	// A clone keeps what the volume had.
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d, _ := open(f, false)
	s, err := mount(d)
	if err != nil {
		t.Fatal(err)
	}
	if result := s.Clone([]byte("v"), []byte("clone")); result != fs.OK {
		t.Fatal(result)
	}
	index, _ := s.Find([]byte("v"))
	if _, _, _, used := s.Volume(index); used != 2*fs.ChunkSize {
		t.Fatalf("sparse volume uses %d bytes", used)
	}
	h := new(fs.Handle)
	if s.Open(h, index, make([]uint32, 4)) != fs.OK || s.Write(h, 0, make([]byte, 512)) != fs.OK || s.Flush() != fs.OK {
		t.Fatal("write")
	}
	for name, first := range map[string]string{"v": "\x00\x00\x00\x00\x00", "clone": "start"} {
		target := filepath.Join(dir, name)
		if err := run([]string{"export", path, name, target}); err != nil {
			t.Fatal(err)
		}
		copy(want, first)
		got, err := os.ReadFile(target)
		if err != nil || !bytes.Equal(got[:len(want)], want) {
			t.Errorf("%s has %q, %v", name, got[:8], err)
		}
	}
	if err := run([]string{"volumes", path}); err != nil {
		t.Error(err)
	}
	if run([]string{"export", path, "w", target + "2"}) == nil {
		t.Error("exported a missing volume")
	}
}

func TestNativeFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "private.img")
	name := "my lib/a-script-name-longer-than-the-shell-file-limit-123456789.ts"
	if err := create(path, 16); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"mkdir", path, "my lib"}); err == nil {
		t.Fatal("accepted a space in a shell directory name")
	}
	src := filepath.Join(dir, "helper")
	if err := os.WriteFile(src, []byte("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(src, 0751); err != nil {
		t.Fatal(err)
	}
	when := time.Unix(1730000000, 0)
	if err := os.Chtimes(src, when, when); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--native", "mkdir", path, "my lib"}, {"--native", "put", path, src, name}, {"--native", "cat", path, name}, {"--native", "check", path}} {
		if err := run(args); err != nil {
			t.Fatal(args, err)
		}
	}
	if err := run([]string{"--native", "mkdir", path, ".."}); err == nil {
		t.Fatal("accepted parent traversal")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d, err := open(f, true)
	if err != nil {
		t.Fatal(err)
	}
	v, err := mountFiles(d, true)
	if err != nil {
		t.Fatal(err)
	}
	e, result := v.Stat([]byte(name))
	if result != fs.OK {
		t.Fatal(result)
	}
	if mode, modified := v.Attributes(e.Number); mode != 0751 || modified != uint64(when.UnixNano()) {
		t.Fatalf("imported mode %#o, mtime %d", mode, modified)
	}
	if data, result := v.Read([]byte(name)); result != fs.OK || string(data) != "payload" {
		t.Fatal(result, string(data))
	}
}

func TestPackNative(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	lib := filepath.Join(root, "lib")
	if err := os.MkdirAll(lib, 0755); err != nil {
		t.Fatal(err)
	}
	name := "lib/" + strings.Repeat("long", 14) + ".so"
	if err := os.WriteFile(filepath.Join(root, name), []byte("library"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, name), 0751); err != nil {
		t.Fatal(err)
	}
	// The absolute link must remain a guest path. The dangling link and
	// a loop must be copied verbatim without walking their targets.
	links := map[string]string{"lib64": "lib", "lib/ld.so": "/" + name, "missing": "../absent", "cycle": "cycle"}
	for path, target := range links {
		if err := os.Symlink(target, filepath.Join(root, path)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(lib, 0750); err != nil {
		t.Fatal(err)
	}
	when := time.Unix(1740000000, 0)
	if err := os.Chtimes(lib, when, when); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "files.img")
	args := []string{"--native", "create", path, "8", root}
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	if err := run(args); !os.IsExist(err) {
		t.Fatalf("second create: %v", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d, err := open(f, true)
	if err != nil {
		t.Fatal(err)
	}
	v, err := mountFiles(d, true)
	if err != nil {
		t.Fatal(err)
	}
	if id, r := v.Directory([]byte("lib")); r != fs.OK {
		t.Fatal(r)
	} else if mode, modified := v.Attributes(id); mode != 0750 || modified != uint64(when.UnixNano()) {
		t.Fatalf("lib mode %#o, mtime %d", mode, modified)
	}
	for path, target := range links {
		e, r := v.Stat([]byte(path))
		if r != fs.OK || !v.SymlinkAt(e.Number) {
			t.Fatalf("%q: expected link, got %v", path, r)
		}
		if b, r := v.Read([]byte(path)); r != fs.OK || string(b) != target {
			t.Fatalf("%q: got %q %v", path, b, r)
		}
	}
	if e, r := v.Stat([]byte(name)); r != fs.OK || v.SymlinkAt(e.Number) {
		t.Fatal(r)
	} else if mode, _ := v.Attributes(e.Number); mode != 0751 {
		t.Fatalf("library mode %#o", mode)
	}
	if got, r := v.Read([]byte(name)); r != fs.OK || string(got) != "library" {
		t.Fatal(r, string(got))
	}
}

func TestPackLargeNative(t *testing.T) {
	path := filepath.Join(t.TempDir(), "files.img")
	if err := run([]string{"--native", "create", path, "8192", t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() != 8<<30 {
		t.Fatal(info, err)
	}
}

func TestPackNativeFailure(t *testing.T) {
	dir, root := t.TempDir(), t.TempDir()
	reject := func(dir, size string) {
		t.Helper()
		path := filepath.Join(dir, "files.img")
		if err := run([]string{"--native", "create", path, size, root}); err == nil {
			t.Fatalf("accepted output %s, size %s", path, size)
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("published incomplete image %s: %v", path, err)
		}
	}
	reject(dir, "7")
	reject(dir, "262145")
	reject(root, "8")
	if err := os.WriteFile(filepath.Join(root, strings.Repeat("a", fs.UnixMaxName+1)), nil, 0600); err != nil {
		t.Fatal(err)
	}
	reject(dir, "16")
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("temporary files: %v %v", entries, err)
	}
}
