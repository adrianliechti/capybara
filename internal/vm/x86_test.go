package vm

import (
	"encoding/hex"
	"testing"
)

func TestX86MMIO(t *testing.T) {
	const old = 0x8877665544332211
	for _, tt := range []struct {
		code             string
		mode, reg, width int
		write            bool
		want             uint64 // register after loading 0xfee1d0dd, or bytes stored
	}{
		{"8a260060", 16, 0, 1, false, 0x887766554433dd11}, // AH
		{"88260160", 16, 0, 1, true, 0x22},
		{"a10060", 16, 0, 2, false, 0x887766554433d0dd},
		{"67a100600000", 16, 0, 2, false, 0x887766554433d0dd},
		{"66a30060", 16, 0, 4, true, 0x44332211},
		{"668b4304", 32, 0, 2, false, 0x887766554433d0dd},
		{"890500600000", 32, 0, 4, true, 0x44332211},
		{"6789063412", 32, 0, 4, true, 0x44332211},
		{"8b00", 64, 0, 4, false, 0xfee1d0dd},
		{"408a20", 64, 4, 1, false, 0x88776655443322dd}, // SPL, not AH
		{"448b94c800010000", 64, 10, 4, false, 0xfee1d0dd},
		{"4c89442408", 64, 8, 8, true, old},
		{"498b0424", 64, 0, 8, false, 0xfee1d0dd},
		{"488b0d78563412", 64, 1, 8, false, 0xfee1d0dd},
		{"0fb64801", 64, 1, 1, false, 0xdd},
		{"0fbf3c2520100000", 64, 7, 2, false, 0xffffd0dd},
		{"4c0fbe08", 64, 9, 1, false, 0xffffffffffffffdd},
		{"486318", 64, 3, 4, false, 0xfffffffffee1d0dd},
		{"c60012", 64, 0, 1, true, 0x12},
		{"48c78004000000f0ffffff", 64, 0, 8, true, 0xfffffffffffffff0},
		{"6548a10060000000000000", 64, 0, 8, false, 0xfee1d0dd},
	} {
		t.Run(tt.code, func(t *testing.T) {
			code, err := hex.DecodeString(tt.code)
			if err != nil {
				t.Fatal(err)
			}
			for i := range code {
				if _, ok := DecodeX86Move(code[:i], tt.mode); ok {
					t.Fatalf("accepted truncated instruction of %d bytes", i)
				}
			}
			m, ok := DecodeX86Move(append(code, 0x90), tt.mode)
			if !ok || int(m.Length) != len(code) || int(m.Register) != tt.reg || int(m.Width) != tt.width || m.Write != tt.write {
				t.Fatalf("decoded %+v, ok=%v", m, ok)
			}
			got := m.Load(old, 0xfee1d0dd)
			if tt.write {
				got = m.Store(old)
			}
			if got != tt.want {
				t.Fatalf("got %#x, want %#x", got, tt.want)
			}
		})
	}
}

func TestX86RejectOtherInstructions(t *testing.T) {
	// Register only, LOCK, MOVS, INC, invalid C7 /1 and oversized prefixes.
	for _, code := range []string{"89c0", "f08900", "f3a4", "ff00", "c70800000000", "66666666666666666666666666668b00"} {
		bytes, err := hex.DecodeString(code)
		if err != nil {
			t.Fatal(err)
		}
		if m, ok := DecodeX86Move(bytes, 64); ok {
			t.Errorf("%s decoded as %+v", code, m)
		}
	}
}
