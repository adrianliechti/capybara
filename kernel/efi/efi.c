// The UEFI program that starts Capybara on a PC or a server, x86-64 or ARM64. cmd/efiimage puts it into a
// PE file together with the kernel and the network utility. It has no
// writable data of its own.
#include "efi.h"

// Written by cmd/efiimage. Offsets are from the start of this header.
struct payload {
	u64 entry, tool, tool_size, segments;
	u64 launcher, launcher_size, guests;
	struct { u64 address, offset, size, memory; } segment[8];
};

// The linked layout. On ARM64 the whole image can be elsewhere in RAM.
// Keep these in sync with kernel/memory.go and kernel/uefi.go.
enum {
	RAM = 0x40000000, TOOL = 0x41000000, TABLES = 0x41ff0000,
	INFO = 0x41fff000, END = 0x42000000, LIMIT = 0x54000000, MAX_REGIONS = 240,
	CRASH = 0x40300000, CRASH_END = 0x40400000, // see freeTables in kernel/mmu.go
};
struct info {
	u32 guest_size, mode, tool_size, gic, shadow, ram, cpus, platform;
	u64 rsdp;
	u32 trampoline, regions, guests;
	struct chosen from;
	struct { u64 start, end; } region[MAX_REGIONS];
	struct { u64 address; u32 width, height, pitch, swapped; } screen;
	u64 smbios;
};

static int usable(u32 type)
{
	// Loader and boot services code and data, and conventional memory.
	return type >= 1 && type <= 4 || type == 7;
}

static u8 *memory_map(struct boot_services *bs, u64 *size, u64 *key, u64 *step)
{
	static const u64 room = 256 << 10;
	u32 version;
	u8 *map;
	if (bs->allocate_pool(2, room, (void **)&map))
		return 0;
	*size = room;
	if (bs->get_memory_map(size, map, key, step, &version) ||
	    *step < sizeof(struct descriptor) || *size > room || *size % *step)
		return 0;
	return map;
}

#ifdef __aarch64__
#include "start_arm64.h"
#else
#include "start_amd64.h"
#endif

static u64 fail(struct system_table *st, const u16 *text)
{
	say(st, text);
	st->boot->stall(5000000);
	return 1ull << 63 | 1;
}

// The firmware's graphics, whose memory the kernel goes on to use.
struct picture { u32 version, width, height, format, masks[4], stride; };
struct graphics {
	u64 (EFI *query)(struct graphics *, u32 number, u64 *size, struct picture **);
	u64 (EFI *set)(struct graphics *, u32 number);
	void *blt;
	struct {
		u32 count, number;
		struct picture *mode;
		u64 size, address;
	} *now;
};
struct edid { u32 size; u8 *data; };

// More dots than these take the CPU too long to draw.
enum { MOST_DOTS = 2560 * 1600 };

// sharpen changes to the monitor's own size, for some firmware leaves 800x600 on
// the screen. If the CPU could not draw that, it takes the largest one below,
// best with the same shape. What the firmware has chosen is the limit if the
// monitor says nothing.
static void sharpen(struct graphics *g, struct edid *monitor)
{
	struct picture *m = g->now->mode;
	u32 most = 0, best = g->now->number, width = m->width, height = m->height;
	u8 *e = monitor && monitor->size >= 128 ? monitor->data : 0;

	// The first timing is the one that the monitor likes best. It is missing
	// if its numbers are too large for this place, as with 4K at 144 Hz.
	if (e && !e[54] && !e[55]) {
		width = 3840;
		height = 2160;
	} else if (e) {
		width = e[56] | (e[58] & 0xf0) << 4;
		height = e[59] | (e[61] & 0xf0) << 4;
	}
	for (u32 i = 0; i < g->now->count; i++) {
		u64 size;
		if (g->query(g, i, &size, &m) || m->format > 1 || m->width > width || m->height > height)
			continue;
		u32 dots = m->width * m->height;
		if (dots > MOST_DOTS)
			continue;
		if (m->width * height == m->height * width)
			dots += MOST_DOTS;
		if (dots > most) {
			most = dots;
			best = i;
		}
	}
	if (best != g->now->number)
		g->set(g, best);
}

static void find_screen(struct boot_services *bs, struct info *info)
{
	static const u64 graphics[2] = { 0x4a3823dc9042a9de, 0x6a5180d0de7afb96 };
	static const u64 console[2] = { 0x11d4d551d3b36f2c, 0x4dc13f279000469a };
	static const u64 active[2] = { 0x44ec9f36bd8c1056, 0x8679817f33a6a892 }; // EDID
	u64 (EFI *locate)(u32 how, const u64 *guid, void *key, u64 *count, void ***handles) = *(void **)((u8 *)bs + 312);
	u64 (EFI *handle)(void *handle, const u64 *guid, void **interface) = *(void **)((u8 *)bs + 152);
	u64 count, chosen = 0;
	void **handles, *any;
	struct graphics *g, *best = 0;
	struct edid *monitor = 0;

	if (locate(2, graphics, 0, &count, &handles))
		return;
	// With several, take one that shows the firmware's own text. One without
	// memory or with other colors than these is of no use.
	for (u64 i = 0; i < count && !chosen; i++) {
		if (handle(handles[i], graphics, (void **)&g) || !g->now || !g->now->mode ||
		    !g->now->address || g->now->mode->format > 1)
			continue;
		chosen = !handle(handles[i], console, &any);
		if (best && !chosen)
			continue;
		best = g;
		if (handle(handles[i], active, (void **)&monitor))
			monitor = 0;
	}
	if (!best)
		return;
	sharpen(best, monitor);
	info->screen.address = best->now->address;
	info->screen.width = best->now->mode->width;
	info->screen.height = best->now->mode->height;
	info->screen.pitch = best->now->mode->stride * 4;
	info->screen.swapped = !best->now->mode->format;
}

__attribute__((section(".text.start"))) u64 EFI start(void *image, struct system_table *st)
{
	struct boot_services *bs = st->boot;
	u8 *field = ADDRESS(payload_offset);
	struct payload *p = (void *)(field + *(u64 *)field);
	bs->set_watchdog(0, 0, 0, 0);

	if (p->launcher_size > LIMIT - END)
		return fail(st, u"the guests are too large");
	// The kernel unpacks what comes with the launcher in all of its window.
	u64 shift = 0; // from a linked address to its physical address
	const u16 *problem = reserve(bs, p->launcher_size ? LIMIT : END, &shift);
	if (problem)
		return fail(st, problem);
	if (p->tool_size > TABLES - TOOL)
		return fail(st, u"the network utility is too large");
	zero((void *)(RAM + shift), CRASH - RAM);
	zero((void *)(CRASH_END + shift), END - CRASH_END);
	for (u64 i = 0; i < p->segments; i++)
		copy((void *)(p->segment[i].address + shift), (u8 *)p + p->segment[i].offset, p->segment[i].size);
	copy((void *)(TOOL + shift), (u8 *)p + p->tool, p->tool_size);
	copy((void *)(END + shift), (u8 *)p + p->launcher, p->launcher_size);

	struct info *info = (void *)(INFO + shift);
	info->tool_size = p->tool_size;
	info->guest_size = p->launcher_size;
	info->guests = p->guests;
	info->platform = 1;
	info->shadow = 1; // its CPU runs programs faster than Roomette's code
	info->rsdp = configured(st, (struct guid)ACPI);
	if (!info->rsdp)
		return fail(st, u"no ACPI tables");
	info->smbios = configured(st, (struct guid)SMBIOS3);
	if (!info->smbios)
		info->smbios = configured(st, (struct guid)SMBIOS);
	struct chosen *from = (void *)configured(st, (struct guid)CHOSEN);
	if (from)
		info->from = *from;

	if ((problem = prepare(bs, info, p->entry, shift)))
		return fail(st, problem);

	find_screen(bs, info);

	u8 *map;
	u64 size, key, step;
	for (int tries = 0;; tries++) {
		if (!(map = memory_map(bs, &size, &key, &step)))
			return fail(st, u"no memory map");
		if (!bs->exit_boot_services(image, key))
			break;
		if (tries == 3)
			return 1ull << 63 | 1;
	}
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

	leave(info, p->entry, shift);
	__builtin_unreachable();
}
