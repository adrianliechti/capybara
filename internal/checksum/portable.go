//go:build !goexperiment.simd || !go1.27 || (!arm64 && !amd64)

package checksum

const wide, carryless = false, false

func Configure(bool, bool)                              {}
func (*CRC32) fold(seed uint32, b, delta []byte) uint32 { return seed }

func fletcherVectors([]byte) (uint64, uint64) { return 0, 0 }
func uniformBlocks([]byte, bool) int          { return 0 }
func NetworkSum([]byte) (uint32, int)         { return 0, 0 }
func onesVectors([]byte) uint64               { return 0 }
func bitProduct(uint32, uint32) uint64        { return 0 }
