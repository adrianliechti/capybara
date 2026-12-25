//go:build goexperiment.simd && go1.27 && (arm64 || amd64) && !baremetal

package checksum

import "simd/archsimd"

func init() {
	// AVX alone does not guarantee carryless multiplication on every
	// virtual CPU. Use only an explicit positive capability report.
	Configure(nativeVectors || archsimd.X86.AVX(), archsimd.ARM64.PMULL() || archsimd.X86.AVX512VPCLMULQDQ())
}
