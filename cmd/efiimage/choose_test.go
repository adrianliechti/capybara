package main

import (
	"bytes"
	"debug/pe"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/update"
)

// The loader is in C and has its own copy of the layout.
func TestLoaderConstants(t *testing.T) {
	source, err := os.ReadFile("../../kernel/amd64/choose.c")
	if err != nil {
		t.Fatal(err)
	}
	var state [block.SectorSize]byte
	(&update.State{Start: update.B, Once: update.A, Trial: update.A}).Encode(state[:])
	line := regexp.MustCompile(`#define FIRST_LINE "(.*)\\n"`).FindSubmatch(source)
	if line == nil {
		t.Fatal("no first line")
	}
	value := func(name string) int {
		t.Helper()
		m := regexp.MustCompile(`\b` + name + ` = (\d+)`).FindSubmatch(source)
		if m == nil {
			t.Fatalf("no %s", name)
		}
		n, _ := strconv.Atoi(string(m[1]))
		return n
	}
	for name, want := range map[string]int{
		"STATE_SECTOR": update.StateSector, "SLOT_START": update.SlotStart, "SLOT_SECTORS": update.SlotSectors,
		"HEADER_SECTOR": update.HeaderSector, "HEAD_SECTORS": update.HeadSectors, "SECTOR": block.SectorSize,
	} {
		if got := value(name); got != want {
			t.Errorf("%s is %d instead of %d", name, got, want)
		}
	}
	start, once, trial := value("START_AT"), value("ONCE_AT"), value("TRIAL_AT")
	if state[start] != 'B' || state[once] != 'A' || state[trial] != 'A' {
		t.Error("the letters are elsewhere")
	}
	got := bytes.Clone(state[:len(line[1])])
	got[start], got[once], got[trial] = line[1][start], line[1][once], line[1][trial]
	if !bytes.Equal(got, line[1]) {
		t.Errorf("the first line is %q", state[:len(line[1])])
	}
	image := make([]byte, 64<<10)
	if !update.Seal(image, "pc", "1", 0, update.A) {
		t.Fatal("no header")
	}
	magic := regexp.MustCompile(`#define MAGIC 0x([0-9a-f]+)`).FindSubmatch(source)
	number, _ := strconv.ParseUint(string(magic[1]), 16, 64)
	head := image[update.HeaderSector*block.SectorSize:][:block.SectorSize]
	for i := range 8 {
		if head[i] != byte(number>>(8*i)) {
			t.Fatal("another magic number")
		}
	}
}

func TestDrive(t *testing.T) {
	object := filepath.Join(t.TempDir(), "choose.o")
	cmd := exec.Command("clang", "-target", "x86_64-unknown-none-elf", "-c", "-Os", "-ffreestanding", "-fno-stack-protector", "-mno-red-zone",
		"-mno-sse", "-fpic", "-fvisibility=hidden", "-fshort-wchar", "-o", object, "../../kernel/amd64/choose.c")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("no Clang for x86-64: %v %s", err, out)
	}
	code, err := os.ReadFile(object)
	if err != nil {
		t.Fatal(err)
	}
	program := bytes.Repeat([]byte("program "), 10000)
	image, slot, err := disk(code, "1", program)
	if err != nil {
		t.Fatal(err)
	}
	if block.CardStart(image) != update.DataStart || !bytes.HasPrefix(image[update.SlotStart*block.SectorSize:], slot) ||
		!bytes.Equal(slot[update.HeadSectors*block.SectorSize:][:len(program)], program) {
		t.Fatal("the slot does not have the program")
	}
	at := bytes.Index(image, []byte("MZ"))
	if at < 0 || at > update.SlotStart*block.SectorSize {
		t.Fatal("no loader in the first partition")
	}
	f, err := pe.NewFile(bytes.NewReader(image[at:]))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Sections) != 2 {
		t.Fatal(f.Sections)
	}
	if _, _, err := disk(code, "1", make([]byte, update.SlotSectors*block.SectorSize)); err == nil {
		t.Error("accepted a program that does not fit")
	}
}
