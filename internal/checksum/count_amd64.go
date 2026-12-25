//go:build goexperiment.simd && go1.27

package checksum

import "simd/archsimd"

const nativeVectors = false // Check AVX and OS support at startup.

var nibbleBits = [16]byte{0, 1, 1, 2, 1, 2, 2, 3, 1, 2, 2, 3, 2, 3, 3, 4}
var nibbleMask = [2]uint64{0x0f0f0f0f0f0f0f0f, 0x0f0f0f0f0f0f0f0f}

// Count the two nibbles of each byte with a table shuffle, then
// sum eight byte counts against zero. Both operations need only AVX.
func onesVectors(b []byte) uint64 {
	table := archsimd.LoadUint8x16Array(&nibbleBits)
	mask := archsimd.LoadUint64x2Array(&nibbleMask).ReshapeToUint8s()
	var sum archsimd.Uint64x2
	var zero archsimd.Uint8x16
	for len(b) >= 16 {
		x := archsimd.LoadUint8x16(b)
		lo := table.PermuteOrZero(x.And(mask).BitsToInt8())
		hi := x.ReshapeToUint16s().ShiftAllRight(4).ReshapeToUint8s()
		ones := lo.Add(table.PermuteOrZero(hi.And(mask).BitsToInt8()))
		sum = sum.Add(ones.SumOf8AbsDiff(zero))
		b = b[16:]
	}
	return sum.GetElem(0) + sum.GetElem(1)
}
