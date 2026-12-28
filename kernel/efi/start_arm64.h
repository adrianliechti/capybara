// What efi.c needs on ARM64: how it copies, and how it leaves the firmware.
// Other CPUs start through the firmware (PSCI).

asm(".text\n.balign 8\n"
    "payload_offset: .quad 0x4341505942415241\n" // see cmd/efiimage
    // The kernel starts with the MMU and the caches off, at the exception level
    // of the firmware. X0 is its entry, and X1 what to add to an address up to
    // X2 to find what belongs there. This runs behind that.
    ".balign 64\n"
    "t_switch:\n"
    "msr daifset, #15\n"
    "mrs x9, CurrentEL\n cmp x9, #8\n b.eq 1f\n"
    "mov x10, #0x0800\n movk x10, #0x30d0, lsl #16\n msr sctlr_el1, x10\n b 2f\n"
    "1: mov x10, #0x0830\n movk x10, #0x30c5, lsl #16\n msr sctlr_el2, x10\n"
    "2: isb\n"
    "mrs x11, ctr_el0\n ubfx x11, x11, #16, #4\n mov x12, #4\n lsl x12, x12, x11\n"
    // From here on nothing gets into the caches any more. What they still have
    // must be in memory, and must not get there later.
    "mov x3, #0x40000000\n"
    "3: add x4, x3, x1\n dc civac, x4\n dc civac, x3\n add x3, x3, x12\n cmp x3, x2\n b.lo 3b\n"
    "dsb sy\n"
    "mov x3, #0x40000000\n mov x7, #0x40300000\n mov x8, #0x40400000\n"
    "4: cmp x3, x7\n csel x3, x8, x3, eq\n" // from CRASH to CRASH_END
    "add x4, x3, x1\n"
    "ldp x5, x6, [x4]\n stp x5, x6, [x3]\n ldp x5, x6, [x4, #16]\n stp x5, x6, [x3, #16]\n"
    "add x3, x3, #32\n cmp x3, x2\n b.lo 4b\n"
    "dsb sy\n ic iallu\n dsb sy\n isb\n"
    "br x0\n"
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

// reserve finds a place for what goes to the start of memory. The firmware has
// programs of its own there, but only until it is gone. That includes its
// runtime services (types 5 and 6), which the kernel does not use, and ACPI's
// memory (9 and 10), see prepare.
static const u16 *reserve(struct boot_services *bs, u64 limit, u64 end, u64 *shift)
{
	u64 size, key, step, pages = (end - RAM + 0x1fff) >> 12, next = RAM; // and a page for t_switch
	u8 *map = memory_map(bs, &size, &key, &step);
	if (!map)
		return u"no memory map";
	for (int more = 1; more;) { // the map has no order
		more = 0;
		for (u64 i = 0; i < size; i += step) {
			struct descriptor *d = (void *)(map + i);
			if ((usable(d->type) || d->type == 5 || d->type == 6 || d->type == 9 || d->type == 10) && d->start <= next && next < d->start + (d->pages << 12)) {
				next = d->start + (d->pages << 12);
				more = 1;
			}
		}
	}
	if (next < limit)
		return u"the firmware keeps memory that the kernel needs";
	for (u64 i = 0; i < size; i += step) {
		struct descriptor *d = (void *)(map + i);
		u64 at = d->start < limit ? limit : d->start;
		// As code, since t_switch runs there with the firmware's page tables.
		if (d->type == 7 && at + (pages << 12) <= d->start + (d->pages << 12) &&
		    !bs->allocate_pages(2, 1, pages, &at)) {
			*shift = at - RAM;
			return 0;
		}
	}
	return u"not enough memory";
}

// prepare copies the tables that the kernel reads to TABLES, since the firmware
// can have them where the kernel goes: the root, and those with these names.
static const u16 *prepare(struct boot_services *bs, struct info *info, u64 entry, u64 shift)
{
	const u32 apic = 0x43495041, mcfg = 0x4746434d;
	u32 *root = *(u32 **)(info->rsdp + 24);
	u64 at = TABLES + 4096, header = TABLES + 64;
	u32 *list = (void *)(header + shift);
	if (!root || root[1] < 36)
		return u"no ACPI tables";
	copy((void *)(TABLES + shift), (void *)info->rsdp, 36);
	*(u64 *)(TABLES + shift + 24) = header;
	copy(list, root, 36);
	list[1] = 36;
	for (u32 i = 36; i + 8 <= root[1]; i += 8) {
		u32 *half = (u32 *)((u8 *)root + i); // it is not aligned
		u32 *table = (u32 *)(half[0] | (u64)half[1] << 32);
		if (!table || table[0] != apic && table[0] != mcfg)
			continue;
		if (at + table[1] > INFO || list[1] > 4096 - 64 - 8)
			return u"the ACPI tables are too large";
		copy((void *)(at + shift), table, table[1]);
		*(u32 *)((u8 *)list + list[1]) = at; // below 4 GiB
		list[1] += 8;
		at += table[1] + 15 & ~15ull;
	}
	info->rsdp = TABLES;
	return 0;
}

static void leave(struct info *info, u64 entry, u64 shift)
{
	u64 end = (END + info->guest_size + 0xfff) & ~0xfffull;
	u8 *code = (u8 *)(end + shift), *from = ADDRESS(t_switch);
	copy(code, from, ADDRESS(t_end) - from);
	// It fetches itself from memory once the caches are off.
	for (u8 *line = code; line < code + 4096; line += 16)
		asm volatile("dc cvac, %0\n dsb ish\n ic ivau, %0" :: "r"(line));
	asm volatile("dsb sy\n isb");
	((void (*)(u64, u64, u64))code)(entry, shift, end);
}
