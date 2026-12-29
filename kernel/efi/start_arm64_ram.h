// The first 32 MiB must fit in one GiB and, if relocated, be disjoint
// from their linked addresses. Prefer the lowest suitable region regardless
// of descriptor order, so a reset can find the crash record.
static u64 allocate_kernel(struct boot_services *bs, const u8 *map, u64 size, u64 step, u64 bytes)
{
	const u64 align = 32ull << 20, top = 132ull << 30; // maxRAM + 4 GiB in memory.go
	// Skip address zero. AllocateAddress can refuse a candidate
	// even if GetMemoryMap reported it as conventional memory.
	for (u64 low = align; low <= top - bytes;) {
		u64 best = top;
		for (u64 i = 0; i < size; i += step) {
			const struct descriptor *d = (const void *)(map + i);
			if (d->type != 7 || d->start >= best)
				continue;
			u64 at = d->start < low ? low : (d->start + align - 1) & ~(align - 1);
			u64 pages = (at - d->start + bytes) >> 12;
			if (at < best && at <= top - bytes && pages <= d->pages)
				best = at;
		}
		if (best == top)
			break;
		u64 at = best;
		if (!bs->allocate_pages(2, 2, bytes >> 12, &at)) // AllocateAddress, EfiLoaderData
			return at;
		low = best + align;
	}
	return 0;
}
