//go:build baremetal

#include "textflag.h"

TEXT ·vdsoFunction(SB),NOSPLIT|NOFRAME,$0-8
	MOVD $clockGettime<>(SB), R0
	MOVD R0, ret+0(FP)
	RET

// clock_gettime(clock, timespec) in the C calling convention. mapVDSO
// copies these instructions, so they refer to nothing outside the page.
TEXT clockGettime<>(SB),NOSPLIT|NOFRAME,$0
	CMPW $1, R0
	BHI other
	ISB $15
	MRS CNTVCT_EL0, R2
	ADR 0(PC), R3
	AND $~4095, R3
	ADD $0x200, R3
	LDP (R3), (R4, R5)
	MOVD 16(R3), R6
	CBZ R0, wall
	MOVD ZR, R5
	MOVD ZR, R6
wall:
	SUB R5, R2
	MUL R4, R2, R7
	UMULH R4, R2, R8
	EXTR $32, R7, R8, R7
	MOVD $1000000000, R8
	UDIV R8, R7, R9
	MSUB R8, R7, R9, R10
	ADD R6, R9
	STP (R9, R10), (R1)
	MOVD ZR, R0
	RET
other:
	MOVD $113, R8
	SVC
	RET
