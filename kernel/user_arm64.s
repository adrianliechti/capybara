//go:build baremetal

#include "textflag.h"

// enter resumes an EL0 thread. SP_EL1 stays on this frame. A syscall,
// page fault or timer IRQ saves the complete thread and returns to Go.
// Offsets here match registers in process_arm64.go.
TEXT ·enter(SB),NOSPLIT|NOFRAME,$0-8
	MOVD state+0(FP), R0
	SUB $80, RSP
	STP (R0, R18_PLATFORM), 16(RSP)
	STP (g, R29), 32(RSP)
	MOVD R30, 48(RSP)
	MRS FPCR, R1
	MRS FPSR, R2
	STP (R1, R2), 56(RSP)

	LDP 248(R0), (R1, R2)
	MSR R1, SP_EL0
	MSR R2, ELR_EL1
	LDP 264(R0), (R1, R2)
	MSR R1, SPSR_EL1
	MSR R2, TPIDR_EL0
	LDP 280(R0), (R1, R2)
	MSR R1, FPCR
	MSR R2, FPSR
	FLDPQ 320(R0), (F0, F1)
	FLDPQ 352(R0), (F2, F3)
	FLDPQ 384(R0), (F4, F5)
	FLDPQ 416(R0), (F6, F7)
	FLDPQ 448(R0), (F8, F9)
	FLDPQ 480(R0), (F10, F11)
	FLDPQ 512(R0), (F12, F13)
	FLDPQ 544(R0), (F14, F15)
	FLDPQ 576(R0), (F16, F17)
	FLDPQ 608(R0), (F18, F19)
	FLDPQ 640(R0), (F20, F21)
	FLDPQ 672(R0), (F22, F23)
	FLDPQ 704(R0), (F24, F25)
	FLDPQ 736(R0), (F26, F27)
	FLDPQ 768(R0), (F28, F29)
	FLDPQ 800(R0), (F30, F31)
	LDP 16(R0), (R2, R3)
	LDP 32(R0), (R4, R5)
	LDP 48(R0), (R6, R7)
	LDP 64(R0), (R8, R9)
	LDP 80(R0), (R10, R11)
	LDP 96(R0), (R12, R13)
	LDP 112(R0), (R14, R15)
	LDP 128(R0), (R16, R17)
	LDP 144(R0), (R18_PLATFORM, R19)
	LDP 160(R0), (R20, R21)
	LDP 176(R0), (R22, R23)
	LDP 192(R0), (R24, R25)
	LDP 208(R0), (R26, R27)
	LDP 224(R0), (g, R29)
	MOVD 240(R0), R30
	LDP (R0), (R0, R1)
	ERET

TEXT userSync(SB),NOSPLIT|NOFRAME,$0
	STP (R0, R1), (RSP)
	MRS ESR_EL1, R1
	MOVD $0x6234f801, R0 // MRS of CNTVCT_EL0
	BIC $0x3e0, R1       // to any register
	CMP R0, R1
	BNE other
	B readCounter<>(SB)
other:
	MOVD ZR, R1
	B saveUser<>(SB)

// readCounter answers a Linux application with its own clock and returns to
// it, with all other registers as they were. Reads are frequent, and saving
// the thread for Go takes several times as long. It is clock.nanoseconds of
// the ticks since the entry. X0 and X1 are on the stack, X2 and X3 go to
// where saveUser would put them. The assembler takes R27 for offsets that an
// instruction has no room for, so there must be none here.
TEXT readCounter<>(SB),NOSPLIT|NOFRAME,$0
	MOVD 16(RSP), R0
	STP (R2, R3), 16(R0)
	MOVD 848(R0), R1 // clockScale
	CBZ R1, slow
	MRS CNTVCT_EL0, R2
	MOVD 840(R0), R3 // clockAt
	SUB R3, R2
	UMULH R1, R2, R3
	MUL R1, R2, R2
	EXTR $32, R2, R3, R2
	MOVD 832(R0), R1 // clock
	ADD R1, R2
	MOVD 856(R0), R1 // clocks
	ADD $1, R1
	MOVD R1, 856(R0)
	MRS ELR_EL1, R1
	ADD $4, R1
	MSR R1, ELR_EL1
	MRS ESR_EL1, R1
	UBFX $5, R1, $5, R1
	CMP $4, R1
	BLO low
	// The other registers hold the application's values. Each case below has
	// two instructions.
	SUB $4, R1
	ADR cases, R3
	ADD R1<<3, R3
	JMP (R3)
low:
	CMP $2, R1
	BLO stack
	ADD R1<<3, R0, R3
	MOVD R2, (R3) // X2 or X3
	B answered
stack:
	ADD $0, RSP, R3
	ADD R1<<3, R3
	MOVD R2, (R3) // X0 or X1
	B answered
cases:
	MOVD R2, R4
	B answered
	MOVD R2, R5
	B answered
	MOVD R2, R6
	B answered
	MOVD R2, R7
	B answered
	MOVD R2, R8
	B answered
	MOVD R2, R9
	B answered
	MOVD R2, R10
	B answered
	MOVD R2, R11
	B answered
	MOVD R2, R12
	B answered
	MOVD R2, R13
	B answered
	MOVD R2, R14
	B answered
	MOVD R2, R15
	B answered
	MOVD R2, R16
	B answered
	MOVD R2, R17
	B answered
	MOVD R2, R18_PLATFORM
	B answered
	MOVD R2, R19
	B answered
	MOVD R2, R20
	B answered
	MOVD R2, R21
	B answered
	MOVD R2, R22
	B answered
	MOVD R2, R23
	B answered
	MOVD R2, R24
	B answered
	MOVD R2, R25
	B answered
	MOVD R2, R26
	B answered
	MOVD R2, R27
	B answered
	MOVD R2, g
	B answered
	MOVD R2, R29
	B answered
	MOVD R2, R30
	B answered
	MOVD R2, ZR
	B answered
answered:
	LDP 16(R0), (R2, R3)
	LDP (RSP), (R0, R1)
	ERET
slow:
	LDP 16(R0), (R2, R3)
	MOVD ZR, R1
	B saveUser<>(SB)

TEXT userIRQ(SB),NOSPLIT|NOFRAME,$0
	STP (R0, R1), (RSP)
	MOVD $1, R1
	B saveUser<>(SB)

TEXT saveUser<>(SB),NOSPLIT|NOFRAME,$0
	MOVD 16(RSP), R0
	MOVD R1, 312(R0)
	STP (R2, R3), 16(R0)
	STP (R4, R5), 32(R0)
	STP (R6, R7), 48(R0)
	STP (R8, R9), 64(R0)
	STP (R10, R11), 80(R0)
	STP (R12, R13), 96(R0)
	STP (R14, R15), 112(R0)
	STP (R16, R17), 128(R0)
	STP (R18_PLATFORM, R19), 144(R0)
	STP (R20, R21), 160(R0)
	STP (R22, R23), 176(R0)
	STP (R24, R25), 192(R0)
	STP (R26, R27), 208(R0)
	STP (g, R29), 224(R0)
	FSTPQ (F0, F1), 320(R0)
	FSTPQ (F2, F3), 352(R0)
	FSTPQ (F4, F5), 384(R0)
	FSTPQ (F6, F7), 416(R0)
	FSTPQ (F8, F9), 448(R0)
	FSTPQ (F10, F11), 480(R0)
	FSTPQ (F12, F13), 512(R0)
	FSTPQ (F14, F15), 544(R0)
	FSTPQ (F16, F17), 576(R0)
	FSTPQ (F18, F19), 608(R0)
	FSTPQ (F20, F21), 640(R0)
	FSTPQ (F22, F23), 672(R0)
	FSTPQ (F24, F25), 704(R0)
	FSTPQ (F26, F27), 736(R0)
	FSTPQ (F28, F29), 768(R0)
	FSTPQ (F30, F31), 800(R0)
	MOVD R30, 240(R0)
	LDP (RSP), (R1, R2)
	STP (R1, R2), (R0)
	MRS SP_EL0, R1
	MRS ELR_EL1, R2
	STP (R1, R2), 248(R0)
	MRS SPSR_EL1, R1
	MRS TPIDR_EL0, R2
	STP (R1, R2), 264(R0)
	MRS FPCR, R1
	MRS FPSR, R2
	STP (R1, R2), 280(R0)
	MRS ESR_EL1, R1
	MRS FAR_EL1, R2
	STP (R1, R2), 296(R0)
	CLREX

	LDP 56(RSP), (R1, R2)
	MSR R1, FPCR
	MSR R2, FPSR
	MOVD 48(RSP), R30
	LDP 32(RSP), (g, R29)
	MOVD 24(RSP), R18_PLATFORM
	ADD $80, RSP
	RET

TEXT ·setTimer(SB),NOSPLIT|NOFRAME,$0-8
	MOVD deadline+0(FP), R0
	CBZ R0, disable
	MSR R0, CNTV_CVAL_EL0
	MOVD $1, R0
disable:
	MSR R0, CNTV_CTL_EL0
	ISB $15
	RET

// enterShadow has EL0 trap on its counters and on CTR_EL0 (SCTLR_EL1.UCT).
TEXT ·enterShadow(SB),NOSPLIT|NOFRAME,$0-8
	MOVD root+0(FP), R0
	MRS SCTLR_EL1, R1
	BIC $0x8000, R1
	MSR ZR, CNTKCTL_EL1
	MSR R1, SCTLR_EL1
	MSR R0, TTBR0_EL1
	ISB $15
	RET

// leaveShadow gives the VMM the virtual counter and CTR_EL0.
TEXT ·leaveShadow(SB),NOSPLIT|NOFRAME,$0-8
	MOVD root+0(FP), R0
	MRS SCTLR_EL1, R1
	ORR $0x8000, R1
	MOVD $2, R2
	MSR R2, CNTKCTL_EL1
	MSR R1, SCTLR_EL1
	MSR R0, TTBR0_EL1
	ISB $15
	RET

TEXT ·cacheType(SB),NOSPLIT|NOFRAME,$0-8
	MRS CTR_EL0, R0
	MOVD R0, ret+0(FP)
	RET

// cleanData cleans one page to the point of unification.
TEXT ·cleanData(SB),NOSPLIT|NOFRAME,$0-16
	MOVD addr+0(FP), R0
	MOVD line+8(FP), R1
	ADD $4096, R0, R2
clean:
	WORD $0xd50b7b20 // DC CVAU, X0
	ADD R1, R0
	CMP R2, R0
	BLO clean
	RET

TEXT ·syncGuestCode(SB),NOSPLIT|NOFRAME,$0
	DSB $15
	WORD $0xd508711f // IC IALLUIS, also for the CPU that a process starts on
	DSB $15
	ISB $15
	RET
