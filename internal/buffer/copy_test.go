package buffer

import (
	"bytes"
	"testing"
)

func TestCopy(t *testing.T) {
	if Copy(nil, []byte{1}) != 0 || Copy([]byte{1}, nil) != 0 {
		t.Fatal("empty slice")
	}

	// Include the 54-byte Ethernet, IP and TCP headers, a full segment
	// and copies across the end of a page. Protect the source and both
	// sides of the destination against overwrites.
	size := 4096 + 32
	src := make([]byte, size)
	for i := range src {
		src[i] = byte(i*19 + i/251)
	}
	original := bytes.Clone(src)
	got, want := make([]byte, size), make([]byte, size)
	for _, n := range []int{0, 1, 7, 15, 16, 17, 31, 32, 33, 54, 63, 64, 65, 79, 80, 81, 127, 128, 129, 143, 144, 145, 1460, 1514, 4095, 4096} {
		for i := range 16 {
			for j := range 16 {
				for _, longer := range [][2]int{{0, 0}, {7, 0}, {0, 7}} {
					clear(got)
					clear(want)
					d, s := j+n+longer[0], i+n+longer[1]
					copied := Copy(got[j:d], src[i:s])
					copy(want[j:d], original[i:s])
					if copied != n || !bytes.Equal(got, want) || !bytes.Equal(src, original) {
						t.Fatalf("source %d:%d destination %d:%d copied %d want %d", i, s, j, d, copied, n)
					}
				}
			}
		}
	}
}
