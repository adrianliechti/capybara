package vm

// HWCAP translates the virtual CPU's ID_AA64ISAR0_EL1 feature fields
// to the Linux ARM64 auxiliary vector. The machine requires FP and
// AdvSIMD. Only advertise optional instructions that EL0 can execute
// with the register state we save. In particular, no SVE or CPUID.
func HWCAP(isar0 uint64) uint64 {
	caps := uint64(3)
	switch isar0 >> 4 & 15 {
	case 2:
		caps |= 1 << 4 // PMULL
		fallthrough
	case 1:
		caps |= 1 << 3 // AES
	}
	if isar0>>8&15 == 1 {
		caps |= 1 << 5 // SHA1
	}
	switch isar0 >> 12 & 15 {
	case 2:
		caps |= 1 << 21 // SHA512
		fallthrough
	case 1:
		caps |= 1 << 6 // SHA2
	}
	if isar0>>16&15 == 1 {
		caps |= 1 << 7 // CRC32
	}
	switch isar0 >> 20 & 15 {
	case 2, 3:
		caps |= 1 << 8 // LSE atomics
	}
	if isar0>>32&15 == 1 {
		caps |= 1 << 17 // SHA3
	}
	return caps
}
