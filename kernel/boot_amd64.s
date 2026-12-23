//go:build baremetal

#include "textflag.h"

// The reset ROM entered long mode with interrupts masked. R14 and
// X15 have dedicated roles in Go's internal AMD64 calling convention.
GLOBL bootG<>(SB), NOPTR, $32
GLOBL ·bootTLS(SB), NOPTR, $16

TEXT _start(SB),NOSPLIT|NOFRAME,$0
	MOVQ $0x40800000, SP
	XORQ BP, BP
	XORPS X15, X15
	LEAQ bootG<>(SB), R14
	MOVQ $0x40600000, 0(R14)
	MOVQ SP, 8(R14)
	MOVQ $0x40601000, 16(R14)
	MOVQ $0x40601000, 24(R14)
	MOVQ R14, ·bootTLS(SB)
	LEAQ ·bootTLS+8(SB), AX
	XORL DX, DX
	MOVL $0xc0000100, CX
	WRMSR
	CALL ·main(SB)
halt:
	CLI
	HLT
	JMP halt

TEXT ·sections(SB),NOSPLIT|NOFRAME,$0-32
	LEAQ runtime·text(SB), AX
	MOVQ AX, text+0(FP)
	LEAQ runtime·rodata(SB), AX
	MOVQ AX, rodata+8(FP)
	LEAQ runtime·noptrdata(SB), AX
	MOVQ AX, data+16(FP)
	LEAQ runtime·end(SB), AX
	MOVQ AX, end+24(FP)
	RET

TEXT ·load32(SB),NOSPLIT|NOFRAME,$0-12
	MOVQ addr+0(FP), BX
	MOVL (BX), AX
	MOVL AX, ret+8(FP)
	RET

TEXT ·store32(SB),NOSPLIT|NOFRAME,$0-12
	MOVQ addr+0(FP), BX
	MOVL value+8(FP), AX
	MOVL AX, (BX)
	RET

TEXT ·store8(SB),NOSPLIT|NOFRAME,$0-9
	MOVQ addr+0(FP), BX
	MOVB value+8(FP), AX
	MOVB AX, (BX)
	RET

TEXT ·inb(SB),NOSPLIT|NOFRAME,$0-9
	MOVW port+0(FP), DX
	BYTE $0xec  // IN AL, DX
	MOVB AX, ret+8(FP)
	RET

TEXT ·outb(SB),NOSPLIT|NOFRAME,$0-3
	MOVW port+0(FP), DX
	MOVB value+2(FP), AX
	BYTE $0xee  // OUT DX, AL
	RET

TEXT ·barrier(SB),NOSPLIT|NOFRAME,$0
	MFENCE
	RET

TEXT ·counter(SB),NOSPLIT|NOFRAME,$0-8
	LFENCE
	RDTSC
	SHLQ $32, DX
	ORQ DX, AX
	MOVQ AX, ret+0(FP)
	RET

TEXT ·hasTSCDeadline(SB),NOSPLIT|NOFRAME,$0-1
	MOVL $1, AX
	XORL CX, CX
	CPUID
	BTL $24, CX
	SETCS ret+0(FP)
	RET

// The fence orders the write after the APIC's switch to deadline mode.
TEXT ·writeTSCDeadline(SB),NOSPLIT|NOFRAME,$0-8
	MFENCE
	MOVL deadline+0(FP), AX
	MOVL deadline+4(FP), DX
	MOVL $0x6e0, CX
	WRMSR
	RET

TEXT ·waitIRQ(SB),NOSPLIT|NOFRAME,$0
	STI
	HLT
	CLI
	RET

TEXT ·switchRoot(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ addr+0(FP), AX
	MOVQ AX, CR3
	RET

TEXT ·invalidate(SB),NOSPLIT|NOFRAME,$0
	MOVQ CR3, AX
	MOVQ AX, CR3
	RET

TEXT ·invalidatePage(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ va+8(FP), AX
	INVLPG (AX)
	RET

TEXT ·publishPage(SB),NOSPLIT|NOFRAME,$0
	MFENCE
	RET

TEXT ·zeroPage(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ addr+0(FP), DI
	MOVQ $512, CX
	XORQ AX, AX
	REP; STOSQ
	RET

// Let Roomette supply the guest's virtual 1 GHz RDTSC/RDTSCP clock.
TEXT ·trapTSC(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ trap+0(FP), CX
	SHLQ $2, CX
	MOVQ CR4, AX
	ANDQ $-5, AX
	ORQ CX, AX
	MOVQ AX, CR4
	RET
