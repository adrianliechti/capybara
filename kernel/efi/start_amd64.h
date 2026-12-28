// What efi.c needs on x86-64: how it copies, where other CPUs start, and how it
// leaves the firmware.

// Another CPU starts at the first byte in real mode, on a page below 1 MiB.
// The GDT has the kernel's selectors, for this CPU too.
asm(".text\n.balign 8\n"
    "payload_offset: .quad 0x4341505942415241\n" // see cmd/efiimage
    "trampoline:\n"
    ".code16\n"
    "cli\ncld\n"
    "xorl %ebx, %ebx\n movw %cs, %bx\n movw %bx, %ds\n shll $4, %ebx\n"
    "lgdtl t_gdtptr-trampoline\n"
    "movl %cr0, %eax\n orl $1, %eax\n movl %eax, %cr0\n"
    "ljmpl *(t_protected_ptr-trampoline)\n"
    ".code32\n"
    "t_protected:\n"
    "movw $0x10, %ax\n movw %ax, %ds\n movw %ax, %es\n movw %ax, %ss\n"
    "movl $0x620, %eax\n movl %eax, %cr4\n"
    "movl $0x41ff0000, %eax\n movl %eax, %cr3\n" // TABLES
    "movl $0xc0000080, %ecx\n rdmsr\n orl $0x901, %eax\n wrmsr\n"
    "movl $0x80010033, %eax\n movl %eax, %cr0\n"
    "ljmpl *(t_long_ptr-trampoline)(%ebx)\n"
    ".code64\n"
    "t_long: fninit\n jmp *t_entry(%rip)\n"
    // The first CPU leaves the firmware here, with the page's address in RDI.
    "t_switch:\n"
    "lgdt t_gdtptr64(%rip)\n"
    "movl $0x41ff8000, %esp\n movl $0x41ff0000, %eax\n movq %rax, %cr3\n"
    "movl $0x620, %eax\n movq %rax, %cr4\n"
    "movl $0xc0000080, %ecx\n rdmsr\n orl $0x901, %eax\n wrmsr\n"
    "movl $0x80010033, %eax\n movq %rax, %cr0\n"
    "movw $0x10, %ax\n movw %ax, %ds\n movw %ax, %es\n movw %ax, %ss\n"
    "movw %ax, %fs\n movw %ax, %gs\n"
    "leaq t_long(%rip), %rax\n pushq $8\n pushq %rax\n lretq\n"
    ".balign 8\n"
    "t_gdt: .quad 0, 0x00af9b000000ffff, 0x00cf93000000ffff, 0x00cff3000000ffff\n"
    ".quad 0x00affb000000ffff, 0x00cf9b000000ffff\n"
    "t_gdtptr: .short 47\n .long t_gdt-trampoline\n .short 0\n"
    "t_gdtptr64: .short 47\n .quad t_gdt-trampoline\n .balign 4\n"
    "t_protected_ptr: .long t_protected-trampoline\n .short 0x28, 0\n"
    "t_long_ptr: .long t_long-trampoline\n .short 0x08, 0\n"
    ".balign 8\n"
    "t_entry: .quad 0\n"
    "t_end:\n");

#define ADDRESS(name) ({ u8 *p; asm("leaq " #name "(%%rip), %0" : "=r"(p)); p; })
#define OFFSET(name) (ADDRESS(name) - ADDRESS(trampoline))

static void copy(void *dst, const void *src, u64 n)
{
	u64 words = n >> 3; // an emulator takes as long for each as for a byte
	asm volatile("rep movsq" : "+D"(dst), "+S"(src), "+c"(words)::"memory");
	n &= 7;
	asm volatile("rep movsb" : "+D"(dst), "+S"(src), "+c"(n)::"memory");
}
static void zero(void *dst, u64 n)
{
	asm volatile("rep stosb" : "+D"(dst), "+c"(n) : "a"(0) : "memory");
}

// reserve takes the memory for the kernel, which can be there right away.
static const u16 *reserve(struct boot_services *bs, u64 limit, u64 end, u64 *shift)
{
	u64 at = RAM;
	return bs->allocate_pages(2, 2, (limit - RAM) >> 12, &at) ? u"the memory at 1 GiB is not free" : 0;
}

// prepare makes the page where other CPUs start, and the tables.
static const u16 *prepare(struct boot_services *bs, struct info *info, u64 entry, u64 shift)
{
	u64 low = 0x9ffff; // for code
	if (bs->allocate_pages(1, 1, 1, &low))
		return u"no memory below 640 KiB";
	info->trampoline = low;
	u8 *t = (u8 *)low;
	copy(t, ADDRESS(trampoline), OFFSET(t_end));
	*(u32 *)(t + OFFSET(t_gdtptr) + 2) += low;
	*(u64 *)(t + OFFSET(t_gdtptr64) + 2) += low;
	*(u32 *)(t + OFFSET(t_protected_ptr)) += low;
	*(u32 *)(t + OFFSET(t_long_ptr)) += low;
	*(u64 *)(t + OFFSET(t_entry)) = entry;

	// Identity map of 4 GiB, also for the other CPUs.
	u64 *tables = (void *)TABLES;
	tables[0] = TABLES + 0x1003;
	for (u64 i = 0; i < 4; i++)
		tables[512 + i] = TABLES + 0x2003 + (i << 12);
	for (u64 i = 0; i < 2048; i++)
		tables[1024 + i] = i << 21 | 0x83;
	return 0;
}

static void leave(struct info *info, u64 entry, u64 shift)
{
	asm volatile("cli");
	// This program can be above the 4 GiB that the new tables map.
	((void (*)(u64))((u8 *)(u64)info->trampoline + OFFSET(t_switch)))(info->trampoline);
}
