// Package bootlayout describes the linked kernel addresses shared by the
// image builders, bootstrap assembly and kernel. A relocated ARM64 image
// adds the same physical displacement to the entire range.
package bootlayout

// KernelLimit is the first byte reserved for page tables. The Makefile
// also passes this constant to the assembler and checks runtime.end.
const KernelLimit = 0x402c0000

const EntryMin = 0x40020000

// Fits includes zero-filled data. A segment consisting only of BSS still
// needs memory, even though it contributes no bytes to the image.
func Fits(start, fileSize, memSize uint64) bool {
	return start < KernelLimit && memSize <= KernelLimit-start && fileSize <= memSize
}
