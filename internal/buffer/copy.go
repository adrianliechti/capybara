// Package buffer copies disjoint buffers in ordinary, mapped memory.
package buffer

// Copy returns the number of bytes copied, like the built-in copy.
// The buffers must not overlap. Use only with address translation on and
// never on device registers. The boot-time memmove must use a byte loop
// when either address is unaligned. Packet headers and ring positions
// frequently make the addresses differ in alignment.
func Copy(dst, src []byte) int {
	n := min(len(dst), len(src))
	i := 0
	for ; n-i >= 64; i += 64 {
		d, s := dst[i:i+64], src[i:i+64]
		*(*[16]byte)(d) = *(*[16]byte)(s)
		*(*[16]byte)(d[16:]) = *(*[16]byte)(s[16:])
		*(*[16]byte)(d[32:]) = *(*[16]byte)(s[32:])
		*(*[16]byte)(d[48:]) = *(*[16]byte)(s[48:])
	}
	return i + copy(dst[i:], src[i:])
}
