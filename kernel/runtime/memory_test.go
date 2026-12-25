package runtime

import (
	"bytes"
	"testing"
	"unsafe"
)

// Compare the exact routines linked into the kernel with the host runtime.
// Include misaligned addresses, overlaps in both directions and guard bytes.
func TestMemory(t *testing.T) {
	seed := make([]byte, 2*65536+128)
	for i := range seed {
		seed[i] = byte(1 + (i*179+i/251)%255)
	}
	got, want := make([]byte, len(seed)), make([]byte, len(seed))
	for _, n := range []int{0, 1, 2, 3, 4, 7, 8, 9, 15, 16, 17, 23, 24, 25, 31, 32, 33, 39, 40, 47, 63, 64, 65, 127, 256, 510, 511, 512, 513, 4095, 4096, 4097, 65536} {
		end := 2*n + 96
		for src := 8; src < 24; src++ {
			a := unsafe.Pointer(&got[src])
			b := unsafe.Pointer(&want[src])
			size := uintptr(n)
			copy(got[:end], seed)
			copy(want[:end], seed)
			if !memequal(a, b, size) {
				t.Fatalf("equal buffers differ at %d/%d", src, n)
			}
			got[src+n] ^= 1
			if !memequal(a, b, size) {
				t.Fatal("read past end")
			}
			got[src+n] ^= 1
			if n > 0 {
				for _, i := range []int{0, n / 2, n - 1} {
					got[src+i] ^= 1
					if memequal(a, b, size) {
						t.Fatalf("missed byte %d at %d/%d", i, src, n)
					}
					got[src+i] ^= 1
				}
			}
			memclrNoHeapPointers(a, size)
			clear(want[src : src+n])
			if !bytes.Equal(got[:end], want[:end]) {
				t.Fatalf("clear at %d length %d", src, n)
			}
			for _, dst := range []int{0, 1, 2, 7, 8, 9, 15, 16, 17, 23, 24, 25, 31, 32, 33, 40, 64, n + 32, n + 35} {
				for _, back := range []bool{false, true} {
					from, to := src, dst
					if back {
						from, to = to, from
					}
					copy(got[:end], seed)
					copy(want[:end], seed)
					copy(want[to:to+n], want[from:from+n])
					memmove(unsafe.Pointer(&got[to]), unsafe.Pointer(&got[from]), size)
					if !bytes.Equal(got[:end], want[:end]) {
						t.Fatalf("move %d to %d length %d", from, to, n)
					}
				}
			}
		}
	}
}
