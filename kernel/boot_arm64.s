//go:build baremetal

#include "textflag.h"

// QEMU virt enters the ELF at EL1h. Use a single fixed Go stack with
// a minimal g (stack.lo, stack.hi, stackguard0, stackguard1).
GLOBL bootG<>(SB), NOPTR, $32

TEXT _start(SB),NOSPLIT|NOFRAME,$0
	MSR $15, DAIFSet
	MSR $1, SPSel
	MOVD $0x40800000, R0
	MOVD R0, RSP
	MOVD ZR, R29
	MOVD $bootG<>(SB), g
	MOVD $0x40600000, R1
	STP (R1, R0), (g)
	ADD $4096, R1
	STP (R1, R1), 16(g)

	MOVD $vectors<>(SB), R1
	MSR R1, VBAR_EL1
	MOVD $0x300000, R1
	MSR R1, CPACR_EL1
	MOVD $2, R1
	MSR R1, CNTKCTL_EL1
	ISB $15
	CALL ·main(SB)
hang:
	WFI
	B hang

// Sixteen exception slots, 128 bytes each, on a 2 KiB boundary.
TEXT vectors<>(SB),NOSPLIT|NOFRAME,$0
	PCALIGN $2048
	B fatal<>(SB)
	PCALIGN $128
	B fatal<>(SB)
	PCALIGN $128
	B fatal<>(SB)
	PCALIGN $128
	B fatal<>(SB)
	PCALIGN $128
	B fatal<>(SB)
	PCALIGN $128
	B fatal<>(SB)
	PCALIGN $128
	B fatal<>(SB)
	PCALIGN $128
	B fatal<>(SB)
	PCALIGN $128
	B userSync(SB)
	PCALIGN $128
	B userIRQ(SB)
	PCALIGN $128
	B fatal<>(SB)
	PCALIGN $128
	B fatal<>(SB)
	PCALIGN $128
	B fatal<>(SB)
	PCALIGN $128
	B fatal<>(SB)
	PCALIGN $128
	B fatal<>(SB)
	PCALIGN $128
	B fatal<>(SB)
	PCALIGN $128
	UNDEF

TEXT fatal<>(SB),NOSPLIT|NOFRAME,$0
	MRS ESR_EL1, R0
	MRS ELR_EL1, R1
	MRS FAR_EL1, R2
	MOVD $bootG<>(SB), g
	MOVD $0x40800000, R3
	SUB $48, R3, RSP
	STP (R0, R1), 8(RSP)
	STP (R2, R30), 24(RSP)
	CALL ·fault(SB)
	B 0(PC)

TEXT ·sections(SB),NOSPLIT|NOFRAME,$0-32
	MOVD $runtime·text(SB), R0
	MOVD R0, text+0(FP)
	MOVD $runtime·rodata(SB), R0
	MOVD R0, rodata+8(FP)
	MOVD $runtime·noptrdata(SB), R0
	MOVD R0, data+16(FP)
	MOVD $runtime·end(SB), R0
	MOVD R0, end+24(FP)
	RET

TEXT ·enableMMU(SB),NOSPLIT|NOFRAME,$0-16
	MOVD root+0(FP), R0
	MOVD direct+8(FP), R1
	DSB $15
	MSR R0, TTBR0_EL1
	MSR R1, TTBR1_EL1
	// Attr0 = Device-nGnRnE, Attr1 = normal write-back.
	MOVD $0xff00, R0
	MSR R0, MAIR_EL1
	// 48-bit VA, 4 KiB granule, inner shareable, WBWA. TBI0: Linux programs
	// may have a tag in the top byte of an address. The CPU's own size of
	// physical addresses, up to 48 bits.
	MOVD $0x20b5103510, R0
	MRS ID_AA64MMFR0_EL1, R1
	AND $15, R1
	CMP $5, R1
	BLS size
	MOVD $5, R1
size:
	ORR R1<<32, R0
	MSR R0, TCR_EL1
	ISB $15
	TLBI VMALLE1
	DSB $15
	ISB $15
	MRS SCTLR_EL1, R0
	// Enable translation, D/I caches, EL0 CTR reads & cache maintenance.
	MOVD $0x0400d005, R1
	ORR R1, R0
	MSR R0, SCTLR_EL1
	ISB $15
	RET

TEXT ·load32(SB),NOSPLIT|NOFRAME,$0-12
	MOVD addr+0(FP), R0
	MOVWU (R0), R1
	MOVW R1, ret+8(FP)
	RET

TEXT ·store32(SB),NOSPLIT|NOFRAME,$0-12
	MOVD addr+0(FP), R0
	MOVWU value+8(FP), R1
	MOVW R1, (R0)
	RET

TEXT ·barrier(SB),NOSPLIT|NOFRAME,$0
	DMB $15
	RET

TEXT ·waitIRQ(SB),NOSPLIT|NOFRAME,$0
	DSB $15
	WFI
	RET

TEXT ·counter(SB),NOSPLIT|NOFRAME,$0-8
	ISB $15
	MRS CNTVCT_EL0, R0
	MOVD R0, ret+0(FP)
	RET

TEXT ·frequency(SB),NOSPLIT|NOFRAME,$0-8
	MRS CNTFRQ_EL0, R0
	MOVD R0, ret+0(FP)
	RET

TEXT ·power(SB),NOSPLIT|NOFRAME,$0-4
	MOVWU function+0(FP), R0
	HVC $0
	RET

TEXT ·switchRoot(SB),NOSPLIT|NOFRAME,$0-8
	MOVD addr+0(FP), R0
	DSB $15
	MSR R0, TTBR0_EL1
	ISB $15
	B ·invalidate(SB)

TEXT ·invalidate(SB),NOSPLIT|NOFRAME,$0
	DSB $15
	TLBI VMALLE1
	DSB $15
	ISB $15
	RET

TEXT ·publishPage(SB),NOSPLIT|NOFRAME,$0
	DSB $15
	ISB $15
	RET

TEXT ·zeroPage(SB),NOSPLIT|NOFRAME,$0-8
	MOVD addr+0(FP), R0
	ADD $4096, R0, R1
	MRS DCZID_EL0, R2
	TBNZ $4, R2, zero
	MOVD $4, R3
	LSL R2, R3
lines:
	WORD $0xd50b7420 // DC ZVA, X0
	ADD R3, R0
	CMP R0, R1
	BNE lines
	RET
zero:
	STP.P (ZR, ZR), 16(R0)
	CMP R0, R1
	BNE zero
	RET

TEXT ·initGICv3CPU(SB),NOSPLIT|NOFRAME,$0
	MOVD $1, R0
	MSR R0, ICC_SRE_EL1
	ISB $15
	MOVD $255, R1
	MSR R1, ICC_PMR_EL1
	MSR ZR, ICC_BPR1_EL1
	MSR R0, ICC_IGRPEN1_EL1
	ISB $15
	RET

TEXT ·ackGICv3(SB),NOSPLIT|NOFRAME,$0-4
	MRS ICC_IAR1_EL1, R0
	MOVW R0, ret+0(FP)
	RET

TEXT ·endGICv3(SB),NOSPLIT|NOFRAME,$0-4
	MOVWU id+0(FP), R0
	MSR R0, ICC_EOIR1_EL1
	ISB $15
	RET

TEXT ·readFeatures(SB),NOSPLIT|NOFRAME,$0-8
	MOVD registers+0(FP), R0
	MRS ID_AA64ISAR0_EL1, R1
	MRS ID_AA64ISAR1_EL1, R2
	STP (R1, R2), (R0)
	MRS ID_AA64PFR0_EL1, R1
	MRS ID_AA64MMFR1_EL1, R2
	STP (R1, R2), 16(R0)
	MRS ID_AA64MMFR2_EL1, R1
	MOVD R1, 32(R0)
	RET

// Guest user pages and VMM mappings have nG set. Keep all ASIDs resident
// across guest traps and discard only what a changed PTE described.
TEXT ·switchAddressSpace(SB),NOSPLIT|NOFRAME,$0-8
	MOVD root+0(FP), R0
	DSB $15
	MSR R0, TTBR0_EL1
	ISB $15
	RET

TEXT ·invalidateSpace(SB),NOSPLIT|NOFRAME,$0-8
	MOVD asid+0(FP), R0
	DSB $15
	TLBI ASIDE1, R0
	DSB $15
	ISB $15
	RET

TEXT ·invalidatePage(SB),NOSPLIT|NOFRAME,$0-16
	MOVD asid+0(FP), R0
	MOVD va+8(FP), R1
	UBFX $12, R1, $36, R1
	ORR R1, R0
	DSB $15
	TLBI VAE1, R0
	DSB $15
	ISB $15
	RET
