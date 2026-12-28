//go:build baremetal

#include "textflag.h"

TEXT ·x86CPUID(SB),NOSPLIT|NOFRAME,$0-24
	MOVL leaf+0(FP), AX
	MOVL subleaf+4(FP), CX
	CPUID
	MOVL AX, a+8(FP)
	MOVL BX, b+12(FP)
	MOVL CX, c+16(FP)
	MOVL DX, d+20(FP)
	RET

// VMRUN swaps RAX, RSP, RIP, RFLAGS, control registers and ES/CS/SS/DS.
// VMLOAD/VMSAVE also swap FS, GS, TR, LDTR and syscall MSRs. Never
// expose the kernel's Go TLS or SYSCALL entry point to guest software.
#define VMLOAD BYTE $0x0f; BYTE $0x01; BYTE $0xda
#define VMSAVE BYTE $0x0f; BYTE $0x01; BYTE $0xdb
#define VMRUN BYTE $0x0f; BYTE $0x01; BYTE $0xd8
#define CLGI BYTE $0x0f; BYTE $0x01; BYTE $0xdd
#define STGI BYTE $0x0f; BYTE $0x01; BYTE $0xdc
#define LOAD_GPRS \
	MOVQ 8(AX), BX; MOVQ 16(AX), CX; MOVQ 24(AX), DX; \
	MOVQ 32(AX), SI; MOVQ 40(AX), DI; MOVQ 56(AX), BP; \
	MOVQ 64(AX), R8; MOVQ 72(AX), R9; MOVQ 80(AX), R10; \
	MOVQ 88(AX), R11; MOVQ 96(AX), R12; MOVQ 104(AX), R13; \
	MOVQ 112(AX), R14; MOVQ 120(AX), R15
#define STORE_GPRS \
	MOVQ BX, 8(AX); MOVQ CX, 16(AX); MOVQ DX, 24(AX); \
	MOVQ SI, 32(AX); MOVQ DI, 40(AX); MOVQ BP, 56(AX); \
	MOVQ R8, 64(AX); MOVQ R9, 72(AX); MOVQ R10, 80(AX); \
	MOVQ R11, 88(AX); MOVQ R12, 96(AX); MOVQ R13, 104(AX); \
	MOVQ R14, 112(AX); MOVQ R15, 120(AX)
// XCR0 belongs to the host. Preserve the entire enabled vector state
// even if the guest enables OSXSAVE without checking CPUID first.
TEXT restoreGuestFP<>(SB),NOSPLIT|NOFRAME,$0
	CMPB ·useAVX(SB), $0
	JE restoreLegacy
	MOVL $7, AX
	XORL DX, DX
	XRSTOR64 (BX)
	RET
restoreLegacy:
	FXRSTOR64 (BX)
	RET

TEXT saveGuestFP<>(SB),NOSPLIT|NOFRAME,$0
	CMPB ·useAVX(SB), $0
	JE saveLegacy
	MOVL $7, AX
	XORL DX, DX
	XSAVE64 (BX)
	VZEROUPPER
	JMP reset
saveLegacy:
	FXSAVE64 (BX)
reset:
	BYTE $0xdb; BYTE $0xe3
	LDMXCSR defaultMXCSR<>(SB)
	XORPS X15, X15
	RET

DATA defaultMXCSR<>+0(SB)/4, $0x1f80
GLOBL defaultMXCSR<>(SB), RODATA, $4

TEXT ·runSVM(SB),NOSPLIT,$16-24
	MOVQ R14, 0(SP)
	MOVQ BP, 8(SP)
	MOVQ fx+16(FP), BX
	CALL restoreGuestFP<>(SB)
	CLGI
	MOVQ vmcb+0(FP), AX
	ADDQ $4096, AX
	VMSAVE
	MOVQ vmcb+0(FP), AX
	VMLOAD
	MOVQ regs+8(FP), AX
	LOAD_GPRS
	MOVQ vmcb+0(FP), AX
	// V_INTR_MASKING uses the host's IF for physical interrupts.
	STI
	VMRUN
	CLI
	MOVQ vmcb+0(FP), AX
	VMSAVE
	ADDQ $4096, AX
	VMLOAD
	STGI
	MOVQ regs+8(FP), AX
	STORE_GPRS
	MOVQ 8(SP), BP
	MOVQ 0(SP), R14
	MOVQ fx+16(FP), BX
	CALL saveGuestFP<>(SB)
	// Service the physical IRQ after restoring the host's IDT and stack.
	STI
	BYTE $0x90
	CLI
	RET

// Intel VMX. VM instructions report failure via CF or ZF. The VMCS
// operands, including all host addresses, come only from the kernel.
#define VMWRITE BYTE $0x0f; BYTE $0x79; BYTE $0xc1 // field AX, value CX

TEXT ·vmxCRs(SB),NOSPLIT|NOFRAME,$0-24
	MOVQ CR0, AX
	MOVQ AX, cr0+0(FP)
	MOVQ CR3, AX
	MOVQ AX, cr3+8(FP)
	MOVQ CR4, AX
	MOVQ AX, cr4+16(FP)
	RET

TEXT ·vmxOn(SB),NOSPLIT|NOFRAME,$0-9
	MOVQ CR4, BX
	MOVQ BX, CX
	ORQ $8192, CX
	MOVQ CX, CR4
	LEAQ addr+0(FP), AX
	BYTE $0xf3; BYTE $0x0f; BYTE $0xc7; BYTE $0x30 // VMXON (AX)
	SETHI ok+8(FP)
	JHI enabled
	MOVQ BX, CR4
enabled:
	RET

TEXT ·vmxClear(SB),NOSPLIT|NOFRAME,$0-9
	LEAQ addr+0(FP), AX
	BYTE $0x66; BYTE $0x0f; BYTE $0xc7; BYTE $0x30 // VMCLEAR (AX)
	SETHI ok+8(FP)
	RET

TEXT ·vmxLoad(SB),NOSPLIT|NOFRAME,$0-9
	LEAQ addr+0(FP), AX
	BYTE $0x0f; BYTE $0xc7; BYTE $0x30 // VMPTRLD (AX)
	SETHI ok+8(FP)
	RET

TEXT ·vmxFlush(SB),NOSPLIT|NOFRAME,$0-25
	MOVQ kind+0(FP), AX
	LEAQ ept+8(FP), CX
	BYTE $0x66; BYTE $0x0f; BYTE $0x38; BYTE $0x80; BYTE $0x01 // INVEPT
	SETHI ok+24(FP)
	RET

TEXT ·vmxWrite(SB),NOSPLIT|NOFRAME,$0-17
	MOVQ field+0(FP), AX
	MOVQ value+8(FP), CX
	VMWRITE
	SETHI ok+16(FP)
	RET

TEXT ·vmxRead(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ field+0(FP), AX
	XORL CX, CX
	BYTE $0x0f; BYTE $0x78; BYTE $0xc1 // VMREAD field AX, value CX
	MOVQ CX, ret+8(FP)
	RET

// Enter through a CALL so a successful VM exit and a failed VM entry
// return to exactly the same stack and continuation. CR2 and general
// registers other than RSP are not part of the VMCS.
TEXT ·runVMX(SB),NOSPLIT,$48-33
	MOVQ BP, 0(SP)
	MOVQ R14, 8(SP)
	MOVQ regs+0(FP), AX
	MOVQ AX, 16(SP)
	MOVQ $1, 24(SP)
	MOVQ resume+24(FP), AX
	MOVQ AX, 32(SP)
	MOVQ CR2, AX
	MOVQ AX, 40(SP)
	MOVQ cr2+16(FP), BX
	MOVQ (BX), AX
	MOVQ AX, CR2
	MOVQ fx+8(FP), BX
	CALL restoreGuestFP<>(SB)
	CALL vmxEnter<>(SB)
	MOVQ AX, 32(SP)
	MOVQ 16(SP), AX
	STORE_GPRS
	MOVQ 32(SP), CX
	MOVQ CX, (AX)
	MOVQ 0(SP), BP
	MOVQ 8(SP), R14
	MOVQ cr2+16(FP), BX
	MOVQ CR2, AX
	MOVQ AX, (BX)
	MOVQ 40(SP), AX
	MOVQ AX, CR2
	MOVQ fx+8(FP), BX
	CALL saveGuestFP<>(SB)
	MOVB 24(SP), AX
	MOVB AX, ok+32(FP)
	STI
	BYTE $0x90
	CLI
	RET

TEXT vmxEnter<>(SB),NOSPLIT|NOFRAME,$0
	MOVQ $0x6c16, AX
	MOVQ 0(SP), CX
	VMWRITE
	JLS failed
	MOVQ $0x6c14, AX
	LEAQ 8(SP), CX
	VMWRITE
	JLS failed
	MOVQ 24(SP), AX
	LOAD_GPRS
	CMPQ 40(SP), $0
	MOVQ (AX), AX
	JNE resume
	BYTE $0x0f; BYTE $0x01; BYTE $0xc2 // VMLAUNCH
	JMP failed
resume:
	BYTE $0x0f; BYTE $0x01; BYTE $0xc3 // VMRESUME
failed:
	MOVQ $0, 32(SP)
	RET
