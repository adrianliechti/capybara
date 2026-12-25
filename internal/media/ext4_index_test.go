package media

import "testing"

// Independent debugfs dx_hash results for seed
// 11223344-5566-7788-99aa-bbccddeeff00.
func TestExt4DirHash(t *testing.T) {
	x := ext4{hashSeed: [4]uint32{0x44332211, 0x88776655, 0xccbbaa99, 0x00ffeedd}}
	for i, want := range []uint32{0x72008130, 0xbc7a1c9c, 0xcf3887d4, 0xcd2f572e, 0x121208de, 0x634b420e} {
		x.unsigned = i >= 3
		if hash := x.dirHash(byte(i%3), []byte("zürich")); hash != want {
			t.Fatalf("hash version %d: %x, want %x", i, hash, want)
		}
	}
	for i, want := range []uint32{0x76a4aaf2, 0xc49010e0, 0xee52b062} {
		if hash := x.dirHash(byte(i), []byte("more-than-thirty-two-characters-of-input")); hash != want {
			t.Fatalf("hash version %d: %x, want %x", i, hash, want)
		}
	}
}
