// What the two UEFI programs in this directory use of the firmware.
typedef unsigned char u8;
typedef unsigned short u16;
typedef unsigned int u32;
typedef unsigned long long u64;
#ifdef __aarch64__
#define EFI
#else
#define EFI __attribute__((ms_abi))
#endif

struct table { u64 signature; u32 revision, size, crc, reserved; };
struct output { void *reset; u64 (EFI *print)(struct output *, const u16 *); };
struct guid { u64 a, b; };
struct node { u8 type, kind, size[2]; }; // of a device path
struct descriptor { u32 type, pad; u64 start, virtual, pages, attributes; };
struct boot_services {
	struct table header;
	void *raise_tpl, *restore_tpl;
	u64 (EFI *allocate_pages)(u32 kind, u32 type, u64 pages, u64 *address);
	void *free_pages;
	u64 (EFI *get_memory_map)(u64 *size, void *map, u64 *key, u64 *entry_size, u32 *version);
	u64 (EFI *allocate_pool)(u32 type, u64 size, void **buffer);
	void *free_pool, *events[6], *interfaces[3];
	u64 (EFI *handle_protocol)(void *handle, const struct guid *, void **interface);
	void *reserved, *notify, *locate_handle;
	u64 (EFI *locate_device_path)(const struct guid *, struct node **path, void **handle);
	u64 (EFI *install_configuration_table)(const struct guid *, void *table);
	u64 (EFI *load_image)(u8 policy, void *parent, struct node *path, void *source, u64 size, void **handle);
	u64 (EFI *start_image)(void *handle, u64 *size, u16 **data);
	void *exit, *unload_image;
	u64 (EFI *exit_boot_services)(void *image, u64 key);
	void *next_count;
	u64 (EFI *stall)(u64 us);
	u64 (EFI *set_watchdog)(u64 seconds, u64 code, u64 size, void *data);
	void *controllers[2], *open[3], *protocols[5];
	u64 (EFI *crc32)(const void *data, u64 size, u32 *sum);
};
struct config { struct guid guid; u64 address; };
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

// What choose.c tells efi.c, and that the kernel: the slot with this version
// and its checksum, and where PCI has the drive with it. See kernel/update.go.
struct chosen { u32 slot, sum, place; };
#define CHOSEN { 0x4b38c3fd79ba431e, 0x117b04e9b089b997 }
#define SMBIOS { 0x11d32d88eb9d2d31, 0x4dc13f279000169a }
#define SMBIOS3 { 0x4a2c9794f2fd1544, 0x94e320cfbbe52e99 }
#define ACPI { 0x11d3e4f18868e871, 0x81883cc7800022bc }

static u64 configured(struct system_table *st, struct guid guid)
{
	for (u64 i = 0; i < st->count; i++)
		if (st->config[i].guid.a == guid.a && st->config[i].guid.b == guid.b)
			return st->config[i].address;
	return 0;
}

static void say(struct system_table *st, const u16 *text)
{
	st->out->print(st->out, u"Capybara: ");
	st->out->print(st->out, text);
	st->out->print(st->out, u"\r\n");
}
