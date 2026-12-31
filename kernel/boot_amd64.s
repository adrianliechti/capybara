//go:build baremetal

#include "textflag.h"

// The reset ROM entered long mode with interrupts masked. R14 and
// X15 have dedicated roles in Go's internal AMD64 calling convention.
// CPU 0's g is at the start of its stack, like the other CPUs' (cpu.go).

TEXT _start(SB),NOSPLIT|NOFRAME,$0
	XORQ BP, BP
	XORPS X15, X15
	MOVQ ·nextCPU(SB), R14
	TESTQ R14, R14
	JNZ secondary
	MOVQ $0x40600000, R14
	MOVQ $0x40800000, SP
	MOVQ R14, 0(R14)
	MOVQ SP, 8(R14)
	MOVQ $0x40601000, 16(R14)
	MOVQ $0x40601000, 24(R14)
	MOVQ R14, 32(R14)
	MOVQ $0, 48(R14) // irqs and index
	CALL loadG<>(SB)
	CALL ·main(SB)
	JMP halt
secondary:
	// Its stack is in the direct map, which only the kernel's tables have.
	MOVQ $KERNEL_LIMIT, AX
	MOVQ AX, CR3
	MOVQ $0xffff800000000000, AX
	ADDQ AX, R14
	LEAQ 0x200000(R14), SP
	CALL loadG<>(SB)
	CALL ·secondaryMain(SB)
halt:
	CLI
	HLT
	JMP halt

// Go's ABI0 wrappers reload g from FS:-8.
TEXT loadG<>(SB),NOSPLIT|NOFRAME,$0
	LEAQ 40(R14), AX
	MOVQ AX, DX
	SHRQ $32, DX
	MOVL $0xc0000100, CX
	WRMSR
	RET

TEXT ·setKernelGS(SB),NOSPLIT|NOFRAME,$0-8
	MOVL base+0(FP), AX
	MOVL base+4(FP), DX
	MOVL $0xc0000102, CX
	WRMSR
	DECL CX // and the user's, which the firmware may have used
	XORL AX, AX
	XORL DX, DX
	WRMSR
	RET

TEXT ·thisCPU(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ SP, AX
	ANDQ $~0x1fffff, AX
	MOVQ AX, ret+0(FP)
	RET

// A ticket lock, so that every CPU gets its turn.
TEXT ·takeTicket(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ next+0(FP), BX
	MOVQ serving+8(FP), DX
	MOVL $1, AX
	LOCK
	XADDL AX, (BX)
spin:
	CMPL AX, (DX)
	JEQ mine
	PAUSE
	JMP spin
mine:
	RET

TEXT ·advanceTicket(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ serving+0(FP), BX
	INCL (BX)
	RET

// Wait on the grant for this ticket only. See grant in cpu.go.
TEXT ·enterQueue(SB),NOSPLIT|NOFRAME,$0-20
	MOVQ next+0(FP), BX
	MOVQ base+8(FP), DX
	MOVL $1, AX
	LOCK
	XADDL AX, (BX)
	MOVL AX, CX
	ANDL $7, CX
	SHLQ $7, CX
	ADDQ CX, DX
turn:
	CMPL AX, (DX)
	JEQ got
	PAUSE
	JMP turn
got:
	MOVL AX, ret+16(FP)
	RET

TEXT ·queueBusy(SB),NOSPLIT|NOFRAME,$0-17
	MOVQ next+0(FP), BX
	MOVQ base+8(FP), DX
	MOVL (BX), AX
	MOVL AX, CX
	ANDL $7, CX
	SHLQ $7, CX
	CMPL AX, (DX)(CX*1)
	JNE out
	CMPL AX, (BX)
out:
	SETNE ret+16(FP)
	RET

TEXT ·passQueue(SB),NOSPLIT|NOFRAME,$0-12
	MOVQ base+0(FP), DX
	MOVL next+8(FP), AX
	MOVL AX, CX
	ANDL $7, CX
	SHLQ $7, CX
	MOVL AX, (DX)(CX*1)
	RET

TEXT ·releaseFlag(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ addr+0(FP), AX
	MOVL $0, (AX)
	RET

TEXT ·pause(SB),NOSPLIT|NOFRAME,$0
	PAUSE
	RET

TEXT ·framePointer(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ BP, ret+0(FP)
	RET

// writeBack brings a range from the caches to memory.
TEXT ·writeBack(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ addr+0(FP), AX
	MOVQ size+8(FP), CX
	ADDQ AX, CX
lines:
	CLFLUSH (AX)
	ADDQ $64, AX
	CMPQ AX, CX
	JCS lines
	MFENCE
	RET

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

TEXT ·loadLeaf(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ entry+0(FP), BX
	MOVQ (BX), AX
	MOVQ AX, ret+8(FP)
	RET

TEXT ·publishEmpty(SB),NOSPLIT|NOFRAME,$0-17
	MOVQ entry+0(FP), BX
	MOVQ value+8(FP), CX
	XORL AX, AX
	LOCK
	CMPXCHGQ CX, (BX)
	SETEQ ret+16(FP)
	RET

TEXT ·loadFileFlags(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ addr+0(FP), BX
	MOVQ (BX), AX
	MOVQ AX, ret+8(FP)
	RET

TEXT ·storeFileFlags(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ addr+0(FP), BX
	MOVQ value+8(FP), AX
	MOVQ AX, (BX)
	RET

TEXT ·swap32(SB),NOSPLIT|NOFRAME,$0-20
	MOVQ addr+0(FP), BX
	MOVL value+8(FP), AX
	XCHGL AX, (BX)
	MOVL AX, ret+16(FP)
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

TEXT ·inw(SB),NOSPLIT|NOFRAME,$0-10
	MOVW port+0(FP), DX
	BYTE $0x66; BYTE $0xed  // IN AX, DX
	MOVW AX, ret+8(FP)
	RET

TEXT ·inl(SB),NOSPLIT|NOFRAME,$0-12
	MOVW port+0(FP), DX
	BYTE $0xed  // IN EAX, DX
	MOVL AX, ret+8(FP)
	RET

TEXT ·outw(SB),NOSPLIT|NOFRAME,$0-4
	MOVW port+0(FP), DX
	MOVW value+2(FP), AX
	BYTE $0x66; BYTE $0xef  // OUT DX, AX
	RET

TEXT ·readMSR(SB),NOSPLIT|NOFRAME,$0-16
	MOVL register+0(FP), CX
	RDMSR
	SHLQ $32, DX
	ORQ DX, AX
	MOVQ AX, ret+8(FP)
	RET

TEXT ·writeMSR(SB),NOSPLIT|NOFRAME,$0-16
	MOVL register+0(FP), CX
	MOVL value+8(FP), AX
	MOVL value+12(FP), DX
	WRMSR
	RET

// RDRAND, which can have to try again.
TEXT ·hardwareRandom(SB),NOSPLIT|NOFRAME,$0-9
	MOVB $0, ok+8(FP)
	MOVL $1, AX
	XORL CX, CX
	CPUID
	BTL $30, CX
	JCC none
	MOVL $100, CX
again:
	RDRANDQ AX
	JCS good
	DECL CX
	JNZ again
none:
	RET
good:
	MOVQ AX, value+0(FP)
	MOVB $1, ok+8(FP)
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

TEXT ·invalidateLocal(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ va+0(FP), AX
	INVLPG (AX)
	RET

TEXT ·enableCR4(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ CR4, AX
	ORQ bits+0(FP), AX
	MOVQ AX, CR4
	RET

// The arguments are INVPCID's descriptor. Type 0 is one address.
TEXT ·invalidateOther(SB),NOSPLIT|NOFRAME,$0-16
	XORL AX, AX
	LEAQ asid+0(FP), CX
	INVPCID (CX), AX
	RET

TEXT ·publishPage(SB),NOSPLIT|NOFRAME,$0
	MFENCE
	RET

TEXT ·zeroPages(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ addr+0(FP), DI
	MOVQ size+8(FP), CX
	SHRQ $3, CX
	XORQ AX, AX
	REP; STOSQ
	RET

// Let Roomette supply the guest's virtual 1 GHz RDTSC/RDTSCP clock.
TEXT ·trapCounter(SB),NOSPLIT|NOFRAME,$0-1
	MOVBLZX trap+0(FP), CX
	SHLQ $2, CX
	MOVQ CR4, AX
	ANDQ $-5, AX
	ORQ CX, AX
	MOVQ AX, CR4
	RET
