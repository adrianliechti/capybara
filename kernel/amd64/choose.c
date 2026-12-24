// The UEFI program in the first partition of a PC's disk. It reads which of the
// two versions of Capybara starts and starts it, see internal/update. A new one
// gets only one try: the sector forgets it before it starts. An update never
// changes this program, so it only does what has to be done here.
#include "efi.h"

// Keep these in sync with internal/update. cmd/efiimage has a test for that.
enum {
	STATE_SECTOR = 3233, SLOT_START = 75776, SLOT_SECTORS = 225280,
	HEADER_SECTOR = 8, HEAD_SECTORS = 16,
	START_AT = 18, ONCE_AT = 26, TRIAL_AT = 35,
	SECTOR = 512,
};
#define FIRST_LINE "# Capybara starts A, once B, tries B.\n"
#define MAGIC 0x31544f4c53504143

struct header {
	u64 magic;
	u32 sum, stamp;
	u64 size;
	char machine[8], version[48];
	u8 rest[SECTOR - 84];
	u32 check;
};

struct media { u32 id; u8 removable, present, partition, read_only, caching; u32 size, align; u64 last; };
struct block_io {
	u64 revision;
	struct media *media;
	void *reset;
	u64 (EFI *read)(struct block_io *, u32 id, u64 sector, u64 size, void *data);
	u64 (EFI *write)(struct block_io *, u32 id, u64 sector, u64 size, const void *data);
	u64 (EFI *flush)(struct block_io *);
};
struct pci_io {
	void *skipped[14];
	u64 (EFI *location)(struct pci_io *, u64 *segment, u64 *bus, u64 *device, u64 *function);
};
struct loaded_image { u64 revision; void *parent, *system, *device; };

static const struct guid loaded_image = { 0x11d295625b1b31a1, 0x3b7269c9a0003f8e },
	device_path = { 0x11d26d3f09576e91, 0x3b7269c9a000398e },
	block_io = { 0x11d26459964e5b21, 0x3b7269c9a000398e },
	pci_io = { 0x4ca568b84cf5b200, 0x9a02503f3eb2ec9e },
	chosen = CHOSEN;

static int slot_of(u8 letter) { return letter == 'A' || letter == 'B' ? letter - 'A' + 1 : 0; }

static int is_state(const u8 *sector)
{
	const char *line = FIRST_LINE;
	for (int i = 0; line[i]; i++)
		if (i != START_AT && i != ONCE_AT && i != TRIAL_AT && sector[i] != line[i])
			return 0;
	return slot_of(sector[START_AT]);
}

static void *pages(struct boot_services *bs, u64 size)
{
	u64 at;
	return bs->allocate_pages(0, 2, (size + 4095) >> 12, &at) ? 0 : (void *)at;
}

// forget takes back the order to start a version once. If that does not work,
// the version does not start, since it might do so forever.
static int forget(struct block_io *disk, u8 *sector, u8 *back)
{
	sector[ONCE_AT] = '-';
	back[ONCE_AT] = 0;
	return !disk->write(disk, disk->media->id, STATE_SECTOR, SECTOR, sector) && !disk->flush(disk) &&
		!disk->read(disk, disk->media->id, STATE_SECTOR, SECTOR, back) && back[ONCE_AT] == '-' && is_state(back);
}

// load reads a version and compares its checksum.
static u8 *load(struct boot_services *bs, struct block_io *disk, int slot, struct header *h)
{
	u64 start = SLOT_START + (u64)(slot - 1) * SLOT_SECTORS;
	u32 sum;
	if (disk->read(disk, disk->media->id, start + HEADER_SECTOR, SECTOR, h) || h->magic != MAGIC ||
	    bs->crc32(h, SECTOR - 4, &sum) || sum != h->check || *(u64 *)h->machine != 'p' + ('c' << 8) || h->stamp ||
	    h->size % SECTOR || h->size <= HEAD_SECTORS * SECTOR || h->size > (u64)SLOT_SECTORS * SECTOR)
		return 0;
	u8 *data = pages(bs, h->size);
	if (!data)
		return 0;
	for (u64 at = 0; at < h->size;) {
		u64 n = h->size - at;
		if (n > 1 << 20)
			n = 1 << 20;
		if (disk->read(disk, disk->media->id, start + at / SECTOR, n, data + at))
			return 0;
		at += n;
	}
	for (int i = 0; i < SECTOR; i++)
		((volatile u8 *)data)[HEADER_SECTOR * SECTOR + i] = 0;
	return bs->crc32(data, h->size, &sum) || sum != h->sum ? 0 : data;
}

static u32 in(u16 port, int size)
{
	u32 v = 0;
	if (size == 2)
		asm volatile("inw %w1, %w0" : "=a"(v) : "Nd"(port));
	else
		asm volatile("inl %w1, %0" : "=a"(v) : "Nd"(port));
	return v;
}
static void out(u16 port, u32 v, int size)
{
	if (size == 2)
		asm volatile("outw %w0, %w1" :: "a"(v), "Nd"(port));
	else
		asm volatile("outl %0, %w1" :: "a"(v), "Nd"(port));
}
static u32 bridge(u32 reg)
{
	out(0xcf8, 1u << 31 | 31 << 11 | reg, 4);
	return in(0xcfc, 4);
}

// watchdog returns the ports of the one in Intel's chipsets, or zero. It checks
// the same as kernel/watchdog_amd64.go, which goes on with it.
static u16 watchdog(struct system_table *st)
{
	u8 *root = (u8 *)configured(st, (struct guid)ACPI);
	u32 control = 0;
	if (!root || (bridge(0) & 0xffff) != 0x8086 || bridge(8) >> 8 != 0x060100)
		return 0;
	u8 *table = *(u8 **)(root + 24);
	for (u32 at = 36; table && at + 8 <= *(u32 *)(table + 4); at += 8) {
		u8 *t = *(u8 **)(table + at);
		if (*(u32 *)t == 0x50434146) // FACP
			control = *(u32 *)(t + 64);
	}
	u32 base = bridge(0x40) & 0xff80, registers = bridge(0xf0);
	if (!control || base + 4 != control || !(registers & 1))
		return 0;
	volatile u32 *status = (u32 *)(u64)((registers & ~0x3fff) + 0x3410);
	*status &= ~(1 << 5);
	return *status & 1 << 5 ? 0 : base + 0x60;
}

static void guard(u16 tco, int on)
{
	if (!tco)
		return;
	out(tco + 0x12, (in(tco + 0x12, 2) & ~0x3ff) | 25, 2); // 0.6 s, twice
	out(tco, 1, 2);
	out(tco + 4, 1 << 3, 2);
	out(tco + 8, on ? in(tco + 8, 2) & ~(1 << 11) : in(tco + 8, 2) | 1 << 11, 2);
}

// whole finds the disk that has the partition with this program.
static struct block_io *whole(struct boot_services *bs, void *image, struct chosen *c)
{
	struct loaded_image *self;
	struct node *path, *copy, *at;
	struct block_io *disk;
	struct pci_io *pci;
	void *handle;
	if (bs->handle_protocol(image, &loaded_image, (void **)&self) ||
	    bs->handle_protocol(self->device, &device_path, (void **)&path) || !(copy = pages(bs, 4096)))
		return 0;
	int size = 0, partition = 0;
	for (at = path; at->type != 0x7f && size < 4000;) {
		int n = at->size[0] | at->size[1] << 8;
		if (n < 4)
			return 0;
		if (at->type == 4 && at->kind == 1)
			partition = size;
		size += n;
		at = (void *)((u8 *)path + size);
	}
	if (!partition || size >= 4000)
		return 0;
	for (int i = 0; i < partition; i++)
		((volatile u8 *)copy)[i] = ((u8 *)path)[i];
	at = (void *)((u8 *)copy + partition);
	at->type = 0x7f, at->kind = 0xff, at->size[0] = 4, at->size[1] = 0;
	at = copy;
	if (bs->locate_device_path(&block_io, &at, &handle) || at->type != 0x7f ||
	    bs->handle_protocol(handle, &block_io, (void **)&disk) || disk->media->partition || disk->media->size != SECTOR)
		return 0;
	u64 segment, bus, device, function;
	at = copy;
	if (!bs->locate_device_path(&pci_io, &at, &handle) && !bs->handle_protocol(handle, &pci_io, (void **)&pci) &&
	    !pci->location(pci, &segment, &bus, &device, &function) && !segment)
		c->place = (bus << 8 | device << 3 | function) + 1;
	return disk;
}

__attribute__((section(".text.start"))) u64 EFI start(void *image, struct system_table *st)
{
	struct boot_services *bs = st->boot;
	u8 *memory = pages(bs, 4096);
	if (!memory)
		return 1ull << 63 | 9;
	struct chosen *c = (void *)memory;
	u8 *state = memory + SECTOR, *back = memory + 2 * SECTOR;
	struct header *h = (void *)(memory + 3 * SECTOR);
	c->slot = c->sum = c->place = 0;
	struct block_io *disk = whole(bs, image, c);
	if (!disk) {
		say(st, u"the disk with this program is not readable");
		bs->stall(5000000);
		return 1ull << 63 | 7;
	}
	int first = 1, second = 2;
	if (!disk->read(disk, disk->media->id, STATE_SECTOR, SECTOR, state) && is_state(state)) {
		first = slot_of(state[START_AT]), second = 3 - first;
		int once = slot_of(state[ONCE_AT]);
		if (once && forget(disk, state, back))
			first = once, second = 3 - once;
	} else {
		say(st, u"nothing says which version starts");
	}
	u16 tco = watchdog(st);
	for (int i = 0; i < 2; i++) {
		int slot = i ? second : first;
		void *program;
		u8 *data = load(bs, disk, slot, h);
		if (data) {
			c->slot = slot, c->sum = h->sum;
			if (!bs->install_configuration_table(&chosen, c) &&
			    !bs->load_image(0, image, 0, data + HEAD_SECTORS * SECTOR, h->size - HEAD_SECTORS * SECTOR, &program)) {
				guard(tco, 1);
				bs->start_image(program, 0, 0);
				guard(tco, 0); // it came back
			}
		}
		say(st, slot == 1 ? u"the version in slot A does not start" : u"the version in slot B does not start");
	}
	bs->stall(5000000);
	return 1ull << 63 | 14;
}
