// Exercise the server loader's placement policy with padded, unordered
// UEFI descriptors and a firmware that can refuse individual addresses.
#include <assert.h>
#include "efi.h"
#include "start_arm64_ram.h"

static u64 refused, requested, attempts;
static u64 EFI allocate(u32 kind, u32 type, u64 pages, u64 *address)
{
	assert(kind == 2 && type == 2 && pages == requested);
	attempts++;
	return *address == refused;
}

struct entry { struct descriptor d; u64 padding; };
static u64 place(struct entry *map, u64 n, u64 bytes)
{
	struct boot_services bs = { .allocate_pages = allocate };
	attempts = 0;
	requested = bytes >> 12;
	return allocate_kernel(&bs, (const u8 *)map, n * sizeof(*map), sizeof(*map), bytes);
}

int main(void)
{
	const u64 mib = 1ull << 20, gib = 1ull << 30;
	struct entry map[] = {
		{ .d = { .type = 7, .start = 4 * gib, .pages = 320 * mib >> 12 } },
		{ .d = { .type = 7, .start = gib, .pages = 32 * mib >> 12 } },
		{ .d = { .type = 7, .start = 2 * gib + 4096, .pages = 96 * mib >> 12 } },
	};
	assert(place(map, 3, 32 * mib) == gib);
	map[1].d.type = 6; // runtime services at the old fixed address
	assert(place(map, 3, 32 * mib) == 2 * gib + 32 * mib);
	refused = 2 * gib + 32 * mib;
	assert(place(map, 3, 32 * mib) == 2 * gib + 64 * mib && attempts == 2);
	assert(place(map, 3, 320 * mib) == 4 * gib && attempts == 1);
	map[0].d.pages--; // no single range fits the launcher and its unpacking space
	assert(place(map, 3, 320 * mib) == 0 && attempts == 0);
	map[0].d.start = 132 * gib;
	assert(place(map, 1, 32 * mib) == 0 && attempts == 0);
	map[0].d.start -= 32 * mib;
	assert(place(map, 1, 32 * mib) == 132 * gib - 32 * mib);
	map[0].d.start = 2 * gib;
	assert(place(map, 1, 32 * mib) == 2 * gib);
	map[0].d.start = 0;
	assert(place(map, 1, 32 * mib) == 32 * mib);
}
