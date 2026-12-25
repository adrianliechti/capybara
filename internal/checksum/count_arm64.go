//go:build goexperiment.simd && go1.27

package checksum

import "simd/archsimd"

const nativeVectors = true // ASIMD is part of Go's arm64 baseline.

// Count up to 31 vectors per batch. Each byte lane contains at most
// 31*8 set bits before the adjacent counts are combined in 16 bits.
func onesVectors(b []byte) uint64 {
	mask := archsimd.BroadcastUint16x8(255)
	var count uint64
	for len(b) > 0 {
		n := min(len(b), 31*16)
		var sum archsimd.Uint8x16
		for i := 0; i < n; i += 16 {
			sum = sum.Add(archsimd.LoadUint8x16(b[i:]).OnesCount())
		}
		pairs := sum.ReshapeToUint16s()
		count += uint64(pairs.And(mask).Add(pairs.ShiftAllRight(8)).ReduceSum())
		b = b[n:]
	}
	return count
}
