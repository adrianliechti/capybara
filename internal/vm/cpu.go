package vm

// ARM64Features holds the ID registers that describe the instructions of
// an ARM64 CPU.
type ARM64Features struct{ ISAR0, ISAR1, PFR0, MMFR1, MMFR2 uint64 }

// Each entry is a field of 4 bits, the smallest value that has the feature,
// and its bit in AT_HWCAP, or 32 more in AT_HWCAP2.
type feature struct{ shift, value, bit uint8 }

var isar0 = [...]feature{
	{4, 1, 3}, {4, 2, 4}, // AES, PMULL
	{8, 1, 5},               // SHA1
	{12, 1, 6}, {12, 2, 21}, // SHA2, SHA512
	{16, 1, 7},                   // CRC32
	{20, 2, 8},                   // LSE atomics
	{28, 1, 12},                  // RDM
	{32, 1, 17},                  // SHA3
	{44, 1, 20},                  // dot product
	{48, 1, 23},                  // FHM
	{52, 1, 27}, {52, 2, 32 + 7}, // FlagM, FlagM2
}

var isar1 = [...]feature{
	{0, 1, 16}, {0, 2, 32 + 0}, // DC CVAP, DC CVADP
	{12, 1, 13},              // JSCVT
	{16, 1, 14},              // FCMA
	{20, 1, 15}, {20, 2, 26}, // LRCPC, LRCPC2
	{32, 1, 32 + 8},  // FRINTTS
	{36, 1, 29},      // SB
	{44, 1, 32 + 14}, // BF16
	{52, 1, 32 + 13}, // I8MM
}

var pfr0 = [...]feature{{16, 1, 9}, {20, 1, 10}, {48, 1, 24}} // FP16, its vectors, DIT
var mmfr1 = [...]feature{{44, 1, 32 + 20}}                    // AFP
var mmfr2 = [...]feature{{32, 1, 25}}                         // LSE2

// HWCAP translates the ID registers to the Linux auxiliary vector's
// AT_HWCAP and AT_HWCAP2. The machine requires FP and AdvSIMD. Only
// advertise optional instructions that EL0 can execute with the register
// state we save. In particular, no SVE, pointer authentication or CPUID.
func (f *ARM64Features) HWCAP() (uint64, uint64) {
	caps := uint64(3)
	caps |= bits(f.ISAR0, isar0[:])
	caps |= bits(f.ISAR1, isar1[:])
	caps |= bits(f.PFR0, pfr0[:])
	caps |= bits(f.MMFR1, mmfr1[:])
	caps |= bits(f.MMFR2, mmfr2[:])
	return caps & (1<<32 - 1), caps >> 32
}

func bits(register uint64, features []feature) (caps uint64) {
	for _, f := range features {
		// 15 means that the feature is not there or cannot be described.
		if value := uint8(register >> f.shift & 15); value >= f.value && value != 15 {
			caps |= 1 << f.bit
		}
	}
	return caps
}
