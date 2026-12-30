// Package buffer copies disjoint buffers in ordinary, mapped memory.
package buffer

// Copy returns the number of bytes copied, like the built-in copy.
// The buffers must not overlap. Use only with address translation on and
// never on device registers. The boot-time memmove must use a byte loop
// when either address is unaligned. Packet headers and ring positions
// frequently make the addresses differ in alignment.
func Copy(dst, src []byte) int {
	n := min(len(dst), len(src))
	if n < 16 {
		return copy(dst, src)
	}
	// Keep both slices nonempty as we advance so the compiler
	// can use constant offsets with no per-vector bounds tests.
	d, s := dst, src
	for len(d) > 64 && len(s) > 64 {
		*(*[16]byte)(d[0:]) = *(*[16]byte)(s[0:])
		*(*[16]byte)(d[16:]) = *(*[16]byte)(s[16:])
		*(*[16]byte)(d[32:]) = *(*[16]byte)(s[32:])
		*(*[16]byte)(d[48:]) = *(*[16]byte)(s[48:])
		d, s = d[64:], s[64:]
	}
	for len(d) > 16 && len(s) > 16 {
		*(*[16]byte)(d) = *(*[16]byte)(s)
		d, s = d[16:], s[16:]
	}
	// The final vector may overlap the preceding store. It always
	// reads and writes within the first n bytes of disjoint slices.
	*(*[16]byte)(dst[n-16:]) = *(*[16]byte)(src[n-16:])
	return n
}
