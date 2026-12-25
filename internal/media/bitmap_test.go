package media

import (
	"math/rand/v2"
	"testing"

	"github.com/adrianliechti/capybara/internal/fs"
)

func TestBitmapScan(t *testing.T) {
	v, d := testCache()
	random := rand.New(rand.NewPCG(137, 409))
	for _, fill := range []int{0xff, 0, -1} {
		raw := d.data[2*sector:][:v.bytes]
		for i := range raw {
			if fill < 0 {
				raw[i] = byte(random.Uint32())
			} else {
				raw[i] = byte(fill)
			}
		}
		for _, base := range []int{0, 7, pageSize - 1, pageSize - 34, pageSize + 19, len(raw) - 2*pageSize - 19} {
			b := raw[base:]
			if fill == 255 {
				b[pageSize+11] = 0xef
			}
			v.invalidate()
			for _, n := range []int{0, 1, 7, 8, 9, 59, 64, 65, 511, 512, 513, pageSize*8 - 1, pageSize * 8, pageSize*8 + 96, 2*pageSize*8 + 13} {
				free := 0
				for i := range n {
					if b[i/8]&(1<<uint(i%8)) == 0 {
						free++
					}
				}
				if got := v.freeBits(uint64(base), uint64(n)); int(got) != free || v.err != fs.OK {
					t.Fatal("free count", fill, base, n, got, free, v.err)
				}
				for _, start := range []int{0, 1, 7, 8, 12, n / 2, max(0, n-1), n} {
					first := min(n, start)
					for first < n && b[first/8]&(1<<uint(first%8)) != 0 {
						first++
					}
					if got := v.firstFree(uint64(base), uint64(start), uint64(n)); int(got) != first || v.err != fs.OK {
						t.Fatal("first free", fill, base, start, n, got, first, v.err)
					}
				}
			}
			if fill == 255 {
				b[pageSize+11] = 0xff
			}
		}
	}
	if v.firstFree(v.bytes-1, 1, 9) != 9 || v.err != fs.Corrupt {
		t.Fatal("accepted truncated bitmap")
	}
	v.err = fs.OK
	if v.freeBits(^uint64(0), 64) != 0 || v.err != fs.Corrupt {
		t.Fatal("accepted wrapped bitmap")
	}
}

// A corrupt free bit anywhere inside an allocated extent must be
// detected. A free bit just outside it must not prevent a write.
func TestFirstClearRange(t *testing.T) {
	var data [pageSize]byte
	for i := range data {
		data[i] = 255
	}
	for offset := range 8 {
		start := uint64(8 + offset)
		for _, span := range []uint64{0, 1, 3, 7, 8, 9, 15, 55, 63, 64, 65, 505, 511, 512, 513, 521, 1031, 4097} {
			end := start + span
			for i := start - 1; i <= end; i++ {
				data[i/8] ^= 1 << (i % 8)
				got := firstClear(data[:(end+7)/8:(end+7)/8], start, end)
				want := end
				if i >= start && i < end {
					want = i
				}
				if got != want {
					t.Fatalf("range [%d, %d), free %d, got %d, want %d", start, end, i, got, want)
				}
				data[i/8] ^= 1 << (i % 8)
			}
		}
	}
}
