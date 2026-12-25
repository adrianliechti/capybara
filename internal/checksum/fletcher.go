package checksum

// Fletcher returns the two unreduced sums of the little-endian
// 32-bit words in an APFS object, excluding the checksum field.
func Fletcher(b []byte) (uint64, uint64) {
	var sum, weighted uint64
	// Each word contributes to all subsequent partial sums. Group
	// four at a time to shorten the dependency chain. Even the largest
	// supported object fits in both accumulators without overflow.
	if wide && len(b) >= 64 {
		n := len(b) &^ 31
		sum, weighted = fletcherVectors(b[:n])
		b = b[n:]
	}
	for len(b) >= 16 {
		a, c := uint64(u32(b)), uint64(u32(b[4:]))
		d, e := uint64(u32(b[8:])), uint64(u32(b[12:]))
		weighted += 4*sum + 4*a + 3*c + 2*d + e
		sum += a + c + d + e
		b = b[16:]
	}
	for len(b) > 0 {
		sum += uint64(u32(b))
		weighted += sum
		b = b[4:]
	}
	return sum, weighted
}
