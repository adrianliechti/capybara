//go:build baremetal

#include "textflag.h"

TEXT ·morestack(SB),NOSPLIT|NOFRAME,$0
	UD2
TEXT ·morestack_noctxt(SB),NOSPLIT|NOFRAME,$0
	UD2
TEXT ·panicBounds<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	UD2
TEXT ·panicunsafeslicelen<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	UD2
TEXT ·panicunsafeslicenilptr<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	UD2
TEXT ·panicdivide<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	UD2

TEXT ·memclrNoHeapPointers<ABIInternal>(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ AX, DI
	MOVQ BX, CX
	XORL AX, AX
	REP; STOSB
	RET

TEXT ·memmove<ABIInternal>(SB),NOSPLIT|NOFRAME,$0-24
	MOVQ AX, DI
	MOVQ BX, SI
	CMPQ DI, SI
	JLS forward
	LEAQ -1(DI)(CX*1), DI
	LEAQ -1(SI)(CX*1), SI
	STD
	REP; MOVSB
	CLD
	RET
forward:
	REP; MOVSB
	RET

TEXT ·memequal_varlen<ABIInternal>(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ 8(DX), CX
	JMP ·memequal<ABIInternal>(SB)
