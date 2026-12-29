// What efi.c needs on ARM64. All CPUs enter the kernel at its physical
// address with the MMU off. The other CPUs start through the firmware (PSCI).

asm(".text\n.balign 8\n"
    "payload_offset: .quad 0x4341505942415241\n" // see cmd/efiimage
    // X0 is the physical entry. Write back the image [X1, X2) before
    // executing it without the firmware's caches and identity map.
    ".balign 64\n"
    "t_switch:\n"
    "msr daifset, #15\n"
    "mrs x11, ctr_el0\n ubfx x11, x11, #16, #4\n mov x12, #4\n lsl x12, x12, x11\n"
    "1: dc civac, x1\n add x1, x1, x12\n cmp x1, x2\n b.lo 1b\n"
    "dsb sy\n ic iallu\n dsb sy\n isb\n"
    "mrs x9, CurrentEL\n cmp x9, #8\n b.eq 2f\n"
    "mov x10, #0x0800\n movk x10, #0x30d0, lsl #16\n msr sctlr_el1, x10\n b 3f\n"
    "2: mov x10, #0x0830\n movk x10, #0x30c5, lsl #16\n msr sctlr_el2, x10\n"
    "3: isb\n br x0\n"
    ".balign 64\n"
    "t_end:\n");

#define ADDRESS(name) ({ u8 *p; asm("adr %0, " #name : "=r"(p)); p; })

static void copy(void *dst, const void *src, u64 n)
{
	u8 *to = dst;
	const u8 *from = src;
	u64 a, b;
	for (; n >= 16; n -= 16)
		asm volatile("ldp %2, %3, [%1], #16\n stp %2, %3, [%0], #16"
			     : "+r"(to), "+r"(from), "=&r"(a), "=&r"(b)::"memory");
	for (; n; n--)
		asm volatile("ldrb %w2, [%1], #1\n strb %w2, [%0], #1" : "+r"(to), "+r"(from), "=&r"(a)::"memory");
}
static void zero(void *dst, u64 n) // whole pages
{
	for (u8 *to = dst, *end = to + n; to < end;)
		asm volatile("stp xzr, xzr, [%0], #16" : "+r"(to)::"memory");
}

#include "start_arm64_ram.h"

static const u16 *reserve(struct boot_services *bs, u64 limit, u64 *shift)
{
	u64 size, key, step;
	u8 *map = memory_map(bs, &size, &key, &step);
	if (!map)
		return u"no memory map";
	u64 at = allocate_kernel(bs, map, size, step, limit - RAM);
	if (!at)
		return u"no contiguous RAM for the kernel and its programs";
	*shift = at - RAM;
	return 0;
}

// Before the ELF there are 128 KiB. Four pages suffice for the temporary
// translation on every CPU (kernelWindow in boot_arm64.s). It sees the
// first 32 MiB at both addresses while it turns the MMU on and jumps.
static void window(u64 base)
{
	u64 *root = (void *)base, *l1 = root + 512, *linked = l1 + 512;
	u64 *identity = base >> 30 == RAM >> 30 ? linked : linked + 512;
	root[0] = (u64)l1 | 3;
	l1[RAM >> 30] = (u64)linked | 3;
	l1[base >> 30] = (u64)identity | 3;
	for (u64 i = 0; i < (END - RAM) >> 21; i++)
		identity[(base >> 21 & 511) + i] = linked[i] = (base + (i << 21)) | 0xf05; // normal, non-global
}

// Keep the ACPI tables the kernel reads in its own memory. The firmware
// may have them outside the direct map. XSDT entries are unaligned.
static const u16 *prepare(struct boot_services *bs, struct info *info, u64 entry, u64 shift)
{
	if (shift)
		window(RAM + shift);
	const u32 apic = 0x43495041, mcfg = 0x4746434d;
	u32 *root = *(u32 **)(info->rsdp + 24);
	u64 at = TABLES + shift + 4096, header = TABLES + shift + 64;
	u32 *list = (void *)header;
	if (!root || root[1] < 36)
		return u"no ACPI tables";
	copy((void *)(TABLES + shift), (void *)info->rsdp, 36);
	*(u64 *)(TABLES + shift + 24) = header;
	copy(list, root, 36);
	list[1] = 36;
	for (u32 i = 36; i + 8 <= root[1]; i += 8) {
		u32 *half = (u32 *)((u8 *)root + i);
		u32 *table = (u32 *)(half[0] | (u64)half[1] << 32);
		if (!table || table[0] != apic && table[0] != mcfg)
			continue;
		if (at + table[1] > INFO + shift || list[1] > 4096 - 64 - 8)
			return u"the ACPI tables are too large";
		copy((void *)at, table, table[1]);
		u32 *item = (void *)((u8 *)list + list[1]);
		item[0] = at;
		item[1] = at >> 32;
		list[1] += 8;
		at = (at + table[1] + 15) & ~15ull;
	}
	info->rsdp = TABLES + shift;
	return 0;
}

static void leave(struct info *info, u64 entry, u64 shift)
{
	u8 *code = ADDRESS(t_switch);
	// The last instructions must also be in memory with the caches off.
	for (u8 *line = code; line < ADDRESS(t_end); line += 16)
		asm volatile("dc cvac, %0" :: "r"(line) : "memory");
	asm volatile("dsb sy" ::: "memory");
	((void (*)(u64, u64, u64))code)(entry + shift, RAM + shift, END + shift + info->guest_size);
}
