package fs

import (
	"bytes"
	"hash/crc32"
	"math/rand/v2"
	"testing"

	checksums "github.com/adrianliechti/capybara/internal/checksum"
)

func TestFileCRC(t *testing.T) {
	var c checksums.CRC32
	c.Init(checksums.IEEE)
	r := rand.New(rand.NewPCG(0x1001, 0x1234))
	data := noise(4*MaxSize+31, 317)
	for i := range 1024 {
		n := r.IntN(len(data) + 1)
		if i < 250 {
			n = i
		}
		seed := r.Uint32()
		want := crc32.Update(seed, crc32.IEEETable, data[:n])
		if c.Update(seed, data[:n]) != want || update(seed, data[:n]) != want {
			t.Fatal("checksum", i, n)
		}
		at := r.IntN(n + 1)
		stop := at + r.IntN(n+1-at)
		b := bytes.Clone(data[:n])
		for j := at; j < stop; j++ {
			b[j] = byte(r.Uint32())
		}
		mid := at + r.IntN(stop-at+1)
		diff := c.Difference(0, data[at:mid], b[at:mid])
		diff = c.Difference(diff, data[mid:stop], b[mid:stop])
		if got := want ^ c.Advance(diff, uint64(n-stop)); got != crc32.Update(seed, crc32.IEEETable, b) {
			t.Fatalf("change [%d,%d) of %d, split at %d", at, stop, n, mid)
		}
	}
	// Test length arithmetic above 4 GiB without allocating a large file.
	for suffix := uint64(1); suffix <= maxLength; suffix *= 2 {
		x := r.Uint32()
		k := r.Uint64N(suffix)
		if c.Advance(c.Advance(x, k), suffix-k) != c.Advance(x, suffix) {
			t.Fatalf("combined length %d", suffix)
		}
	}
}
