//go:build baremetal

#include "textflag.h"

TEXT ·loadTables(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ gdtr+0(FP), AX
	LGDT (AX)
	MOVQ idtr+8(FP), AX
	LIDT (AX)
	MOVW $0x28, DX
	LTR DX
	RET

TEXT ·initXState(SB),NOSPLIT|NOFRAME,$0-4
	MOVL $1, AX
	CPUID
	MOVL CX, ret+0(FP) // leaf 1 features, including PCLMULQDQ
	ANDL $0x14000000, CX
	CMPL CX, $0x14000000
	JNE noAVX
	MOVQ CR4, AX
	ORQ $0x40000, AX
	MOVQ AX, CR4
	XORL CX, CX
	XORL DX, DX
	MOVL $7, AX
	XSETBV
	MOVB $1, ·useAVX(SB)
noAVX:
	RET

TEXT ·setSyscall(SB),NOSPLIT|NOFRAME,$0
	// STAR selects kernel CS 8, SS 16, and user CS 0x23, SS 0x1b for SYSRET:
	// 16 and 8 more than what it has. An AMD CPU takes the privilege level of
	// SS from there, too, and IRETQ wants it to be 3.
	MOVL $0xc0000081, CX
	XORL AX, AX
	MOVL $0x00130008, DX
	WRMSR
	INCL CX
	LEAQ userCall<>(SB), AX
	XORL DX, DX
	WRMSR
	// FMASK clears TF, IF, DF, NT and AC on kernel entry.
	MOVL $0xc0000084, CX
	MOVL $0x44700, AX
	WRMSR
	RET

#define INSTALL(name, off) LEAQ name<>(SB), BX; MOVQ BX, off(AX)
TEXT ·handlers(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ vectors+0(FP), AX
	INSTALL(divide, 0)
	INSTALL(debugTrap, 8)
	INSTALL(nmi, 16)
	INSTALL(breakpoint, 24)
	INSTALL(overflow, 32)
	INSTALL(bounds, 40)
	INSTALL(badOpcode, 48)
	INSTALL(noDevice, 56)
	INSTALL(doubleFault, 64)
	INSTALL(badTSS, 80)
	INSTALL(segment, 88)
	INSTALL(stackFault, 96)
	INSTALL(protection, 104)
	INSTALL(pageFault, 112)
	INSTALL(fpuTrap, 128)
	INSTALL(alignFault, 136)
	INSTALL(machineCheck, 144)
	INSTALL(simdTrap, 152)
	INSTALL(timer, 256)
	INSTALL(serial, 264)
	INSTALL(network, 272)
	INSTALL(kicked, 280)
	INSTALL(spurious, 376)
	RET

// Normalize all entries to vector, error, RIP, CS, flags, RSP, SS.
#define NOERR(name, n) TEXT name<>(SB),NOSPLIT|NOFRAME,$0; SUBQ $16, SP; MOVQ $n, 0(SP); MOVQ $0, 8(SP); JMP trap<>(SB)
#define ERR(name, n) TEXT name<>(SB),NOSPLIT|NOFRAME,$0; SUBQ $8, SP; MOVQ $n, 0(SP); JMP trap<>(SB)
NOERR(divide, 0)
NOERR(debugTrap, 1)
NOERR(nmi, 2)
NOERR(breakpoint, 3)
NOERR(overflow, 4)
NOERR(bounds, 5)
NOERR(badOpcode, 6)
NOERR(noDevice, 7)
ERR(doubleFault, 8)
ERR(badTSS, 10)
ERR(segment, 11)
ERR(stackFault, 12)
ERR(protection, 13)
ERR(pageFault, 14)
NOERR(fpuTrap, 16)
ERR(alignFault, 17)
NOERR(machineCheck, 18)
NOERR(simdTrap, 19)
NOERR(timer, 32)
NOERR(serial, 33)
NOERR(network, 34)
NOERR(kicked, 35)

// The local APIC lost an interrupt between two priorities. It takes no EOI.
TEXT spurious<>(SB),NOSPLIT|NOFRAME,$0
	IRETQ

// SYSCALL keeps user RSP. Interrupts are masked until IRETQ. Only the
// kernel's own stack is used for the simulated hardware frame.
// Offsets in processor, which is where the stack begins.
#define CPU(reg) MOVQ SP, reg; ANDQ $~0x1fffff, reg
#define cpuTLS 40
#define cpuIRQs 48
#define cpuUserSP 56
#define cpuRSP0 68
// Offsets in registers.
#define clockNow 1112
#define clockAt 1120
#define clockScale 1128
#define clockReads 1136
DATA mxcsr<>+0(SB)/4, $0x1f80
GLOBL mxcsr<>(SB), RODATA, $4

TEXT userCall<>(SB),NOSPLIT|NOFRAME,$0
	SWAPGS
	MOVQ SP, cpuUserSP(GS)
	MOVQ cpuRSP0(GS), SP
	SUBQ $56, SP
	MOVQ $256, 0(SP)
	MOVQ $0, 8(SP)
	MOVQ CX, 16(SP)
	MOVQ $0x23, 24(SP)
	MOVQ R11, 32(SP)
	MOVQ AX, -8(SP)
	MOVQ cpuUserSP(GS), AX
	MOVQ AX, 40(SP)
	MOVQ $0x1b, 48(SP)
	MOVQ -8(SP), AX
	SWAPGS
	JMP trap<>(SB)

TEXT trap<>(SB),NOSPLIT|NOFRAME,$0
	CLD
	MOVQ AX, -8(SP) // nothing interrupts the kernel here
	TESTB $3, 24(SP)
	JNZ fromUser
	MOVQ 0(SP), AX
	SUBQ $32, AX
	JCS fatal
	// An interrupt woke the kernel's STI/HLT pair. Record and complete it.
	MOVQ BX, -16(SP)
	CPU(BX)
	BTSL AX, cpuIRQs(BX)
	MOVQ $0xffff8000fee000b0, AX
	MOVL $0, (AX)
	MOVQ -16(SP), BX
	MOVQ -8(SP), AX
	ADDQ $16, SP
	IRETQ
fatal:
	// What is not there reads as zero, see probeMSR and readCounter. Both
	// instructions have two bytes.
	LEAQ probed<>(SB), AX
	CMPQ AX, 16(SP)
	JEQ skip
	LEAQ fetch<>(SB), AX
	CMPQ AX, 16(SP)
	JNE broken
skip:
	ADDQ $2, 16(SP)
	XORL AX, AX
	XORL DX, DX
	ADDQ $16, SP
	IRETQ
broken:
	MOVQ 0(SP), AX
	MOVQ 16(SP), BX
	MOVQ CR2, CX
	MOVQ 8(SP), DX
	// The runtime's checks end in UD2, which their caller's address precedes.
	MOVQ BP, SI
	CMPQ AX, $6
	JNE frames
	MOVQ 40(SP), DI
	MOVQ 0(DI), DI
	MOVQ BP, -16(SP)
	MOVQ DI, -8(SP)
	LEAQ -16(SP), SI
frames:
	// Go on below the frames of the callers, for printCalls. If the stack is
	// used up, start at its top.
	CPU(R14)
	MOVQ SP, DI
	SUBQ R14, DI
	CMPQ DI, $0x10000
	JHI room
	LEAQ 0x200000(R14), SP
room:
	SUBQ $64, SP
	ANDQ $~15, SP
	MOVQ AX, 0(SP)
	MOVQ BX, 8(SP)
	MOVQ CX, 16(SP)
	MOVQ DX, 24(SP)
	MOVQ SI, 32(SP)
	XORPS X15, X15
	CALL ·fault(SB)
	UD2
	// A Linux application's RDTSC or RDTSCP faults (CR4.TSD). Answer with its
	// own clock and return to it with all other registers as they were. Reads
	// are frequent, and saving the thread for Go takes much longer. It is
	// clock.nanoseconds of the ticks since the entry. AX is at 24(SP).
readCounter:
	SUBQ $32, SP
	MOVQ BX, 0(SP)
	MOVQ CX, 8(SP)
	MOVQ DX, 16(SP)
	CPU(BX)
	MOVQ cpuRSP0(BX), BX
	MOVQ 0(BX), BX
	CMPQ clockScale(BX), $0
	JEQ other
	CMPQ 40(SP), $0 // the error code
	JNE other
	MOVQ 48(SP), AX
	MOVL AX, CX
	ANDL $0xfff, CX
	CMPL CX, $0xffc // the next page may be missing
	JHI other
	CALL fetch<>(SB)
	MOVQ 8(SP), CX
	CMPW AX, $0x310f // RDTSC
	JEQ short
	ANDL $0xffffff, AX
	CMPL AX, $0xf9010f // RDTSCP, which also has the number of the CPU
	JNE other
	XORL CX, CX
	INCQ 48(SP)
short:
	ADDQ $2, 48(SP)
	LFENCE
	RDTSC
	SHLQ $32, DX
	ORQ DX, AX
	SUBQ clockAt(BX), AX
	MULQ clockScale(BX)
	SHRQ $32, DX, AX
	ADDQ clockNow(BX), AX
	INCQ clockReads(BX)
	MOVQ AX, DX
	SHRQ $32, DX
	MOVL AX, AX
	MOVQ 0(SP), BX
	ADDQ $48, SP
	IRETQ
other:
	MOVQ 0(SP), BX
	MOVQ 8(SP), CX
	MOVQ 16(SP), DX
	ADDQ $32, SP
	JMP save
fromUser:
	CMPQ 0(SP), $13
	JEQ readCounter
save:
	CPU(AX)
	MOVQ cpuRSP0(AX), AX
	MOVQ 0(AX), AX
	MOVQ DI, 0(AX)
	MOVQ SI, 8(AX)
	MOVQ DX, 16(AX)
	MOVQ R10, 24(AX)
	MOVQ R8, 32(AX)
	MOVQ R9, 40(AX)
	MOVQ BX, 48(AX)
	MOVQ CX, 56(AX)
	MOVQ -8(SP), BX
	MOVQ BX, 64(AX)
	MOVQ R11, 72(AX)
	MOVQ R12, 80(AX)
	MOVQ R13, 88(AX)
	MOVQ R14, 96(AX)
	MOVQ R15, 104(AX)
	MOVQ BP, 112(AX)
	MOVQ 40(SP), BX
	MOVQ BX, 120(AX)
	MOVQ 16(SP), BX
	MOVQ BX, 128(AX)
	MOVQ 32(SP), BX
	MOVQ BX, 136(AX)
	MOVQ 0(SP), BX
	MOVQ BX, 160(AX)
	MOVQ CR2, CX
	MOVQ CX, 168(AX)
	// Vectors 32 to 63 are interrupts, which finishIRQ completes.
	XORL CX, CX
	SUBQ $32, BX
	CMPQ BX, $32
	SETCS CL
	MOVQ CX, 176(AX)
	JCC synchronous
	CPU(CX)
	BTSL BX, cpuIRQs(CX)
synchronous:
	MOVQ 8(SP), BX
	MOVQ BX, 184(AX)
	CMPB ·useFSBASE(SB), $0
	JE ownBases
	// A program can have set these itself.
	RDFSBASEQ BX
	MOVQ BX, 144(AX)
	RDGSBASEQ BX
	MOVQ BX, 152(AX)
ownBases:
	CPU(BX)
	MOVQ cpuRSP0(BX), SP
	MOVQ 8(SP), BX
	CMPB ·useAVX(SB), $0
	JE fxSave
	// Go keeps nothing in vector registers across a system call. For the one
	// that runs a Linux application, which is frequent, they count as unused:
	// all but MXCSR come back in their initial state.
	MOVQ 0(SP), AX
	CMPQ 64(AX), $0x4342 // sysShadow
	JNE xSave
	CMPQ 0(AX), $2 // shadowRun
	JNE xSave
	CMPQ 160(AX), $256
	JNE xSave
	CMPQ clockScale(AX), $0 // the application itself, with a call of its own
	JNE xSave
	STMXCSR 24(BX)
	MOVQ $0, 512(BX) // XSTATE_BV
	VZEROUPPER
	JMP saved
xSave:
	MOVL $7, AX
	XORL DX, DX
	XSAVE64 (BX)
	VZEROUPPER
	JMP saved
fxSave:
	FXSAVE64 (BX)
saved:
	LDMXCSR mxcsr<>(SB) // the kernel has no x87 code
	XORPS X15, X15
	// Go's ABI0 wrappers reload g from FS:-8.
	CPU(AX)
	ADDQ $cpuTLS, AX
	CMPB ·useFSBASE(SB), $0
	JE slowTLS
	WRFSBASEQ AX
	MOVQ 0(SP), BX
	CMPQ 152(BX), $0
	JEQ zeroGS
	XORL AX, AX
	WRGSBASEQ AX
	JMP zeroGS
slowTLS:
	MOVL $0xc0000100, CX
	MOVQ AX, DX
	SHRQ $32, DX
	WRMSR
	MOVQ 0(SP), BX
	CMPQ 152(BX), $0
	JEQ zeroGS
	INCL CX
	XORL AX, AX
	XORL DX, DX
	WRMSR
zeroGS:
	MOVQ 16(SP), R14
	MOVQ 24(SP), BP
	ADDQ $32, SP
	RET

TEXT ·enterX86(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ state+0(FP), BX
	MOVQ fx+8(FP), DI
	SUBQ $32, SP
	MOVQ BX, 0(SP)
	MOVQ DI, 8(SP)
	MOVQ R14, 16(SP)
	MOVQ BP, 24(SP)
	CPU(AX)
	MOVQ SP, cpuRSP0(AX)
	CMPB ·useFSBASE(SB), $0
	JE slowBases
	MOVQ 144(BX), AX
	WRFSBASEQ AX
	MOVQ 152(BX), AX
	TESTQ AX, AX
	JEQ sameGS
	WRGSBASEQ AX
	JMP sameGS
slowBases:
	MOVL $0xc0000100, CX
	MOVQ 144(BX), AX
	MOVQ AX, DX
	SHRQ $32, DX
	WRMSR
	// The base of GS is zero in the kernel and in almost all programs, which
	// cannot set another themselves. Writing it takes long.
	MOVQ 152(BX), AX
	TESTQ AX, AX
	JEQ sameGS
	INCL CX
	MOVQ AX, DX
	SHRQ $32, DX
	WRMSR
sameGS:
	CMPB ·useAVX(SB), $0
	JE fxRestore
	MOVL $7, AX
	XORL DX, DX
	XRSTOR64 (DI)
	JMP restored
fxRestore:
	FXRSTOR64 (DI)
restored:
	// SYSCALL left RIP in RCX and the flags in R11. Where they are still the
	// same, SYSRET does what IRETQ does, in less time. enter has checked that
	// RIP is canonical.
	MOVQ 128(BX), CX
	CMPQ CX, 56(BX)
	JNE slowReturn
	MOVQ 136(BX), R11
	CMPQ R11, 72(BX)
	JNE slowReturn
	TESTL $0x10100, R11 // TF and RF
	JNE slowReturn
	MOVQ 0(BX), DI
	MOVQ 8(BX), SI
	MOVQ 16(BX), DX
	MOVQ 24(BX), R10
	MOVQ 32(BX), R8
	MOVQ 40(BX), R9
	MOVQ 64(BX), AX
	MOVQ 80(BX), R12
	MOVQ 88(BX), R13
	MOVQ 96(BX), R14
	MOVQ 104(BX), R15
	MOVQ 112(BX), BP
	MOVQ 120(BX), SP
	MOVQ 48(BX), BX
	BYTE $0x48; SYSRET
slowReturn:
	SUBQ $40, SP
	MOVQ 128(BX), AX
	MOVQ AX, 0(SP)
	MOVQ $0x23, 8(SP)
	MOVQ 136(BX), AX
	MOVQ AX, 16(SP)
	MOVQ 120(BX), AX
	MOVQ AX, 24(SP)
	MOVQ $0x1b, 32(SP)
	MOVQ 0(BX), DI
	MOVQ 8(BX), SI
	MOVQ 16(BX), DX
	MOVQ 24(BX), R10
	MOVQ 32(BX), R8
	MOVQ 40(BX), R9
	MOVQ 56(BX), CX
	MOVQ 64(BX), AX
	MOVQ 72(BX), R11
	MOVQ 80(BX), R12
	MOVQ 88(BX), R13
	MOVQ 96(BX), R14
	MOVQ 104(BX), R15
	MOVQ 112(BX), BP
	MOVQ 48(BX), BX
	IRETQ

// fetch reads code of a Linux application, whose page another CPU can take
// away meanwhile. It is zero then.
TEXT fetch<>(SB),NOSPLIT|NOFRAME,$0
	MOVL (AX), AX
	RET

TEXT probed<>(SB),NOSPLIT|NOFRAME,$0
	RDMSR
	RET

// probeMSR is readMSR for a register that the CPU may not have, which reads
// as zero.
TEXT ·probeMSR(SB),NOSPLIT|NOFRAME,$0-16
	MOVL register+0(FP), CX
	CALL probed<>(SB)
	SHLQ $32, DX
	ORQ DX, AX
	MOVQ AX, ret+8(FP)
	RET

// The guest's frame has 64-byte vector slots. An XSAVE image splits the
// halves of a YMM register. A CPU without AVX ignores the upper ones here
// and leaves them unchanged in the frame.
#define LOAD(n) MOVOU (64*n)(SI), X0; MOVOU (64*n+16)(SI), X1; MOVOU X0, (160+16*n)(DI); MOVOU X1, (576+16*n)(DI)
#define SAVE(n) MOVOU (160+16*n)(DI), X0; MOVOU (576+16*n)(DI), X1; MOVOU X0, (64*n)(SI); MOVOU X1, (64*n+16)(SI)
#define ALL(op) op(0); op(1); op(2); op(3); op(4); op(5); op(6); op(7); op(8); op(9); op(10); op(11); op(12); op(13); op(14); op(15)

TEXT ·loadVectors(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ image+0(FP), DI
	MOVQ zmm+8(FP), SI
	ALL(LOAD)
	RET

TEXT ·saveVectors(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ image+0(FP), DI
	MOVQ zmm+8(FP), SI
	ALL(SAVE)
	RET
