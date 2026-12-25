package checksum

import (
	"encoding/binary"
	"math/rand/v2"
	"testing"
)

func TestFletcher(t *testing.T) {
	var data [16384 + 16]byte
	r := rand.New(rand.NewPCG(10543, 359))
	for _, fill := range []int{0, 255, -1} {
		for i := range data {
			data[i] = byte(fill)
			if fill < 0 {
				data[i] = byte(r.Uint32())
			}
		}
		for offset := range 16 {
			var sum, weighted uint64
			for n := 0; n <= 16384; n += 4 {
				if n > 0 {
					sum += uint64(binary.LittleEndian.Uint32(data[offset+n-4:]))
					weighted += sum
				}
				// Cover short inputs, every tail and all three APFS block sizes.
				if n > 256 && n%4096 < 4096-32 && n%4096 != 0 {
					continue
				}
				a, b := Fletcher(data[offset : offset+n : offset+n])
				if a != sum || b != weighted {
					t.Fatalf("fill %d, offset %d, bytes %d, got %d/%d, want %d/%d", fill, offset, n, a, b, sum, weighted)
				}
			}
		}
	}
}
