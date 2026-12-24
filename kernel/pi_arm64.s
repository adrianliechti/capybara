//go:build baremetal

#include "textflag.h"

// The firmware of a Raspberry Pi loads one file at a low address and jumps to
// its first byte. cmd/piimage puts a page there that keeps the file's address
// in x20 and comes here. The rest of that page says what the file contains:
//
//	128 bytes of the kernel    136, 144 network utility: offset, bytes
//	152, 160 guest: the same   168 kind of guest
//	176 slot, checksum         see internal/update
//
// This runs wherever it was loaded, with the MMU off. It moves everything to
// the addresses that QEMU's loader would use and then starts the kernel.
TEXT piStart(SB),NOSPLIT|NOFRAME,$0
	MSR $15, DAIFSet
	MRS MPIDR_EL1, R0
	TST $0xffff, R0
	BNE park
	CALL leaveEL2<>(SB)

	// The watchdog looks after this too, see watchdog_arm64.go.
	MRS MIDR_EL1, R0
	UBFX $4, R0, $12, R0
	MOVD $0xfe100000, R1
	CMP $0xd08, R0
	BEQ dog
	MOVD $0x107d200000, R1
dog:
	MOVD $0x5a0f0000, R0 // 15 s
	MOVW R0, 0x24(R1)
	MOVWU 0x1c(R1), R0
	AND $0xffffcf, R0
	ORR $0x5a000020, R0
	MOVW R0, 0x1c(R1)

	// The firmware's caches may still hold lines of the target.
	MOVD 160(R20), R4
	ADD $0x42000040, R4 // the end, rounded up
	CALL invalidate<>(SB)
	MOVD $0x40080000, R1
	MOVD R20, R0
	MOVD 128(R20), R2
	CALL copy<>(SB)
	// Memory has random contents after power-on. Clear up to toolBase.
	MOVD $0x41000000, R3
clear:
	STP.P (ZR, ZR), 16(R1)
	CMP R3, R1
	BLO clear
	MOVD 136(R20), R0
	ADD R20, R0
	MOVD 144(R20), R2
	CALL copy<>(SB)
	MOVD $0x42000000, R1
	MOVD 152(R20), R0
	ADD R20, R0
	MOVD 160(R20), R2
	CALL copy<>(SB)

	MOVD $0x41fff000, R1 // bootInfo
	ADD $4096, R1, R3
	MOVD R1, R0
info:
	STP.P (ZR, ZR), 16(R0)
	CMP R3, R0
	BLO info
	MOVD 160(R20), R0
	MOVW R0, (R1)
	MOVD 144(R20), R0
	MOVW R0, 8(R1)
	MOVD $2, R0
	MOVW R0, 12(R1) // GICv2
	MOVW R0, 28(R1) // platform
	MOVD $4, R0
	MOVW R0, 24(R1) // CPUs
	MOVD 168(R20), R0
	MOVW R0, 48(R1) // bootGuestKind
	MOVD 176(R20), R0
	MOVW R0, 52(R1) // bootSlot
	LSR $32, R0
	MOVW R0, 56(R1) // bootSum

	// These writes went around the caches. Nothing in there may be older.
	CALL invalidate<>(SB)
	WORD $0xd508751f // IC IALLU
	DSB $15
	ISB $15
	MOVD $_start(SB), R0
	SUB R20, R0
	MOVD $0x40080000, R1
	ADD R1, R0
	JMP (R0)
park:
	WFE
	B park

// invalidate drops cached lines from the start of the kernel's GiB up to R4.
TEXT invalidate<>(SB),NOSPLIT|NOFRAME,$0
	DSB $15
	MOVD $0x40000000, R0
line:
	WORD $0xd5087620 // DC IVAC, X0
	ADD $64, R0
	CMP R4, R0
	BLO line
	DSB $15
	RET

// copy moves R2 bytes, rounded up to 16, from R0 to R1 and advances both.
TEXT copy<>(SB),NOSPLIT|NOFRAME,$0
	ADD $15, R2
	AND $~15, R2
	CBZ R2, done
next:
	LDP.P 16(R0), (R5, R6)
	STP.P (R5, R6), 16(R1)
	SUBS $16, R2
	BNE next
done:
	RET

// leaveEL2 returns at EL1h. Go's assembler does not name EL2's registers.
TEXT leaveEL2<>(SB),NOSPLIT|NOFRAME,$0
	MRS CurrentEL, R9
	CMP $8, R9
	BNE left
	MOVD $0x80000000, R9
	WORD $0xd51c1109 // HCR_EL2: EL1 is 64-bit
	MOVD $3, R9
	WORD $0xd51ce109 // CNTHCTL_EL2: EL1 may use the timers
	WORD $0xd51ce07f // CNTVOFF_EL2
	WORD $0xd51c117f // HSTR_EL2
	MOVD $0x33ff, R9
	WORD $0xd51c1149 // CPTR_EL2: EL1 may use FP and SIMD
	MRS MIDR_EL1, R9
	WORD $0xd51c0009 // VPIDR_EL2
	MRS MPIDR_EL1, R9
	WORD $0xd51c00a9 // VMPIDR_EL2
	MOVD $0x30d00800, R9
	MSR R9, SCTLR_EL1
	WORD $0xd53b9c09 // MRS PMCR_EL0, X9
	UBFX $11, R9, $5, R9
	WORD $0xd51c1129 // MDCR_EL2: no debug traps, all counters for EL1
	MOVD $0x3c5, R9
	WORD $0xd51c4009 // SPSR_EL2: EL1h, interrupts masked
	WORD $0xd51c403e // ELR_EL2, X30
	ISB $15
	ERET
left:
	RET

// Another CPU arrives here from the firmware, with the MMU off. Its state is
// in a table that startPiCPU wrote through to memory.
TEXT piSecondary<>(SB),NOSPLIT|NOFRAME,$0
	MSR $15, DAIFSet
	CALL leaveEL2<>(SB)
	MRS MPIDR_EL1, R0
	ORR R0>>8, R0 // A72 counts in the low byte, A76 in the next
	AND $3, R0
	MOVD $0x41fff040, R1 // bootStates
	MOVD (R1)(R0<<3), R0
	WORD $0xd508751f // IC IALLU
	DSB $15
	ISB $15
	JMP secondary(SB)

TEXT ·piSecondaryStart(SB),NOSPLIT|NOFRAME,$0-8
	MOVD $piStart(SB), R0 // so that the linker keeps it for cmd/piimage
	MOVD $piSecondary<>(SB), R0
	MOVD R0, ret+0(FP)
	RET

// callSecure is callFirmware on a board, whose firmware is at EL3.
TEXT ·callSecure(SB),NOSPLIT|NOFRAME,$0-40
	MOVD function+0(FP), R0
	MOVD a+8(FP), R1
	MOVD b+16(FP), R2
	MOVD c+24(FP), R3
	DSB $15
	SMC $0
	MOVD R0, ret+32(FP)
	RET

TEXT ·wakeCPUs(SB),NOSPLIT|NOFRAME,$0
	DSB $15
	SEV
	RET

TEXT ·cpuModel(SB),NOSPLIT|NOFRAME,$0-8
	MRS MIDR_EL1, R0
	MOVD R0, ret+0(FP)
	RET

// flushData writes a range back to memory and drops it from the caches.
TEXT ·flushData(SB),NOSPLIT|NOFRAME,$0-16
	MOVD addr+0(FP), R0
	MOVD size+8(FP), R1
	ADD R0, R1
	AND $~63, R0
lines:
	WORD $0xd50b7e20 // DC CIVAC, X0
	ADD $64, R0
	CMP R1, R0
	BLO lines
	DSB $15
	RET

// The SD host's data port takes 32 bits at a time.
TEXT ·readPort(SB),NOSPLIT|NOFRAME,$0-24
	MOVD port+0(FP), R0
	MOVD to+8(FP), R1
	MOVD words+16(FP), R2
in:
	MOVWU (R0), R3
	MOVW.P R3, 4(R1)
	SUBS $1, R2
	BNE in
	RET

TEXT ·writePort(SB),NOSPLIT|NOFRAME,$0-24
	MOVD port+0(FP), R0
	MOVD from+8(FP), R1
	MOVD words+16(FP), R2
out:
	MOVWU.P 4(R1), R3
	MOVW R3, (R0)
	SUBS $1, R2
	BNE out
	RET
