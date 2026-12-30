package bootlayout

import "testing"

func TestKernelSegments(t *testing.T) {
	for _, tc := range []struct {
		start, files, memory uint64
		ok                   bool
	}{
		{EntryMin, 1024, 2048, true},
		{KernelLimit - 4096, 0, 4096, true},
		{KernelLimit - 4096, 4096, 4097, false},
		{KernelLimit, 0, 1, false},
		{EntryMin, 1024, 512, false},
		{^uint64(0) - 1, 4096, 4096, false},
	} {
		if Fits(tc.start, tc.files, tc.memory) != tc.ok {
			t.Fatalf("bad segment check: %+v", tc)
		}
	}
}
