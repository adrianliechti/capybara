package runtime

import "unsafe"

// These primitives are also used before the ARM MMU is on. Use word
// transfers only on naturally aligned addresses. A block transfer in
// either direction between unrelated buffers can use the forward path.
//
//go:nosplit
func memmove(dst, src unsafe.Pointer, n uintptr) {
	if dst == src || n == 0 {
		return
	}
	if uintptr(dst)-uintptr(src) < n {
		// Only an overlap with the destination above the source
		// requires copying backwards.
		if (uintptr(dst)|uintptr(src))&7 == 0 {
			for n&7 != 0 {
				n--
				*(*byte)(unsafe.Add(dst, n)) = *(*byte)(unsafe.Add(src, n))
			}
			for n >= 8 {
				n -= 8
				*(*uint64)(unsafe.Add(dst, n)) = *(*uint64)(unsafe.Add(src, n))
			}
		}
		for n != 0 {
			n--
			*(*byte)(unsafe.Add(dst, n)) = *(*byte)(unsafe.Add(src, n))
		}
		return
	}
	i := uintptr(0)
	// A 16-byte assignment compiles to a vector load and store on
	// both targets. Larger assignments can call memmove itself.
	if (uintptr(dst)|uintptr(src))&15 == 0 {
		for n-i >= 64 {
			s := (*[4][16]byte)(unsafe.Add(src, i))
			d := (*[4][16]byte)(unsafe.Add(dst, i))
			d[0] = s[0]
			d[1] = s[1]
			d[2] = s[2]
			d[3] = s[3]
			i += 64
		}
	}
	if (uintptr(dst)|uintptr(src))&7 == 0 {
		for n-i >= 32 {
			s := (*[4]uint64)(unsafe.Add(src, i))
			d := (*[4]uint64)(unsafe.Add(dst, i))
			d[0], d[1], d[2], d[3] = s[0], s[1], s[2], s[3]
			i += 32
		}
		for n-i >= 8 {
			*(*uint64)(unsafe.Add(dst, i)) = *(*uint64)(unsafe.Add(src, i))
			i += 8
		}
	}
	for ; i < n; i++ {
		*(*byte)(unsafe.Add(dst, i)) = *(*byte)(unsafe.Add(src, i))
	}
}

//go:nosplit
func memclrNoHeapPointers(dst unsafe.Pointer, n uintptr) {
	i := uintptr(0)
	if uintptr(dst)&15 == 0 {
		for n-i >= 64 {
			d := (*[4][16]byte)(unsafe.Add(dst, i))
			d[0] = [16]byte{}
			d[1] = [16]byte{}
			d[2] = [16]byte{}
			d[3] = [16]byte{}
			i += 64
		}
	}
	if uintptr(dst)&7 == 0 {
		for n-i >= 8 {
			*(*uint64)(unsafe.Add(dst, i)) = 0
			i += 8
		}
	}
	for ; i < n; i++ {
		*(*byte)(unsafe.Add(dst, i)) = 0
	}
}

//go:nosplit
func memequal(a, b unsafe.Pointer, n uintptr) bool {
	i := uintptr(0)
	if (uintptr(a)|uintptr(b))&7 == 0 {
		for n-i >= 8 {
			if *(*uint64)(unsafe.Add(a, i)) != *(*uint64)(unsafe.Add(b, i)) {
				return false
			}
			i += 8
		}
	}
	for ; i < n; i++ {
		if *(*byte)(unsafe.Add(a, i)) != *(*byte)(unsafe.Add(b, i)) {
			return false
		}
	}
	return true
}
