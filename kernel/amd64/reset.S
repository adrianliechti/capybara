// The QEMU microvm reset ROM. QEMU loads kernel.elf independently.
// This one section has no relocations. Keep the reset vector at ffff:0
// and the Go entry pointer in the last eight bytes of the 64 KiB image.
.text
.code16
rom:
    cli
    cld
    movw $0xf000, %ax
    movw %ax, %ds
    lgdt gdtptr-rom
    movl %cr0, %eax
    orl $1, %eax
    movl %eax, %cr0
    ljmpl $0x28, $(0xf0000+protected-rom)

.balign 8
gdt:
    .quad 0
    .quad 0x00af9b000000ffff  // 0x08 kernel 64-bit code
    .quad 0x00cf93000000ffff  // 0x10 kernel data
    .quad 0x00cff3000000ffff  // 0x18 user data
    .quad 0x00affb000000ffff  // 0x20 user 64-bit code
    .quad 0x00cf9b000000ffff  // 0x28 bootstrap 32-bit code
gdtptr:
    .short gdtptr-gdt-1
    .long 0xf0000+gdt-rom

.code32
protected:
    movw $0x10, %ax
    movw %ax, %ds
    movw %ax, %es
    movw %ax, %ss
    // Temporary identity map of 4 GiB with 2 MiB pages. The Go
    // kernel installs its own protected page tables before user mode.
    xorl %eax, %eax
    movl $0x1000, %edi
    movl $(6*1024), %ecx
    rep stosl
    movl $0x2003, 0x1000
    movl $0x3003, 0x2000
    movl $0x4003, 0x2008
    movl $0x5003, 0x2010
    movl $0x6003, 0x2018
    movl $0x3000, %edi
    movl $0x83, %eax
    movl $2048, %ecx
1:
    movl %eax, (%edi)
    addl $0x200000, %eax
    addl $8, %edi
    loop 1b
    movl $0x620, %eax         // PAE, OSFXSR, OSXMMEXCPT
    movl %eax, %cr4
    movl $0x1000, %eax
    movl %eax, %cr3
    movl $0xc0000080, %ecx    // EFER
    rdmsr
    orl $0x901, %eax          // long mode, NX, SYSCALL
    wrmsr
    movl $0x80010033, %eax    // paging, write protect, x87
    movl %eax, %cr0
    ljmpl $0x08, $(0xf0000+longmode-rom)

.code64
longmode:
    fninit
    // This virtual machine has no firmware to enable VMX. Configure
    // IA32_FEATURE_CONTROL only if VMX is exposed and the MSR is
    // unlocked. A physical PC boots through UEFI and never runs this ROM.
    movl $1, %eax
    cpuid
    testl $0x20, %ecx
    jz 2f
    movl $0x3a, %ecx
    rdmsr
    testl $1, %eax
    jnz 2f
    orl $5, %eax
    wrmsr
2:
    jmp *entry(%rip)

.org 0xfff0
.code16
    ljmp $0xf000, $0
.org 0xfff8
entry:
    .quad 0
