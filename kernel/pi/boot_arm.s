//go:build baremetal

#include "textflag.h"

GLOBL bootG<>(SB), NOPTR, $16
TEXT _start(SB),NOSPLIT|NOFRAME,$0
	WORD $0xf10c00c0 // cpsid if
	WORD $0xee100fb0 // mrc p15, 0, r0, c0, c0, 5 (MPIDR)
	AND.S $3, R0
	BNE idle
	MOVW $runtime·bss(SB), R0
	MOVW $runtime·end(SB), R1
	MOVW $0, R2
clear:
	CMP R1, R0
	MOVW.LO.P R2, 4(R0)
	BLO clear
	MOVW $0x1000000, R13
	MOVW $bootG<>(SB), g
	MOVW $0xe00000, R1
	MOVW R1, 0(g)
	MOVW R13, 4(g)
	ADD $4096, R1
	MOVW R1, 8(g)
	MOVW R1, 12(g)
	BL ·main(SB)
idle:
	WORD $0xe320f002 // wfe
	B idle

TEXT ·read(SB),NOSPLIT|NOFRAME,$0-8
	MOVW addr+0(FP), R0
	MOVW (R0), R1
	MOVW R1, ret+4(FP)
	RET

TEXT ·write(SB),NOSPLIT|NOFRAME,$0-8
	MOVW addr+0(FP), R0
	MOVW val+4(FP), R1
	MOVW R1, (R0)
	RET

TEXT ·barrier(SB),NOSPLIT|NOFRAME,$0
	WORD $0xf57ff04f // dsb sy
	RET
