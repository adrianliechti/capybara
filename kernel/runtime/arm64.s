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
	// Whole aligned words first, which also works without an MMU.
	ORR R0, R1, R2
	TST $15, R2
	BNE bytes
	CBZ R1, cleared
words:
	STP.P (ZR, ZR), 16(R0)
	SUBS $16, R1
	BNE words
	RET
bytes:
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
	ORR R0, R1, R3
	TST $15, R3
	BNE next
words:
	CMP $16, R2
	BLO rest
	LDP.P 16(R1), (R3, R4)
	STP.P (R3, R4), 16(R0)
	SUB $16, R2
	B words
rest:
	CBZ R2, done
next:
	MOVBU.P 1(R1), R3
	MOVB.P R3, 1(R0)
	SUBS $1, R2
	BNE next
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
