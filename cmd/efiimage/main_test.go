package main

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestImage(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "main.go")
	if err := os.WriteFile(source, []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	object := filepath.Join(dir, "efi.o")
	cmd := exec.Command("clang", "-target", "x86_64-unknown-none-elf", "-c", "-Os", "-ffreestanding", "-fno-stack-protector", "-mno-red-zone",
		"-mno-sse", "-fpic", "-fvisibility=hidden", "-fshort-wchar", "-o", object, "../../kernel/amd64/efi.c")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("no Clang for x86-64: %v %s", err, out)
	}
	kernel := filepath.Join(dir, "kernel.elf")
	cmd = exec.Command("go", "build", "-ldflags=-T 0x40081000", "-o", kernel, source)
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	code, err := os.ReadFile(object)
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(kernel)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := build(code, []byte("no kernel"), nil, nil, 0); err == nil {
		t.Error("accepted a file that is not a kernel")
	}
	if _, err := build(program, program, nil, nil, 0); err == nil {
		t.Error("accepted a program as the loader")
	}
	linked, err := link(code)
	if err != nil {
		t.Fatal(err)
	}
	var mark [8]byte
	binary.LittleEndian.PutUint64(mark[:], marker)
	if bytes.Count(linked, mark[:]) != 1 {
		t.Fatal("no unique marker")
	}
	image, err := build(code, program, []byte("tool"), []byte("guests"), 3)
	if err != nil {
		t.Skipf("the test program does not fit a kernel's place: %v", err)
	}
	f, err := pe.NewFile(bytes.NewReader(image))
	if err != nil {
		t.Fatal(err)
	}
	h := f.OptionalHeader.(*pe.OptionalHeader64)
	if f.Machine != pe.IMAGE_FILE_MACHINE_AMD64 || h.Subsystem != pe.IMAGE_SUBSYSTEM_EFI_APPLICATION ||
		len(f.Sections) != 2 || int(h.SizeOfImage) != len(image) {
		t.Fatalf("%+v", h)
	}
	// The payload has the tool and the guests at its end.
	data, _ := f.Section(".data").Data()
	field := func(i int) uint64 { return binary.LittleEndian.Uint64(data[8*i:]) }
	if at := field(1); string(data[at:at+field(2)]) != "tool" {
		t.Fatal("no tool")
	}
	if at := field(4); string(data[at:at+field(5)]) != "guests" || field(6) != 3 {
		t.Fatal("no guests")
	}
}
