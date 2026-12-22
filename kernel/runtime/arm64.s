//go:build baremetal

#include "textflag.h"

// Guard failures and bounds checks stop at the kernel exception vector.
// LR identifies the offending call site.
TEXT ·morestack(SB),NOSPLIT|NOFRAME,$0
	WORD $0xd4200020 // BRK #1

TEXT ·morestack_noctxt(SB),NOSPLIT|NOFRAME,$0
	B ·morestack(SB)

TEXT ·panicBounds<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	WORD $0xd4200040 // BRK #2

TEXT ·memclrNoHeapPointers<ABIInternal>(SB),NOSPLIT|NOFRAME,$0-16
	CBZ R1, cleared
clear:
	MOVB.P ZR, 1(R0)
	SUBS $1, R1
	BNE clear
cleared:
	RET

TEXT ·memmove<ABIInternal>(SB),NOSPLIT|NOFRAME,$0-24
	CBZ R2, done
	CMP R1, R0
	BLS forward
	ADD R2, R0
	ADD R2, R1
backward:
	MOVBU.W -1(R1), R3
	MOVB.W R3, -1(R0)
	SUBS $1, R2
	BNE backward
	RET
forward:
	MOVBU.P 1(R1), R3
	MOVB.P R3, 1(R0)
	SUBS $1, R2
	BNE forward
done:
	RET

// Size is the first captured word of the equality closure.
TEXT ·memequal_varlen<ABIInternal>(SB),NOSPLIT|NOFRAME,$0-16
	MOVD 8(R26), R2
	B ·memequal<ABIInternal>(SB)

TEXT ·panicunsafeslicelen<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	WORD $0xd4200060 // BRK #3

TEXT ·panicunsafeslicenilptr<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	WORD $0xd4200080 // BRK #4

TEXT ·panicdivide<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	WORD $0xd42000a0 // BRK #5
