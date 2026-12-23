//go:build baremetal

#include "textflag.h"

TEXT ·vdsoFunction(SB),NOSPLIT|NOFRAME,$0-8
	LEAQ clockGettime<>(SB), AX
	MOVQ AX, ret+0(FP)
	RET

// clock_gettime(clock, timespec) in the C calling convention. mapVDSO
// copies these instructions, so they refer to nothing outside the page.
TEXT clockGettime<>(SB),NOSPLIT|NOFRAME,$0
	CMPL DI, $1
	JHI other
	LFENCE
	RDTSC
	SHLQ $32, DX
	ORQ DX, AX
	BYTE $0x4c; BYTE $0x8d; BYTE $0x05; LONG $0 // LEAQ 0(IP), R8
	ANDQ $~4095, R8
	XORL R9, R9
	TESTL DI, DI
	JNZ monotonic
	SUBQ 0x208(R8), AX
	MOVQ 0x210(R8), R9
monotonic:
	MULQ 0x200(R8)
	SHRQ $32, DX, AX
	XORL DX, DX
	MOVL $1000000000, CX
	DIVQ CX
	ADDQ R9, AX
	MOVQ AX, 0(SI)
	MOVQ DX, 8(SI)
	XORL AX, AX
	RET
other:
	MOVL $228, AX
	SYSCALL
	RET
