package checksum

import (
	"bytes"
	"math/bits"
	"math/rand/v2"
	"testing"
)

func TestScanBoundaries(t *testing.T) {
	for offset := range 16 {
		for _, size := range []int{0, 1, 7, 8, 15, 16, 31, 63, 64, 65, 127, 128, 129, 511, 512, 4096} {
			b := bytes.Repeat([]byte{0x56}, offset+size+65)
			s := b[offset : offset+size : offset+size]
			clear(s)
			if !Zero(s) {
				t.Fatal("read beyond zeros", offset, size)
			}
			for i := range s {
				s[i] = 1 << uint(i%8)
				if Zero(s) {
					t.Fatal("missed set bit", offset, size, i)
				}
				s[i] = 0
			}
			for i := range s {
				s[i] = 0xff
			}
			if n := FullBytes(s); n != size {
				t.Fatal("read beyond ones", offset, size, n)
			}
			for i := range s {
				s[i] ^= 1 << uint(i%8)
				if n := FullBytes(s); n != i {
					t.Fatal("missed free bit", offset, size, i, n)
				}
				s[i] = 0xff
			}
		}
	}
}

// Use an independent count for all alignments, tails and reduction
// boundaries. Full bytes hit the maximum lane value in every batch.
func TestUnusedBits(t *testing.T) {
	var data [65536 + 16]byte
	r := rand.New(rand.NewPCG(4324, 873))
	for _, fill := range []int{0, 255, -1} {
		for i := range data {
			data[i] = byte(fill)
			if fill < 0 {
				data[i] = byte(r.Uint32())
			}
		}
		for offset := range 16 {
			var want uint64
			for n := 0; n <= 65536; n++ {
				if n > 0 {
					want += uint64(bits.OnesCount8(^data[offset+n-1]))
				}
				if n < 1024 || n >= 4080 && n <= 4112 || n >= 65520 {
					if got := UnusedBits(data[offset : offset+n : offset+n]); got != want {
						t.Fatalf("fill %d, offset %d, length %d, got %d, want %d", fill, offset, n, got, want)
					}
				}
			}
		}
	}
}

func BenchmarkPage(b *testing.B) {
	data := make([]byte, 4096)
	b.Run("Zeros", func(b *testing.B) {
		b.SetBytes(int64(len(data)))
		for b.Loop() {
			if !Zero(data) {
				b.Fatal("zero scan")
			}
		}
	})
	for i := range data {
		data[i] = 0xff
	}
	b.Run("FullBitmap", func(b *testing.B) {
		b.SetBytes(int64(len(data)))
		for b.Loop() {
			if FullBytes(data) != len(data) {
				b.Fatal("bitmap scan")
			}
		}
	})
	b.Run("CountBits", func(b *testing.B) {
		b.SetBytes(int64(len(data)))
		for b.Loop() {
			if UnusedBits(data) != 0 {
				b.Fatal("bitmap count")
			}
		}
	})
	b.Run("Fletcher", func(b *testing.B) {
		b.SetBytes(int64(len(data) - 8))
		for b.Loop() {
			s, _ := Fletcher(data[8:])
			if s != 0xffffffff*1022 {
				b.Fatal("Fletcher")
			}
		}
	})
	b.Run("CRC32", func(b *testing.B) {
		var t CRC32
		t.Init(IEEE)
		b.SetBytes(int64(len(data)))
		for b.Loop() {
			t.Update(0, data)
		}
	})
}
