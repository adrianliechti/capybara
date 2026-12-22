package vm

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func sampleELF() []byte {
	b := make([]byte, Page+4)
	copy(b, "\x7fELF\x02\x01\x01")
	le := binary.LittleEndian
	le.PutUint16(b[16:], 2)
	le.PutUint16(b[18:], 183)
	le.PutUint32(b[20:], 1)
	le.PutUint64(b[24:], 0x10000)
	le.PutUint64(b[32:], 64)
	le.PutUint16(b[52:], 64)
	le.PutUint16(b[54:], 56)
	le.PutUint16(b[56:], 1)
	p := b[64:]
	le.PutUint32(p, 1)
	le.PutUint32(p[4:], 5)
	le.PutUint64(p[8:], Page)
	le.PutUint64(p[16:], 0x10000)
	le.PutUint64(p[32:], 4)
	le.PutUint64(p[40:], Page*2)
	copy(b[Page:], "abcd")
	return b
}

func TestELF(t *testing.T) {
	var img Image
	b := sampleELF()
	if !img.Parse(b) {
		t.Fatal("valid ELF rejected")
	}
	if prot, data := img.Lookup(0x10fff); prot != Read|Exec || !bytes.Equal(data, []byte("abcd")) {
		t.Fatalf("bad page: %d %x", prot, data)
	}
	if prot, data := img.Lookup(0x11000); prot != Read|Exec || len(data) != 0 {
		t.Fatal("BSS should be zero")
	}
	if prot, _ := img.Lookup(0x12000); prot != 0 {
		t.Fatal("mapping past segment")
	}
	for _, cut := range []int{0, 63, 90, Page + 2} {
		if img.Parse(b[:cut]) {
			t.Fatalf("accepted truncated ELF of %d bytes", cut)
		}
	}
	for _, offset := range []int{0, 4, 5, 6, 16, 18, 20, 24, 39, 52, 54, 56, 64, 72, 80, 96} {
		b := sampleELF()
		b[offset] = 255
		if img.Parse(b) {
			t.Errorf("accepted malformed ELF at %d", offset)
		}
	}
	b[68] = 7
	if img.Parse(b) {
		t.Fatal("accepted writable text")
	}
}

func TestExecutableAddressWindows(t *testing.T) {
	// sampleELF maps two 4 KiB pages beginning at the supplied VA.
	for _, tc := range []struct {
		addr uint64
		ok   bool
	}{
		{0x07ffe000, true},
		{0x07fff000, false}, // overlaps the GIC
		{0x09000000, false}, // UART
		{0x0a000000, false}, // VirtIO
		{0x10000000, true},  // large Roomette image
		{0x3fffe000, true},
		{0x3ffff000, false}, // overlaps privileged RAM
		{0x40000000, false},
	} {
		b := sampleELF()
		binary.LittleEndian.PutUint64(b[24:], tc.addr)
		binary.LittleEndian.PutUint64(b[64+16:], tc.addr)
		var img Image
		if got := img.Parse(b); got != tc.ok {
			t.Errorf("load at %#x: Parse returned %t", tc.addr, got)
		}
	}
}

func FuzzELF(f *testing.F) {
	f.Add(sampleELF())
	f.Fuzz(func(t *testing.T, file []byte) {
		var img Image
		if img.Parse(file) {
			if prot, _ := img.Lookup(img.Entry); prot&Exec == 0 || prot&Write != 0 {
				t.Fatal("entry permissions")
			}
		}
	})
}

func TestELFMachine(t *testing.T) {
	var img Image
	b := sampleELF()
	if img.ParseMachine(b, MachineAMD64) {
		t.Fatal("ARM64 program accepted on AMD64")
	}
	binary.LittleEndian.PutUint16(b[18:], MachineAMD64)
	binary.LittleEndian.PutUint64(b[24:], 0x10001)
	if !img.ParseMachine(b, MachineAMD64) || img.ParseMachine(b, MachineARM64) {
		t.Fatal("AMD64 entry alignment or machine check")
	}
	binary.LittleEndian.PutUint64(b[24:], 0x10004)
	if img.ParseMachine(b, MachineAMD64) {
		t.Fatal("AMD64 entry in BSS")
	}
	binary.LittleEndian.PutUint16(b[18:], 3)
	binary.LittleEndian.PutUint64(b[24:], 0x10000)
	if img.ParseMachine(b, 3) {
		t.Fatal("accepted 32-bit machine")
	}
}
