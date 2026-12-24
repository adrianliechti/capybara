//go:build baremetal

package runtime

import "unsafe"

// The linker emits a module record. There is no GC or reflection to read it.
type moduledata struct{ unused [1024]byte }

func mapinitnoop() {}

// Go emits references to this shared zero buffer for aggregate values.
var zeroVal [1024]byte

// The interface table for pointer receivers references this comparator.
func memequal64(p, q *uint64) bool { return *p == *q }

// An interface with a method that returns a string references this one.
func strequal(p, q *string) bool { return *p == *q }

func memequal(a, b unsafe.Pointer, n uintptr) bool {
	for i := uintptr(0); i < n; i++ {
		if *(*byte)(unsafe.Add(a, i)) != *(*byte)(unsafe.Add(b, i)) {
			return false
		}
	}
	return true
}

func memequal128(a, b *[2]uint64) bool {
	return a[0] == b[0] && a[1] == b[1]
}

func memequal8(a, b *byte) bool    { return *a == *b }
func memequal16(a, b *uint16) bool { return *a == *b }
func memequal32(a, b *uint32) bool { return *a == *b }

// The concrete values of the block, USB and network interfaces are pointers.
// The type and data fields are each one machine word.
func interequal(a, b *[2]uintptr) bool { return a[0] == b[0] && a[1] == b[1] }

// The compiler compares the interface tables before calling ifaceeq.
func ifaceeq(_ unsafe.Pointer, a, b unsafe.Pointer) bool { return a == b }
