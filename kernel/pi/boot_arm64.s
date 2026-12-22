//go:build baremetal

#include "textflag.h"

// The Pi firmware normally enters at EL2. QEMU can start at EL3. Use EL1h
// for Go in both cases, with interrupts masked and secondary cores parked.
// Go's assembler does not name the EL2 and EL3 system registers.
GLOBL bootG<>(SB), NOPTR, $32
TEXT _start(SB),NOSPLIT|NOFRAME,$0
	MSR $15, DAIFSet
	MRS MPIDR_EL1, R0
	TST $0xffffff, R0
	BNE park
	MRS CurrentEL, R0
	CMP $12, R0
	BEQ el3
	CMP $8, R0
	BEQ el2
	B enterEL1<>(SB)
park:
	WFE
	B park
el2:
	B enterEL2<>(SB)
el3:
	MOVD $0x531, R0
	WORD $0xd51e1100 // MSR SCR_EL3, X0 (NS, HCE, RW)
	WORD $0xd51e115f // MSR CPTR_EL3, XZR
	MOVD $0x30c50830, R0
	WORD $0xd51c1000 // MSR SCTLR_EL2, X0
	MOVD $0x3c9, R0
	WORD $0xd51e4000 // MSR SPSR_EL3, X0 (EL2h)
	MOVD $enterEL2<>(SB), R0
	WORD $0xd51e4020 // MSR ELR_EL3, X0
	ERET

TEXT enterEL2<>(SB),NOSPLIT|NOFRAME,$0
	MOVD $0x80000000, R0
	WORD $0xd51c1100 // MSR HCR_EL2, X0 (64-bit EL1)
	MOVD $0x33ff, R0
	WORD $0xd51c1140 // MSR CPTR_EL2, X0 (allow FP/SIMD)
	MOVD $0x30d00800, R0
	MSR R0, SCTLR_EL1
	MOVD $0x3c5, R0
	WORD $0xd51c4000 // MSR SPSR_EL2, X0 (EL1h)
	MOVD $enterEL1<>(SB), R0
	WORD $0xd51c4020 // MSR ELR_EL2, X0
	ERET

TEXT enterEL1<>(SB),NOSPLIT|NOFRAME,$0
	MSR $1, SPSel
	MOVD $0x300000, R0
	MSR R0, CPACR_EL1
	ISB $15

	// Raw images contain only initialized data. Clear both BSS regions.
	MOVD $runtime·bss(SB), R0
	MOVD $runtime·end(SB), R1
clear:
	CMP R1, R0
	BHS cleared
	MOVD.P ZR, 8(R0)
	B clear
cleared:
	// The QEMU virt test machine has RAM at 1 GiB.
#ifdef QEMU_VIRT
	MOVD $0x41000000, R0
#else
	MOVD $0x01000000, R0
#endif
	MOVD R0, RSP
	MOVD ZR, R29
	MOVD $bootG<>(SB), g
	SUB $0x200000, R0, R1
	STP (R1, R0), (g)
	ADD $4096, R1
	STP (R1, R1), 16(g)
	CALL ·mapMemory(SB)
	CALL ·main(SB)
hang:
	WFE
	B hang

TEXT ·enableMMU(SB),NOSPLIT|NOFRAME,$0-8
	MOVD root+0(FP), R0
	DSB $15
	MSR R0, TTBR0_EL1
	// Attr0 device nGnRnE, Attr1 normal non-cacheable for shared GPU RAM.
	MOVD $0x4400, R0
	MSR R0, MAIR_EL1
	// 39-bit VA, 40-bit PA, 4 KiB granule, EPD1, inner-shareable WBWA walks.
	MOVD $0x200803519, R0
	MSR R0, TCR_EL1
	ISB $15
	TLBI VMALLE1
	DSB $15
	ISB $15
	MOVD $0x30d00801, R0
	MSR R0, SCTLR_EL1
	ISB $15
	RET

TEXT ·read(SB),NOSPLIT|NOFRAME,$0-12
	MOVD addr+0(FP), R0
#ifdef QEMU_TIMER
	// Address zero denotes the test machine's virtual 1 MHz timer.
	CBNZ R0, mmio
	MRS CNTVCT_EL0, R1
	MRS CNTFRQ_EL0, R2
	MOVD $1000000, R3
	MUL R3, R1
	UDIV R2, R1
	MOVW R1, ret+8(FP)
	RET
mmio:
#endif
	MOVWU (R0), R1
	MOVW R1, ret+8(FP)
	RET

TEXT ·write(SB),NOSPLIT|NOFRAME,$0-12
	MOVD addr+0(FP), R0
	MOVWU val+8(FP), R1
	MOVW R1, (R0)
	RET

TEXT ·barrier(SB),NOSPLIT|NOFRAME,$0
	DSB $15
	RET
