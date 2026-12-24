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

func TestELFPartialFirstPage(t *testing.T) {
	// lld places the headers in a read-only load and can start text at
	// matching nonzero offsets within a file page and a virtual page.
	b := sampleELF()
	le := binary.LittleEndian
	le.PutUint16(b[56:], 2)
	text := b[64+56:]
	copy(text[:56], b[64:64+56])
	le.PutUint32(b[68:], 4)
	le.PutUint64(b[72:], 0)
	le.PutUint64(b[96:], 64+112)
	le.PutUint64(b[104:], 64+112)
	le.PutUint64(text[8:], Page-4)
	le.PutUint64(text[16:], 0x11ffc)
	le.PutUint64(text[32:], 8)
	le.PutUint64(b[24:], 0x12000)
	var img Image
	if !img.Parse(b) || img.PHDR != 0x10040 || img.PHNum != 2 {
		t.Fatal("missing program headers")
	}
	if prot, data := img.Lookup(0x12000); prot != Read|Exec || string(data) != "abcd" {
		t.Fatalf("text after first page = %d %q", prot, data)
	}
	le.PutUint64(b[24:], 0x11000)
	if img.Parse(b) {
		t.Fatal("entry in padding before text")
	}
	le.PutUint64(b[24:], 0x12000)
	le.PutUint64(text[8:], Page-8)
	if img.Parse(b) {
		t.Fatal("incongruent file and virtual offsets")
	}
	le.PutUint64(text[8:], Page-4)
	le.PutUint64(b[104:], Page+1)
	if img.Parse(b) {
		t.Fatal("two loads share a page")
	}
}

func TestProtectImage(t *testing.T) {
	var img Image
	var s Space
	if !img.Parse(sampleELF()) || !s.ProtectImage(&img, 0x10000, Page, Read) {
		t.Fatal("protect first page")
	}
	if prot, data := s.LookupImage(&img, 0x10000); prot != Read || string(data) != "abcd" {
		t.Fatal("lost permissions or image data")
	}
	if prot, _ := s.LookupImage(&img, 0x11000); prot != Read|Exec {
		t.Fatal("changed neighboring page")
	}
	if s.Gap(0, Page) != Base || !s.Set(Base, Page, Read, false) || s.Gap(0, Page) != Base+Page {
		t.Fatal("image changes affected anonymous placement")
	}
	for _, bad := range [][3]uint64{
		{0x10000, Page, Write}, {0x10000, Page, Read | Write | Exec},
		{0x10000, 0, Read}, {0x10001, Page, Read}, {0x10000, 1, Read},
		{0x11000, 2 * Page, Read}, {0x11000, ^uint64(Page - 1), Read},
		{0x08000000, Page, Read}, {0x40000000, Page, Read}, {Base, Page, Read},
	} {
		if s.ProtectImage(&img, bad[0], bad[1], bad[2]) {
			t.Errorf("accepted %#x", bad)
		}
	}
	if !s.ProtectImage(&img, 0x10000, 2*Page, 0) {
		t.Fatal("PROT_NONE")
	}
	if prot, _ := s.LookupImage(&img, 0x11000); prot != 0 {
		t.Fatal("inaccessible BSS still readable")
	}
	if !s.ProtectImage(&img, 0x10000, 2*Page, Read|Exec) || s.count != 1 || s.Protection(Base) != Read {
		t.Fatal("restoring original protections")
	}
}

func FuzzELF(f *testing.F) {
	f.Add(sampleELF())
	f.Add(samplePIE())
	f.Add(sampleDynamic())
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

func samplePIE() []byte {
	le := binary.LittleEndian
	const dynamic = 256

	b := sampleELF()
	le.PutUint16(b[16:], 3)
	le.PutUint16(b[56:], 2)
	le.PutUint64(b[24:], Page)
	load := b[64:]
	le.PutUint64(load[8:], 0)
	le.PutUint64(load[16:], 0)
	le.PutUint64(load[32:], Page+4)
	le.PutUint64(load[48:], 65536)
	d := b[64+56:]
	le.PutUint32(d, 2)
	le.PutUint64(d[8:], dynamic)
	le.PutUint64(d[16:], dynamic)
	le.PutUint64(d[32:], 32)
	le.PutUint64(d[40:], 32)
	le.PutUint64(b[dynamic:], 0x6ffffffb)
	le.PutUint64(b[dynamic+8:], 0x8000001)
	return b
}

func TestStaticPIE(t *testing.T) {
	le := binary.LittleEndian
	const dynamic = 256
	var img Image
	if !img.Parse(samplePIE()) || img.Entry != pieBase+Page || img.PHDR != pieBase+64 || img.PHNum != 2 {
		t.Fatal("static PIE entry or program headers", img.Entry, img.PHDR, img.PHNum)
	}
	if prot, data := img.Lookup(img.Entry); prot != Read|Exec || string(data) != "abcd" {
		t.Fatal("static PIE text")
	}
	if prot, _ := img.Lookup(Page); prot != 0 {
		t.Fatal("unrelocated address mapped")
	}
	for name, corrupt := range map[string]func([]byte){
		"interpreter":   func(b []byte) { le.PutUint32(b[120:], 3) },
		"shared object": func(b []byte) { le.PutUint64(b[dynamic+8:], 1) },
		"dependency": func(b []byte) {
			le.PutUint64(b[dynamic+16:], 1)
			le.PutUint64(b[120+32:], 48)
			le.PutUint64(b[120+40:], 48)
		},
		"missing terminator": func(b []byte) { le.PutUint64(b[dynamic+16:], 5) },
		"unmapped table":     func(b []byte) { le.PutUint64(b[120+16:], 5000) },
		"wrong table offset": func(b []byte) { le.PutUint64(b[120+16:], dynamic+16) },
		"truncated table":    func(b []byte) { le.PutUint64(b[120+32:], 31) },
		"invalid alignment":  func(b []byte) { le.PutUint64(b[64+48:], 65535) },
		"unaligned bias": func(b []byte) {
			le.PutUint64(b[64+48:], 2*pieBase)
			le.PutUint64(b[64+16:], pieBase)
			le.PutUint64(b[24:], pieBase+Page)
			le.PutUint64(b[120+16:], pieBase+dynamic)
		},
		"wrapped entry":   func(b []byte) { le.PutUint64(b[24:], ^uint64(0)) },
		"wrapped segment": func(b []byte) { le.PutUint64(b[64+16:], ^uint64(0)-Page+1) },
		"dynamic ET_EXEC": func(b []byte) {
			le.PutUint16(b[16:], 2)
			le.PutUint64(b[24:], pieBase+Page)
			le.PutUint64(b[64+16:], pieBase)
		},
	} {
		b := samplePIE()
		corrupt(b)
		if img.Parse(b) {
			t.Errorf("accepted %s", name)
		}
	}
}

func sampleDynamic() []byte {
	b := samplePIE()
	le := binary.LittleEndian
	le.PutUint16(b[56:], 3)
	p := b[176:]
	le.PutUint32(p, 3) // PT_INTERP
	le.PutUint64(p[8:], 352)
	le.PutUint64(p[32:], uint64(copy(b[352:], "/lib/ld.so\x00")))
	le.PutUint64(b[256:], 1) // DT_NEEDED instead of DF_1_PIE
	return b
}

func TestDynamicELF(t *testing.T) {
	le := binary.LittleEndian
	loader := samplePIE()
	le.PutUint64(loader[256:], 0) // The loader needn't be marked PIE.
	copy(loader[Page:], "ldso")
	for _, base := range []uint64{0x10000, pieBase} {
		b := sampleDynamic()
		if base != pieBase {
			le.PutUint16(b[16:], 2) // ET_EXEC
			le.PutUint64(b[24:], base+Page)
			le.PutUint64(b[64+16:], base)
			le.PutUint64(b[120+16:], base+256)
		}
		var img Image
		if r := img.CheckMachine(b, MachineARM64); r != ImageOK {
			t.Fatal(r)
		}
		if string(img.Interpreter) != "/lib/ld.so" || img.Base != 0 {
			t.Fatal("bad interpreter request")
		}
		if r := img.AddInterpreter(loader); r != ImageOK {
			t.Fatal(r)
		}
		if img.Entry != base+Page || img.PHDR != base+64 || img.PHNum != 3 || img.Base != interpBase || img.Start != interpBase+Page {
			t.Fatalf("wrong startup addresses: entry %#x, headers %#x (%d), base %#x, pc %#x", img.Entry, img.PHDR, img.PHNum, img.Base, img.Start)
		}
		for addr, want := range map[uint64]string{img.Entry: "abcd", img.Start: "ldso"} {
			if prot, data := img.Lookup(addr); prot != Read|Exec || string(data) != want {
				t.Errorf("at %#x: prot %d, data %q", addr, prot, data)
			}
		}
		if img.AddInterpreter(loader) == ImageOK {
			t.Fatal("accepted a second interpreter")
		}
		if !img.Parse(sampleELF()) || img.Start != img.Entry || img.Base != 0 || img.Interpreter != nil || img.AddInterpreter(loader) == ImageOK {
			t.Fatal("interpreter survived a static exec")
		}
	}
}

func TestBadDynamicELF(t *testing.T) {
	le := binary.LittleEndian
	for name, corrupt := range map[string]func([]byte){
		"relative":       func(b []byte) { b[352] = '.' },
		"interior NUL":   func(b []byte) { b[356] = 0 },
		"no terminator":  func(b []byte) { b[362] = 'x' },
		"short":          func(b []byte) { le.PutUint64(b[176+32:], 2) },
		"bad path range": func(b []byte) { le.PutUint64(b[176+8:], ^uint64(0)) },
		"oversize":       func(b []byte) { le.PutUint64(b[176+32:], 4097) },
		"duplicate": func(b []byte) {
			le.PutUint16(b[56:], 4)
			copy(b[232:288], b[176:232])
		},
		"no dynamic table":      func(b []byte) { le.PutUint32(b[120:], 0) },
		"unterminated":          func(b []byte) { le.PutUint64(b[272:], 5) },
		"interpreter collision": func(b []byte) { le.PutUint64(b[64+40:], interpBase-pieBase+1) },
	} {
		b := sampleDynamic()
		corrupt(b)
		var img Image
		if img.Parse(b) || img.AddInterpreter(samplePIE()) == ImageOK {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestBadInterpreter(t *testing.T) {
	le := binary.LittleEndian
	var img Image
	if !img.Parse(sampleDynamic()) {
		t.Fatal("invalid fixture")
	}
	for name, corrupt := range map[string]func([]byte){
		"ET_EXEC":                func(b []byte) { le.PutUint16(b[16:], 2) },
		"recursive":              func(b []byte) { copy(b, sampleDynamic()) },
		"different architecture": func(b []byte) { le.PutUint16(b[18:], MachineAMD64) },
		"dependency":             func(b []byte) { le.PutUint64(b[256:], 1) },
		"unmapped table":         func(b []byte) { le.PutUint64(b[120+16:], 8192) },
		"entry in BSS":           func(b []byte) { le.PutUint64(b[24:], Page+4) },
		"writable code":          func(b []byte) { b[68] = 7 },
		"kernel overlap":         func(b []byte) { le.PutUint64(b[64+40:], imageEnd-interpBase+1) },
	} {
		b := samplePIE()
		corrupt(b)
		if img.AddInterpreter(b) == ImageOK {
			t.Fatalf("accepted %s", name)
		}
		if prot, _ := img.Lookup(interpBase); prot != 0 || img.Base != 0 || img.Start != img.Entry || img.count != 1 {
			t.Fatalf("partial interpreter mapping after %s", name)
		}
	}
	if r := img.AddInterpreter(samplePIE()); r != ImageOK {
		t.Fatal(r)
	}
}
