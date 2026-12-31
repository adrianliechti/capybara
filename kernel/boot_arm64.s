//go:build baremetal

#include "textflag.h"

// QEMU virt enters the ELF at EL1h or, with virtualization=on, EL2h. Use a fixed Go stack with
// a minimal g (stack.lo, stack.hi, stackguard0, stackguard1).
// CPU 0's is at the start of its stack, like the other CPUs' (see cpu.go).
TEXT _start(SB),NOSPLIT|NOFRAME,$0
	MSR $15, DAIFSet
	MSR $1, SPSel
	CALL hostEL1(SB)
	CALL kernelWindow<>(SB)
	MOVD R20, ·kernelOffset(SB)
	MOVD $0x40800000, R0
	MOVD R0, RSP
	MOVD ZR, R29
	MOVD $0x40600000, g
	STP (g, R0), (g)
	ADD $4096, g, R1
	STP (R1, R1), 16(g)
	MOVD ZR, 48(g) // irqs and index
	CALL initCPU<>(SB)
	CALL ·main(SB)
hang:
	WFI
	B hang

// The first instructions and hostEL1 use only PC-relative addresses.
// Round the actual address of the text down to the start of the image.
// If UEFI put it elsewhere, its temporary tables map both addresses.
// Return at the linked address before using a stack or Go pointers. The
// temporary translations have a separate ASID until startMMU flushes them.
TEXT kernelWindow<>(SB),NOSPLIT|NOFRAME,$0
	MOVD $runtime·text(SB), R0
	AND $~0x1fffff, R0
	SUB $0x40000000, R0, R20
	CBZ R20, linked
	ADD $0x4000, R0, R1 // empty TTBR1, after the four temporary tables
	ORR $0x1000000000000, R0
	SUB R20, R30
	B startMMU<>(SB)
linked:
	RET

TEXT initCPU<>(SB),NOSPLIT|NOFRAME,$0
	MOVD $vectors<>(SB), R1
	MSR R1, VBAR_EL1
	MOVD $0x300000, R1
	MSR R1, CPACR_EL1
	MOVD $2, R1
	MSR R1, CNTKCTL_EL1
	ISB $15
	RET

// The firmware starts another CPU here without its MMU. R0 is the physical
// address of its processor and stack, which it reaches in the direct map.
TEXT secondary(SB),NOSPLIT|NOFRAME,$0
	MSR $15, DAIFSet
	MSR $1, SPSel
	CALL hostEL1(SB)
	MOVD R0, R19
	CALL kernelWindow<>(SB)
	CALL initCPU<>(SB)
	ADD $KERNEL_LIMIT, R20, R0 // physical rootTable
	ADD $0x5000, R0, R1 // directRoot
	CALL startMMU<>(SB)
	MOVD $0xffff000000000000, R0
	ADD R0, R19, g
	ADD $0x200000, g, R0
	MOVD R0, RSP
	MOVD ZR, R29
	CALL ·secondaryMain(SB)
	B 0(PC)

TEXT ·secondaryStart(SB),NOSPLIT|NOFRAME,$0-8
	MOVD $secondary(SB), R0
	MOVD R0, ret+0(FP)
	RET

TEXT ·callFirmware(SB),NOSPLIT|NOFRAME,$0-40
	MOVD function+0(FP), R0
	MOVD a+8(FP), R1
	MOVD b+16(FP), R2
	MOVD c+24(FP), R3
	DSB $15
	MOVWU ·hasEL2(SB), R4
	CBNZ R4, secure
	HVC $0
	B called
secure:
	SMC $0
called:
	MOVD R0, ret+32(FP)
	RET

TEXT ·thisCPU(SB),NOSPLIT|NOFRAME,$0-8
	MOVD RSP, R0
	AND $~0x1fffff, R0
	MOVD R0, ret+0(FP)
	RET

// A ticket lock, so that every CPU gets its turn.
TEXT ·takeTicket(SB),NOSPLIT|NOFRAME,$0-16
	MOVD next+0(FP), R0
	MOVD serving+8(FP), R4
ticket:
	LDAXRW (R0), R1
	ADDW $1, R1, R2
	STXRW R2, (R0), R3
	CBNZW R3, ticket
spin:
	LDARW (R4), R2
	CMPW R1, R2
	BEQ mine
	YIELD
	B spin
mine:
	RET

TEXT ·advanceTicket(SB),NOSPLIT|NOFRAME,$0-8
	MOVD serving+0(FP), R0
	MOVWU (R0), R1
	ADDW $1, R1
	STLRW R1, (R0)
	RET

// Wait on the grant for this ticket only. See grant in cpu.go.
TEXT ·enterQueue(SB),NOSPLIT|NOFRAME,$0-20
	MOVD next+0(FP), R0
	MOVD base+8(FP), R4
again:
	LDAXRW (R0), R1
	ADDW $1, R1, R2
	STXRW R2, (R0), R3
	CBNZW R3, again
	AND $7, R1, R2
	ADD R2<<7, R4, R4
turn:
	LDARW (R4), R2
	CMPW R1, R2
	BEQ got
	YIELD
	B turn
got:
	MOVW R1, ret+16(FP)
	RET

TEXT ·queueBusy(SB),NOSPLIT|NOFRAME,$0-17
	MOVD next+0(FP), R0
	MOVD base+8(FP), R4
	MOVWU (R0), R1
	AND $7, R1, R2
	ADD R2<<7, R4, R4
	MOVWU (R4), R2
	CMPW R1, R2
	BNE out
	MOVWU (R0), R3
	CMPW R3, R1
out:
	CSET NE, R1
	MOVB R1, ret+16(FP)
	RET

TEXT ·passQueue(SB),NOSPLIT|NOFRAME,$0-12
	MOVD base+0(FP), R4
	MOVWU next+8(FP), R1
	AND $7, R1, R2
	ADD R2<<7, R4, R4
	STLRW R1, (R4)
	RET

TEXT ·releaseFlag(SB),NOSPLIT|NOFRAME,$0-8
	MOVD addr+0(FP), R0
	STLRW ZR, (R0)
	RET

TEXT ·pause(SB),NOSPLIT|NOFRAME,$0
	YIELD
	RET

TEXT ·sendSGI(SB),NOSPLIT|NOFRAME,$0-8
	MOVD value+0(FP), R0
	DSB $15
	MSR R0, ICC_SGI1R_EL1
	ISB $15
	RET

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
	// Go on below the frames of the callers, for printCalls. If the stack is
	// used up, start at its top.
	MOVD RSP, R3
	AND $~0x1fffff, R3, g
	SUB g, R3, R4
	CMP $0x10000, R4
	BHI room
	ADD $0x200000, g, R3
room:
	SUB $80, R3
	AND $~15, R3
	MOVD R3, RSP
	STP (R0, R1), 8(RSP)
	STP (R2, R30), 24(RSP)
	MOVD R29, 40(RSP)
	CALL ·fault(SB)
	B 0(PC)

TEXT ·framePointer(SB),NOSPLIT|NOFRAME,$0-8
	MOVD R29, ret+0(FP)
	RET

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
	B startMMU<>(SB)

TEXT startMMU<>(SB),NOSPLIT|NOFRAME,$0
	DSB $15
	MSR R0, TTBR0_EL1
	MSR R1, TTBR1_EL1
	// Attr0 = Device-nGnRnE, Attr1 = normal write-back. A Raspberry Pi also
	// uses Attr2 = normal uncached, Attr3 = Device-nGnRE.
	MOVD $0x0444ff00, R0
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

TEXT ·loadLeaf(SB),NOSPLIT|NOFRAME,$0-16
	MOVD entry+0(FP), R0
	LDAR (R0), R1
	MOVD R1, ret+8(FP)
	RET

TEXT ·publishEmpty(SB),NOSPLIT|NOFRAME,$0-17
	MOVD entry+0(FP), R0
	MOVD value+8(FP), R1
again:
	LDAXR (R0), R2
	CBNZ R2, present
	STLXR R1, (R0), R3
	CBNZW R3, again
	MOVD $1, R4
	MOVB R4, ret+16(FP)
	RET
present:
	CLREX
	MOVB ZR, ret+16(FP)
	RET

TEXT ·loadFileFlags(SB),NOSPLIT|NOFRAME,$0-16
	MOVD addr+0(FP), R0
	MOVD (R0), R1
	MOVD R1, ret+8(FP)
	RET

TEXT ·storeFileFlags(SB),NOSPLIT|NOFRAME,$0-16
	MOVD addr+0(FP), R0
	MOVD value+8(FP), R1
	MOVD R1, (R0)
	RET

TEXT ·swap32(SB),NOSPLIT|NOFRAME,$0-20
	MOVD addr+0(FP), R0
	MOVWU value+8(FP), R1
	MOVBU 56(g), R4 // archCPU.hasLSE
	CBZ R4, retry
	SWPALW R1, (R0), R2
	B done
retry:
	LDAXRW (R0), R2
	STLXRW R1, (R0), R3
	CBNZW R3, retry
done:
	MOVW R2, ret+16(FP)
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

TEXT ·zeroPages(SB),NOSPLIT|NOFRAME,$0-16
	MOVD addr+0(FP), R0
	MOVD size+8(FP), R1
	ADD R0, R1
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
	TLBI ASIDE1IS, R0 // on every CPU
	DSB $15
	ISB $15
	RET

TEXT ·invalidatePage(SB),NOSPLIT|NOFRAME,$0-16
	MOVD asid+0(FP), R0
	MOVD va+8(FP), R1
	UBFX $12, R1, $36, R1
	ORR R1, R0
	DSB $15
	TLBI VAE1IS, R0
	DSB $15
	ISB $15
	RET
