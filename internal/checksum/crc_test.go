package checksum

import (
	"hash/crc32"
	"math/rand/v2"
	"testing"
)

// Include every offset and tail within a 64-byte group, the boundary
// between the scalar loops, and full transfers. Run the scalar code even
// when this CPU has vector instructions.
func TestCRC32(t *testing.T) {
	r := rand.New(rand.NewPCG(75, 103))
	var a, b [65536 + 128]byte
	for i := range a {
		a[i], b[i] = byte(r.Uint32()), byte(r.Uint32())
	}
	var c CRC32
	for _, poly := range []uint32{IEEE, Castagnoli, IEEE} {
		c.Init(poly)
		reference := crc32.MakeTable(poly)
		t.Logf("polynomial %08x, hardware multiply %t", poly, c.vector)
		for _, base := range []int{0, 64, 128, 192, 448, 1984, 2048, 4096, 65536} {
			for i := range 64 {
				size := base + i
				x, y := a[i:i+size:i+size], b[63-i:63-i+size:63-i+size]
				seed := r.Uint32()
				want := crc32.Update(seed, reference, x)
				diff := want ^ crc32.Update(seed, reference, y)
				for _, vector := range []bool{false, carryless} {
					c.vector = vector
					if c.Update(seed, x) != want || c.Raw(^seed, x) != ^want || c.Difference(0, x, y) != diff {
						t.Fatalf("polynomial %08x, vector %t, offset %d, length %d", poly, vector, i, size)
					}
					split := r.IntN(size + 1)
					first := c.Difference(0, x[:split], y[:split])
					if c.Difference(first, x[split:], y[split:]) != diff {
						t.Fatal("partial checksum", i, split)
					}
				}
			}
		}
	}
}

// Every stored power must agree with repeated scalar squaring, even
// for suffixes much longer than the test device. For small lengths
// also compare directly with checksumming zero bytes.
func TestCRC32Advance(t *testing.T) {
	r := rand.New(rand.NewPCG(1183, 714))
	var zeros [65536]byte
	for _, poly := range []uint32{IEEE, Castagnoli} {
		var c CRC32
		c.Init(poly)
		scalar := c
		scalar.vector = false
		factor := uint32(1 << 23)
		for i, got := range c.power {
			if got != factor {
				t.Fatalf("polynomial %08x power %d got %08x, want %08x", poly, i, got, factor)
			}
			factor = scalar.multiply(factor, factor)
		}
		ref := crc32.MakeTable(poly)
		for i := range 2048 {
			sum := r.Uint32()
			n := r.Uint64N(1 << 43)
			if i < 256 {
				n = r.Uint64N(uint64(len(zeros) + 1))
				if got, want := c.Advance(sum, n), ^crc32.Update(^sum, ref, zeros[:n]); got != want {
					t.Fatalf("polynomial %08x advance %d got %08x, want %08x", poly, n, got, want)
				}
			}
			if got, want := c.Advance(sum, n), scalar.Advance(sum, n); got != want {
				t.Fatalf("polynomial %08x advance %d got %08x, want %08x", poly, n, got, want)
			}
		}
	}
}
