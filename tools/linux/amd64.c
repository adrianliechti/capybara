// Direct Linux bzImage boot, with a legacy PIC, PIT and VirtIO. No firmware,
// disk controller, in-kernel irqchip or dependency on a particular x86 VMM.
#include "machine.h"
#include <asm/bootparam.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

enum { GDT = 0x500, PARAMS = 0x7000, COMMAND = 0x20000,
       LOAD = 1 << 20, INITRD = 96 << 20 };

void setup(void)
{
    struct kvm_cpuid2 *id = calloc(1, sizeof(*id) + 64 * sizeof(struct kvm_cpuid_entry2));
    CHECK(id);
    id->nent = 64;
    CHECK(!ioctl(kvm, KVM_GET_SUPPORTED_CPUID, id));
    CHECK(!ioctl(cpu, KVM_SET_CPUID2, id));
    free(id);
    // Follow the 32-bit boot protocol. The decompressor builds its own
    // page tables, enables long mode and jumps into the x86-64 kernel.
    struct boot_params *bp = (void *)(ram + PARAMS);
    CHECK(kernel_end - kernel >= 4096 && !memcmp(kernel + 0x202, "HdrS", 4));
    memcpy(&bp->hdr, kernel + offsetof(struct boot_params, hdr), sizeof(bp->hdr));
    size_t setup = bp->hdr.setup_sects ? bp->hdr.setup_sects : 4;
    size_t offset = (setup + 1) * 512;
    CHECK(offset < (size_t)(kernel_end - kernel) && (bp->hdr.loadflags & 1));
    CHECK(kernel_end - kernel - offset < INITRD - LOAD && initrd_end - initrd < RAM_BYTES - INITRD);
    memcpy(ram + LOAD, kernel + offset, kernel_end - kernel - offset);
    memcpy(ram + INITRD, initrd, initrd_end - initrd);
    bp->hdr.type_of_loader = 0xff;
    bp->hdr.code32_start = LOAD;
    bp->hdr.ramdisk_image = INITRD;
    bp->hdr.ramdisk_size = initrd_end - initrd;
    bp->hdr.cmd_line_ptr = COMMAND;
    bp->e820_entries = 2;
    bp->e820_table[0] = (struct boot_e820_entry){0, 0x9fc00, 1};
    bp->e820_table[1] = (struct boot_e820_entry){LOAD, RAM_BYTES - LOAD, 1};
    int khz = ioctl(cpu, KVM_GET_TSC_KHZ, 0);
    CHECK(khz > 0);
    snprintf((char *)ram + COMMAND, 512, "console=hvc0 virtio_mmio.device=4K@%#x:5 "
             "noapic nolapic loglevel=3 tsc=reliable tsc_early_khz=%d panic=-1 reboot=kbd",
             CONSOLE, khz);
    static const uint64_t gdt[] = {0, 0, 0x00cf9b000000ffff, 0x00cf93000000ffff};
    memcpy(ram + GDT, gdt, sizeof(gdt));
    struct kvm_sregs s;
    CHECK(!ioctl(cpu, KVM_GET_SREGS, &s));
    s.gdt = (struct kvm_dtable){.base = GDT, .limit = sizeof(gdt) - 1};
    s.idt = (struct kvm_dtable){0};
    s.cs = (struct kvm_segment){.limit = ~0U, .selector = 0x10, .type = 11,
                                 .present = 1, .s = 1, .db = 1, .g = 1};
    s.ds = s.cs;
    s.ds.type = 3;
    s.ds.selector = 0x18;
    s.es = s.ss = s.fs = s.gs = s.ds;
    s.cr0 = 0x11;
    CHECK(!ioctl(cpu, KVM_SET_SREGS, &s));
    struct kvm_regs r = {.rsi = PARAMS, .rip = LOAD, .rflags = 2};
    CHECK(!ioctl(cpu, KVM_SET_REGS, &r));
}

// The only wired IRQs are PIT channel 0 and the console, both on the master.
struct pic { uint8_t vector, mask, init, isr, read_isr; };
static struct pic chips[2] = {{.mask = 255}, {.mask = 255}};
static uint8_t pending;
static uint8_t pic_io(unsigned port, int write, uint8_t data)
{
    struct pic *p = &chips[port >= 0xa0];
    if (port & 1) {
        if (!write) return p->mask;
        if (!p->init) p->mask = data;
        else if (p->init-- == 3) p->vector = data & 0xf8;
    } else if (write) {
        if (data & 0x10) { p->init = 3; p->isr = 0; }
        else if (data & 8) p->read_isr = data & 1;
        else if (data & 0x20) {
            if (data & 0x40) p->isr &= ~(1 << (data & 7));
            else p->isr &= p->isr - 1;
        }
    } else return p->read_isr ? p->isr : pending;
    return 0;
}

static uint64_t period, next_tick;
static uint8_t pit_io(unsigned port, int write, uint8_t data)
{
    static unsigned mode, divider, high;
    static uint64_t loaded;
    const uint64_t hz = 1193182;
    if (port == 0x43 && write && (data >> 6) == 0 && (data & 0x30)) {
        mode = (data >> 1) & 7;
        high = 0;
        next_tick = 0;
    } else if (port == 0x40 && write) {
        if (!high) divider = data;
        else {
            divider |= data << 8;
            if (!divider) divider = 65536;
            loaded = now_us();
            period = (divider * 1000000ULL + hz / 2) / hz;
            next_tick = loaded + period;
        }
        high ^= 1;
    } else if (port == 0x40 && divider) {
        uint16_t value = divider - (now_us() - loaded) * hz / 1000000 % divider;
        high ^= 1;
        return high ? value : value >> 8;
    }
    if (mode != 2 && mode != 3) period = 0;
    return 0;
}

void console_irq(unsigned level)
{
    if (level) pending |= 1 << 5;
    else pending &= ~(1 << 5);
}

void interrupts(void)
{
    static uint64_t poll_at;
    uint64_t now = now_us();
    if (now >= poll_at) {
        poll_console(0);
        poll_at = now + 3000;
    }
    if (next_tick && now >= next_tick) {
        pending |= 1;
        if (period) next_tick += (1 + (now - next_tick) / period) * period;
        else next_tick = 0;
    }
    struct pic *p = &chips[0];
    uint8_t ready = pending & ~p->mask & ~p->isr;
    page->request_interrupt_window = 0;
    if (!ready) return;
    if (!page->ready_for_interrupt_injection) {
        page->request_interrupt_window = 1;
        return;
    }
    unsigned line = __builtin_ctz(ready);
    struct kvm_interrupt irq = {.irq = p->vector + line};
    CHECK(!ioctl(cpu, KVM_INTERRUPT, &irq));
    pending &= ~(1 << line);
    p->isr |= 1 << line;
}

int handle_exit(void)
{
    static uint8_t rtc_index;
    static const uint8_t rtc[128] = {[6]=5, [7]=1, [8]=1, [9]=0x26, [10]=0x26, [11]=2, [13]=0x80};
    if (page->exit_reason == KVM_EXIT_IRQ_WINDOW_OPEN) return 0;
    if (page->exit_reason == KVM_EXIT_MMIO) return console_mmio();
    if (page->exit_reason == KVM_EXIT_HLT) {
        if (!page->if_flag) return 1;
        int64_t wait = next_tick ? (int64_t)(next_tick - now_us()) : 500000;
        if (wait > 0 && !(pending & ~chips[0].mask)) poll_console(wait);
        return 0;
    }
    if (page->exit_reason != KVM_EXIT_IO || page->io.count != 1) return -1;
    uint8_t *data = (uint8_t *)page + page->io.data_offset;
    unsigned port = page->io.port;
    int write = page->io.direction == KVM_EXIT_IO_OUT;
    if (!write) memset(data, 0xff, page->io.size);
    if ((port & ~0x81) == 0x20) *data = pic_io(port, write, *data);
    else if (port >= 0x40 && port <= 0x43) *data = pit_io(port, write, *data);
    else if (port == 0x70 && write) rtc_index = *data & 127;
    else if (port == 0x71 && !write) *data = rtc[rtc_index];
    else if (port == 0x64 && write && *data == 0xfe) return -1; // reboot, including panic
    else if (port == 0x61 || port == 0x64) *data = 0;
    return 0;
}
void dump_state(void)
{
    struct kvm_regs r;
    struct kvm_sregs s;
    if (!ioctl(cpu, KVM_GET_REGS, &r) && !ioctl(cpu, KVM_GET_SREGS, &s))
        fprintf(stderr, "IP %#llx AX %#llx CX %#llx CR0 %#llx CR2 %#llx CR3 %#llx CR4 %#llx EFER %#llx\n",
                r.rip, r.rax, r.rcx, s.cr0, s.cr2, s.cr3, s.cr4, s.efer);
}
