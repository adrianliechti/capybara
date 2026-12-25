package media

import (
	"github.com/adrianliechti/capybara/internal/checksum"
	"github.com/adrianliechti/capybara/internal/fs"
)

// Bitmap numbers are little-endian within a byte on all three media.
func (v *Volume) bit(base, i uint64) bool {
	var b [1]byte
	return v.read(base+i/8, b[:]) && b[0]&(1<<(i%8)) != 0
}

func (v *Volume) setBit(base, i uint64, used bool) {
	at := base + i/8
	var b [1]byte
	if !v.read(at, b[:]) {
		return
	}
	mask := byte(1 << (i % 8))
	if (b[0]&mask != 0) == used {
		v.fail(fs.Corrupt)
		return
	}
	b[0] ^= mask
	phase := byte(allocation)
	if !used {
		phase = release
	}
	v.stage(at, b[:], phase)
}

// firstClear returns the first zero bit in [start, limit), or limit.
// The caller supplies a range within this page. Ignore padding and
// bits of a neighbouring extent even in a partially occupied byte.
func firstClear(data []byte, start, limit uint64) uint64 {
	for start < limit && start%8 != 0 {
		if data[start/8]&(1<<(start%8)) == 0 {
			return start
		}
		start++
	}
	if start >= limit {
		return limit
	}
	start += 8 * uint64(checksum.FullBytes(data[start/8:(limit+7)/8]))
	if start >= limit {
		return limit
	}
	x := data[start/8]
	for x&1 != 0 {
		start++
		x >>= 1
	}
	return min(start, limit)
}

func (v *Volume) firstFree(base, start, limit uint64) uint64 {
	if start >= limit || !v.valid(base, int((limit-1)/8+1)) {
		return limit
	}
	for start < limit {
		at := base + start/8
		p := v.get(at)
		if p == nil {
			break
		}
		data := p.data[at%pageSize:]
		first := start &^ 7
		stop := min(limit-first, uint64(len(data))*8)
		bit := firstClear(data, start-first, stop)
		if bit < stop {
			return first + bit
		}
		start = first + stop
	}
	return limit
}

func (v *Volume) freeBits(base, n uint64) uint64 {
	if n == 0 || !v.valid(base, int((n-1)/8+1)) {
		return 0
	}
	var free uint64
	for n > 0 {
		p := v.get(base)
		if p == nil {
			break
		}
		data := p.data[base%pageSize:]
		size := min(n/8, uint64(len(data)))
		free += checksum.UnusedBits(data[:size])
		base += size
		n -= size * 8
		if n != 0 && n < 8 && size < uint64(len(data)) {
			for i := range n {
				free += uint64(^data[size] >> i & 1)
			}
			break
		}
	}
	return free
}
