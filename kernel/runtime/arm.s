//go:build baremetal

#include "textflag.h"
TEXT ·morestack(SB),NOSPLIT|NOFRAME,$0
	B 0(PC)
TEXT ·morestack_noctxt(SB),NOSPLIT|NOFRAME,$0
	B ·morestack(SB)
TEXT ·panicBounds<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	B 0(PC)
TEXT ·panicExtend<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	B 0(PC)
TEXT ·panicdivide<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	B 0(PC)
TEXT ·memequal_varlen(SB),NOSPLIT|NOFRAME,$0-9
	MOVW a+0(FP), R0
	MOVW b+4(FP), R1
	MOVW 4(R7), R2
loop:
	CMP $0, R2
	BEQ equal
	MOVBU.P 1(R0), R3
	MOVBU.P 1(R1), R4
	CMP R3, R4
	BNE diff
	SUB $1, R2
	B loop
diff:
	MOVW $0, R0
	MOVB R0, ret+8(FP)
	RET
equal:
	MOVW $1, R0
	MOVB R0, ret+8(FP)
	RET
