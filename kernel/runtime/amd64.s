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

TEXT ·memequal_varlen<ABIInternal>(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ 8(DX), CX
	JMP ·memequal<ABIInternal>(SB)
