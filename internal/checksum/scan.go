package checksum

// Zero checks reserved bytes and unused sectors. Never round a read up
// past the supplied range, even if a neighbouring field is in the cache.
func Zero(b []byte) bool {
	if wide && len(b) >= 64 {
		n := len(b) &^ 63
		if uniformBlocks(b[:n], false) != n {
			return false
		}
		b = b[n:]
	}
	for len(b) >= 8 {
		if u32(b)|u32(b[4:]) != 0 {
			return false
		}
		b = b[8:]
	}
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

// FullBytes counts the leading bytes that consist entirely of set bits.
func FullBytes(b []byte) int {
	n := 0
	if wide && len(b) >= 64 && b[0] == 0xff {
		n = uniformBlocks(b, true)
	}
	for len(b)-n >= 8 && u32(b[n:])&u32(b[n+4:]) == 0xffffffff {
		n += 8
	}
	for n < len(b) && b[n] == 0xff {
		n++
	}
	return n
}

// UnusedBits counts clear bits in allocation bitmaps.
func UnusedBits(b []byte) uint64 {
	var count uint64
	if wide && len(b) >= 64 {
		n := len(b) &^ 15
		count = uint64(n)*8 - onesVectors(b[:n])
		b = b[n:]
	}
	for len(b) >= 8 {
		count += Ones64(^(uint64(u32(b)) | uint64(u32(b[4:]))<<32))
		b = b[8:]
	}
	for _, v := range b {
		count += Ones64(uint64(^v))
	}
	return count
}

// Ones64 counts set bits in one bitmap word. Each stage combines
// adjacent counts, then the multiply sums eight bytes.
func Ones64(x uint64) uint64 {
	x -= (x >> 1) & 0x5555555555555555
	x = (x & 0x3333333333333333) + (x>>2)&0x3333333333333333
	return ((x + x>>4) & 0x0f0f0f0f0f0f0f0f) * 0x0101010101010101 >> 56
}
