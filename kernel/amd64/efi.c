// The UEFI program that starts Capybara on a PC. cmd/efiimage puts it into a
// PE file together with the kernel and the network utility. It has no
// writable data of its own.
typedef unsigned char u8;
typedef unsigned short u16;
typedef unsigned int u32;
typedef unsigned long long u64;
#define EFI __attribute__((ms_abi))

struct table { u64 signature; u32 revision, size, crc, reserved; };
struct output { void *reset; u64 (EFI *print)(struct output *, const u16 *); };
struct boot_services {
	struct table header;
	void *raise_tpl, *restore_tpl;
	u64 (EFI *allocate_pages)(u32 kind, u32 type, u64 pages, u64 *address);
	void *free_pages;
	u64 (EFI *get_memory_map)(u64 *size, void *map, u64 *key, u64 *entry_size, u32 *version);
	u64 (EFI *allocate_pool)(u32 type, u64 size, void **buffer);
	void *skipped[20];
	u64 (EFI *exit_boot_services)(void *image, u64 key);
	void *next_count;
	u64 (EFI *stall)(u64 us);
	u64 (EFI *set_watchdog)(u64 seconds, u64 code, u64 size, void *data);
};
struct config { u64 guid[2]; u64 address; };
struct system_table {
	struct table header;
	void *vendor;
	u64 revision;
	void *in_handle, *in, *out_handle;
	struct output *out;
	void *err_handle, *err, *runtime;
	struct boot_services *boot;
	u64 count;
	struct config *config;
};
struct descriptor { u32 type, pad; u64 start, virtual, pages, attributes; };

// Written by cmd/efiimage. Offsets are from the start of this header.
struct payload {
	u64 entry, tool, tool_size, segments;
	struct { u64 address, offset, size, memory; } segment[8];
};

// Keep these in sync with kernel/memory.go and kernel/pc_amd64.go.
enum {
	RAM = 0x40000000, TOOL = 0x41000000, TABLES = 0x41ff0000,
	INFO = 0x41fff000, END = 0x42000000, MAX_REGIONS = 240,
	CRASH = 0x40300000, CRASH_END = 0x40400000, // see freeTables in kernel/mmu.go
};
struct info {
	u32 guest_size, mode, tool_size, gic, shadow, ram, cpus, platform;
	u64 rsdp;
	u32 trampoline, regions;
	u64 reserved[2];
	struct { u64 start, end; } region[MAX_REGIONS];
	struct { u64 address; u32 width, height, pitch, swapped; } screen;
};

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
	asm volatile("rep movsb" : "+D"(dst), "+S"(src), "+c"(n)::"memory");
}
static void zero(void *dst, u64 n)
{
	asm volatile("rep stosb" : "+D"(dst), "+c"(n) : "a"(0) : "memory");
}

static u64 fail(struct system_table *st, const u16 *text)
{
	st->out->print(st->out, u"Capybara: ");
	st->out->print(st->out, text);
	st->out->print(st->out, u"\r\n");
	st->boot->stall(5000000);
	return 1ull << 63 | 1;
}

static int usable(u32 type)
{
	// Loader and boot services code and data, and conventional memory.
	return type >= 1 && type <= 4 || type == 7;
}

// The firmware's graphics, whose memory the kernel goes on to use.
struct graphics {
	void *query, *set, *blt;
	struct {
		u32 count, number;
		struct { u32 version, width, height, format, masks[4], stride; } *mode;
		u64 size, address;
	} *now;
};

static void find_screen(struct boot_services *bs, struct info *info)
{
	static const u64 graphics[2] = { 0x4a3823dc9042a9de, 0x6a5180d0de7afb96 };
	static const u64 console[2] = { 0x11d4d551d3b36f2c, 0x4dc13f279000469a };
	u64 (EFI *locate)(u32 how, const u64 *guid, void *key, u64 *count, void ***handles) = *(void **)((u8 *)bs + 312);
	u64 (EFI *handle)(void *handle, const u64 *guid, void **interface) = *(void **)((u8 *)bs + 152);
	u64 count, chosen = 0;
	void **handles, *any;
	struct graphics *g;

	if (locate(2, graphics, 0, &count, &handles))
		return;
	// With several, take one that shows the firmware's own text. One without
	// memory or with other colors than these is of no use.
	for (u64 i = 0; i < count && !chosen; i++) {
		if (handle(handles[i], graphics, (void **)&g) || !g->now || !g->now->mode ||
		    !g->now->address || g->now->mode->format > 1)
			continue;
		chosen = !handle(handles[i], console, &any);
		if (info->screen.address && !chosen)
			continue;
		info->screen.address = g->now->address;
		info->screen.width = g->now->mode->width;
		info->screen.height = g->now->mode->height;
		info->screen.pitch = g->now->mode->stride * 4;
		info->screen.swapped = !g->now->mode->format;
	}
}

__attribute__((section(".text.start"))) u64 EFI start(void *image, struct system_table *st)
{
	struct boot_services *bs = st->boot;
	u8 *field = ADDRESS(payload_offset);
	struct payload *p = (void *)(field + *(u64 *)field);
	bs->set_watchdog(0, 0, 0, 0);

	u64 at = RAM;
	if (bs->allocate_pages(2, 2, (END - RAM) >> 12, &at))
		return fail(st, u"the memory at 1 GiB is not free");
	u64 low = 0x9ffff; // for code
	if (bs->allocate_pages(1, 1, 1, &low))
		return fail(st, u"no memory below 640 KiB");
	if (p->tool_size > TABLES - TOOL)
		return fail(st, u"the network utility is too large");
	zero((void *)RAM, CRASH - RAM);
	zero((void *)CRASH_END, END - CRASH_END);
	for (u64 i = 0; i < p->segments; i++)
		copy((void *)p->segment[i].address, (u8 *)p + p->segment[i].offset, p->segment[i].size);
	copy((void *)TOOL, (u8 *)p + p->tool, p->tool_size);

	struct info *info = (void *)INFO;
	info->tool_size = p->tool_size;
	info->platform = 1;
	info->trampoline = low;
	for (u64 i = 0; i < st->count; i++)
		if (st->config[i].guid[0] == 0x11d3e4f18868e871 && st->config[i].guid[1] == 0x81883cc7800022bc)
			info->rsdp = st->config[i].address;
	if (!info->rsdp)
		return fail(st, u"no ACPI tables");

	u8 *t = (u8 *)low;
	copy(t, ADDRESS(trampoline), OFFSET(t_end));
	*(u32 *)(t + OFFSET(t_gdtptr) + 2) += low;
	*(u64 *)(t + OFFSET(t_gdtptr64) + 2) += low;
	*(u32 *)(t + OFFSET(t_protected_ptr)) += low;
	*(u32 *)(t + OFFSET(t_long_ptr)) += low;
	*(u64 *)(t + OFFSET(t_entry)) = p->entry;

	// Identity map of 4 GiB, also for the other CPUs.
	u64 *tables = (void *)TABLES;
	tables[0] = TABLES + 0x1003;
	for (u64 i = 0; i < 4; i++)
		tables[512 + i] = TABLES + 0x2003 + (i << 12);
	for (u64 i = 0; i < 2048; i++)
		tables[1024 + i] = i << 21 | 0x83;

	find_screen(bs, info);

	u8 *map;
	u64 room = 256 << 10, size, key, step;
	u32 version;
	if (bs->allocate_pool(2, room, (void **)&map))
		return fail(st, u"out of memory");
	for (int tries = 0;; tries++) {
		size = room;
		if (bs->get_memory_map(&size, map, &key, &step, &version))
			return fail(st, u"no memory map");
		if (!bs->exit_boot_services(image, key))
			break;
		if (tries == 3)
			return 1ull << 63 | 1;
	}
	asm volatile("cli");
	for (u64 i = 0; i < size; i += step) {
		struct descriptor *d = (void *)(map + i);
		u64 end = d->start + (d->pages << 12);
		u32 n = info->regions;
		if (!usable(d->type))
			continue;
		if (n && info->region[n - 1].end == d->start) {
			info->region[n - 1].end = end;
		} else if (n < MAX_REGIONS) {
			info->region[n].start = d->start;
			info->region[n].end = end;
			info->regions++;
		}
	}

	// This program can be above the 4 GiB that the new tables map.
	((void (*)(u64))(t + OFFSET(t_switch)))(low);
	__builtin_unreachable();
}
