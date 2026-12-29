//go:build baremetal

#include "textflag.h"

// The firmware of a Raspberry Pi loads one file at a low address and jumps to
// its first byte. cmd/piimage puts a page there that keeps the file's address
// in x20 and comes here. The rest of that page says what the file contains:
//
//	128 bytes of the kernel    136, 144 network utility: offset, bytes
//	152, 160 guest: the same   168 its guests
//	176 slot, checksum         see internal/update
//
// This runs wherever it was loaded, with the MMU off. It moves everything to
// the addresses that QEMU's loader would use and then starts the kernel.
TEXT piStart(SB),NOSPLIT|NOFRAME,$0
	MSR $15, DAIFSet
	MRS MPIDR_EL1, R0
	TST $0xffff, R0
	BNE park
	CALL findWindow<>(SB)
	CBNZ R21, privileged // EL2 has more to do, below
	CALL leaveEL2(SB)
privileged:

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
	SUB R21, R4
	CALL invalidate<>(SB)
	MOVD $0x40020000, R1
	SUB R21, R1
	MOVD R20, R0
	MOVD 128(R20), R2
	CALL copy<>(SB)
	// Memory has random contents after power-on. Clear up to toolBase.
	MOVD $0x41000000, R3
	SUB R21, R3
clear:
	STP.P (ZR, ZR), 16(R1)
	CMP R3, R1
	BLO clear
	MOVD 136(R20), R0
	ADD R20, R0
	MOVD 144(R20), R2
	CALL copy<>(SB)
	MOVD $0x42000000, R1
	SUB R21, R1
	MOVD 152(R20), R0
	ADD R20, R0
	MOVD 160(R20), R2
	CALL copy<>(SB)

	MOVD $0x41fff000, R1 // bootInfo
	SUB R21, R1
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
	MOVW R22, 32(R1) // bootRevision
	MOVD $4, R0
	MOVW R0, 24(R1) // CPUs
	MOVD 168(R20), R0
	MOVW R0, 48(R1) // bootGuests
	MOVD 176(R20), R0
	MOVW R0, 52(R1) // bootSlot
	LSR $32, R0
	MOVW R0, 56(R1) // bootSum

	CBZ R21, written
	CALL fillWindow<>(SB)
written:
	// These writes went around the caches. Nothing in there may be older.
	CALL invalidate<>(SB)
	CBZ R21, ready
	CALL leaveWindow<>(SB)
ready:
	WORD $0xd508751f // IC IALLU
	DSB $15
	ISB $15
	MOVD $_start(SB), R0
	SUB R20, R0
	MOVD $0x40020000, R1
	ADD R1, R0
	JMP (R0)
park:
	WFE
	B park

// A board with 1 GB has no memory where the kernel wants to be, from 1 GiB on.
// Its second stage of translation, which is for virtual machines, then shows
// the part from windowMemory on there. Only the CPUs see it that way. Devices
// use memory below, whose addresses stay the same.
//
// findWindow asks the firmware for the board's revision (R22). R21 is what
// to take off the kernel's addresses, or zero.
TEXT findWindow<>(SB),NOSPLIT|NOFRAME,$0
	MOVD ZR, R21
	MOVD ZR, R22
	MRS CurrentEL, R0
	CMP $8, R0
	BNE known
	MRS MIDR_EL1, R0
	UBFX $4, R0, $12, R0
	// Until the copy, mailMemory may still contain the guest image. Use
	// the spare part of the first page reserved by cmd/piimage instead.
	ADD $256, R20, R2
	ORR $8, R2, R5
	MOVD $0xfe00b880, R1
	ORR $0xc0000000, R5, R7 // past the GPU's cache
	CMP $0xd08, R0
	BEQ ask
	MOVD $0x107c013880, R1
	MOVD R5, R7
ask:
	MOVD $32, R0
	MOVW R0, (R2)
	MOVW ZR, 4(R2)
	MOVD $0x10002, R0
	MOVW R0, 8(R2)
	MOVD $4, R0
	MOVW R0, 12(R2)
	MOVW ZR, 16(R2)
	MOVW ZR, 20(R2)
	MOVW ZR, 24(R2)
	MOVW ZR, 28(R2)
	DSB $15
	MOVD $0x800000, R3 // about a second
full:
	SUBS $1, R3
	BEQ known
	MOVWU 0x38(R1), R4
	TBNZ $31, R4, full
	MOVW R7, 0x20(R1)
empty:
	SUBS $1, R3
	BEQ known
	MOVWU 0x18(R1), R4
	TBNZ $30, R4, empty
	MOVWU (R1), R4
	AND $0x3fffffff, R4
	CMP R5, R4
	BNE empty
	DSB $15
	MOVWU 4(R2), R4
	MOVD $0x80000000, R5
	CMP R5, R4
	BNE known
	MOVWU 16(R2), R4
	TBZ $31, R4, known // no answer to the tag
	MOVWU 20(R2), R22
	TBZ $23, R22, known // a revision without the size
	UBFX $20, R22, $3, R4
	CMP $2, R4
	BNE known
	MOVD $0x20000000, R21 // windowOffset
known:
	RET

// fillWindow writes the tables: one GiB for each entry of the first page, and
// 2 MiB for each of the second. The kernel leaves the 128 KiB before it alone.
TEXT fillWindow<>(SB),NOSPLIT|NOFRAME,$0
	MOVD $0x20000000, R0 // windowMemory
	MOVD $0x7fd, R1      // a block, as the first stage says, for reads and writes
	ADD $4096, R0, R2
	ADD $4096, R2, R3
all:
	MOVD.P R1, 8(R0)
	ADD $0x40000000, R1
	CMP R2, R0
	BLO all
none:
	STP.P (ZR, ZR), 16(R0)
	CMP R3, R0
	BLO none
	MOVD $0x20000000, R0
	ORR $3, R2, R1
	MOVD R1, 8(R0)
	MOVD $160, R3 // up to elfLimit, as the programs may be packed
	MOVD $0x200007fd, R1
some:
	MOVD.P R1, 8(R2)
	ADD $0x200000, R1
	SUBS $1, R3
	BNE some
	RET

// leaveWindow is leaveEL2 with the second stage on. A caller goes on at the
// same address, which is the same memory.
TEXT leaveWindow<>(SB),NOSPLIT|NOFRAME,$0
	MOVD $0x20000000, R8
	WORD $0xd51c2108 // VTTBR_EL2
	// 39 bits from the first level, 4 KiB granule, inner shareable, WBWA, and
	// the size of the CPU's physical addresses.
	MOVD $0x80003559, R8
	MRS ID_AA64MMFR0_EL1, R9
	AND $15, R9
	CMP $5, R9
	BLS size
	MOVD $5, R9
size:
	ORR R9<<16, R8
	WORD $0xd51c2148 // VTCR_EL2
	ISB $15
	WORD $0xd50c879f // TLBI ALLE1
	DSB $15
	ISB $15
	MOVD $0x80000001, R8
	B leave<>(SB)

// invalidate drops cached lines from the start of the kernel's GiB up to R4.
TEXT invalidate<>(SB),NOSPLIT|NOFRAME,$0
	DSB $15
	MOVD $0x40000000, R0
	SUB R21, R0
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
TEXT leaveEL2(SB),NOSPLIT|NOFRAME,$0
	MRS CurrentEL, R9
	CMP $8, R9
	BNE left
	MOVD $0x80000000, R8 // EL1 is 64-bit
	B leave<>(SB)
left:
	RET

TEXT leave<>(SB),NOSPLIT|NOFRAME,$0
	WORD $0xd51c1108 // HCR_EL2, X8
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

// Another CPU arrives here from the firmware, with the MMU off. Its state is
// in a table that startPiCPU wrote through to memory.
TEXT piSecondary<>(SB),NOSPLIT|NOFRAME,$0
	MSR $15, DAIFSet
	// The real address says whether there is a window.
	MOVD $secondary(SB), R22
	MOVD $0x40000000, R0
	CMP R0, R22
	BHS whole
	ADD $0x20000000, R22
	CALL leaveWindow<>(SB)
	B ready
whole:
	CALL leaveEL2(SB)
ready:
	MRS MPIDR_EL1, R0
	ORR R0>>8, R0 // A72 counts in the low byte, A76 in the next
	AND $3, R0
	MOVD $0x41fff040, R1 // bootStates
	MOVD (R1)(R0<<3), R0
	WORD $0xd508751f // IC IALLU
	DSB $15
	ISB $15
	JMP (R22)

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
