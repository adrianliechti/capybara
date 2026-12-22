package block

import "testing"

func TestTransferBounds(t *testing.T) {
	max := ^uint64(0)
	if !Valid(1, 0, 512) || !Valid(129, 1, MaxTransfer) || !Valid(max, max-1, 512) {
		t.Fatal("valid transfer rejected")
	}
	for _, test := range []struct {
		capacity, lba uint64
		size          int
	}{
		{0, 0, 512}, {1, 0, 0}, {1, 1, 512}, {2, 0, 513}, {1, 0, -512}, {max, max - 1, 1024}, {1000, 1, MaxTransfer + 512},
	} {
		if Valid(test.capacity, test.lba, test.size) {
			t.Fatalf("invalid transfer accepted: %+v", test)
		}
	}
}
