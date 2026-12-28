// A Linux/x86-64 KVM client. Exercise a real-mode vCPU without a BIOS.
#include <errno.h>
#include <fcntl.h>
#include <linux/kvm.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/ioctl.h>
#include <sys/mman.h>
#include <unistd.h>

#define CHECK(expr) do { if (!(expr)) { \
    printf("KVM test line %d: %s (%s)\n", __LINE__, #expr, strerror(errno)); \
    exit(1); } } while (0)
#define FAIL(expr, e) do { errno = 0; CHECK((expr) == -1 && errno == (e)); } while (0)

static void run(int cpu, struct kvm_run *page, unsigned int expected)
{
    for (int i = 0; i < 500; i++) {
        int result = ioctl(cpu, KVM_RUN, 0);
        if (result < 0 && errno == EINTR)
            continue;
        CHECK(result == 0);
        if (page->exit_reason != expected) {
            struct kvm_regs regs;
            CHECK(!ioctl(cpu, KVM_GET_REGS, &regs));
            printf("exit %u detail %#llx ip %#llx flags %#llx\n",
                   page->exit_reason, page->internal.data[0], regs.rip, regs.rflags);
        }
        CHECK(page->exit_reason == expected);
        return;
    }
    CHECK(0);
}

int main(int argc, char **argv)
{
    CHECK(argc == 2);
    int kvm = open("/dev/kvm", O_RDWR | O_CLOEXEC);
    if (!strcmp(argv[1], "off")) {
        CHECK(kvm == -1 && (errno == ENOENT || errno == EACCES));
        puts("KVM unavailable");
        return 0;
    }
    CHECK(kvm >= 0);
    CHECK(ioctl(kvm, KVM_GET_API_VERSION, 0) == KVM_API_VERSION);
    CHECK(ioctl(kvm, KVM_CHECK_EXTENSION, KVM_CAP_USER_MEMORY) == 1);
    CHECK(ioctl(kvm, KVM_CHECK_EXTENSION, KVM_CAP_EXT_CPUID) == 1);
    CHECK(ioctl(kvm, KVM_CHECK_EXTENSION, KVM_CAP_IRQCHIP) == 0);
    FAIL(ioctl(kvm, KVM_RUN, 0), ENOTTY);
    int vm = ioctl(kvm, KVM_CREATE_VM, 0);
    CHECK(vm >= 0);
    const int rw = PROT_READ | PROT_WRITE;
    const size_t bytes = 0x5000;
    uint8_t *ram = mmap(NULL, bytes, rw, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
    CHECK(ram != MAP_FAILED);
    struct kvm_userspace_memory_region slot = {
        .memory_size = bytes, .userspace_addr = (uintptr_t)ram,
    };
    CHECK(!ioctl(vm, KVM_SET_USER_MEMORY_REGION, &slot));
    slot.slot = 1;
    FAIL(ioctl(vm, KVM_SET_USER_MEMORY_REGION, &slot), EEXIST);
    slot.slot = 0;
    int cpu = ioctl(vm, KVM_CREATE_VCPU, 0);
    CHECK(cpu >= 0);
    FAIL(ioctl(vm, KVM_CREATE_VCPU, 1), EINVAL);
    CHECK(ioctl(vm, KVM_CHECK_EXTENSION, KVM_CAP_MAX_VCPUS) == 1);
    CHECK(ioctl(cpu, KVM_GET_TSC_KHZ, 0) > 0);
    int size = ioctl(kvm, KVM_GET_VCPU_MMAP_SIZE, 0);
    CHECK(size >= 8192);
    struct kvm_run *page = mmap(NULL, size, rw, MAP_SHARED, cpu, 0);
    CHECK(page != MAP_FAILED);

    struct kvm_cpuid2 *id = calloc(1, sizeof(*id) + 64 * sizeof(struct kvm_cpuid_entry2));
    CHECK(id);
    FAIL(ioctl(kvm, KVM_GET_SUPPORTED_CPUID, id), E2BIG);
    CHECK(id->nent > 0 && id->nent <= 64);
    CHECK(!ioctl(kvm, KVM_GET_SUPPORTED_CPUID, id));
    CHECK(!ioctl(cpu, KVM_SET_CPUID2, id));
    CHECK(!ioctl(cpu, KVM_GET_CPUID2, id));
    free(id);
    struct kvm_msrs *msrs = calloc(1, sizeof(*msrs) + 2 * sizeof(struct kvm_msr_entry));
    CHECK(msrs);
    msrs->nmsrs = 2;
    msrs->entries[0].index = 0xc0000080; // EFER
    msrs->entries[1].index = 0xffffffff; // unsupported
    CHECK(ioctl(cpu, KVM_GET_MSRS, msrs) == 1 && msrs->entries[0].data == 0);
    CHECK(ioctl(cpu, KVM_SET_MSRS, msrs) == 1);
    free(msrs);

    struct kvm_sregs s;
    CHECK(!ioctl(cpu, KVM_GET_SREGS, &s));
    s.cs.selector = s.cs.base = 0;
    s.cr0 = 0x10;
    s.cr4 = 1 << 13;
    FAIL(ioctl(cpu, KVM_SET_SREGS, &s), EINVAL);
    s.cr4 = 0;
    CHECK(!ioctl(cpu, KVM_SET_SREGS, &s));
    struct kvm_regs regs = { .rip = 0x1000, .rsp = 0x4000, .rflags = 2 };
    CHECK(!ioctl(cpu, KVM_SET_REGS, &regs));
    static const uint8_t program[] = {
        0xb0, 'A', 0xe6, 0xe9,        // mov al,'A'; out 0xe9,al
        0xe4, 0xe8, 0xa2, 0, 0x20,    // in al,0xe8; mov [0x2000],al
        0x8a, 0x26, 0, 0x60,          // mov ah,[0x6000] (MMIO read)
        0x88, 0x26, 1, 0x60,          // mov [0x6001],ah (MMIO write)
        0x66, 0xb8, 4, 3, 2, 1,       // mov eax,0x01020304
        0x0f, 0x23, 0xc0,             // mov dr0,eax
        0x66, 0x31, 0xc0,             // xor eax,eax
        0x0f, 0x21, 0xc0,             // mov eax,dr0
        0x66, 0xa3, 4, 0x20,          // mov [0x2004],eax
        0x66, 0x31, 0xc0, 0x0f, 0xa2, // xor eax,eax; cpuid
        0xfb, 0x90, 0xf4, 0xeb, 0xfe, // sti; nop; hlt; jmp $
    };
    memcpy(ram + regs.rip, program, sizeof(program));
    ram[0x30*4+1] = 0x11;
    static const uint8_t handler[] = {0xfe, 0x06, 0x01, 0x20, 0xcf}; // inc byte [0x2001]; iret
    memcpy(ram + 0x1100, handler, sizeof(handler));

    page->immediate_exit = 1;
    FAIL(ioctl(cpu, KVM_RUN, 0), EINTR);
    page->immediate_exit = 0;
    run(cpu, page, KVM_EXIT_IO);
    CHECK(page->io.direction == KVM_EXIT_IO_OUT && page->io.port == 0xe9);
    CHECK(page->io.size == 1 && page->io.count == 1 && page->io.data_offset < (uint64_t)size);
    CHECK(*((uint8_t *)page + page->io.data_offset) == 'A');
    run(cpu, page, KVM_EXIT_IO);
    CHECK(page->io.direction == KVM_EXIT_IO_IN && page->io.port == 0xe8);
    *((uint8_t *)page + page->io.data_offset) = 'B';
    page->io.data_offset = UINT64_MAX; // kernel keeps its own completion
    run(cpu, page, KVM_EXIT_MMIO);
    CHECK(page->mmio.phys_addr == 0x6000 && page->mmio.len == 1 && !page->mmio.is_write);
    page->mmio.data[0] = 'C';
    page->mmio.len = UINT32_MAX;
    page->mmio.is_write = 1;
    run(cpu, page, KVM_EXIT_MMIO);
    CHECK(page->mmio.phys_addr == 0x6001 && page->mmio.len == 1 && page->mmio.is_write);
    CHECK(page->mmio.data[0] == 'C');
    page->request_interrupt_window = 1;
    run(cpu, page, KVM_EXIT_IRQ_WINDOW_OPEN);
    CHECK(ram[0x2000] == 'B' && page->ready_for_interrupt_injection);
    CHECK(!memcmp(ram + 0x2004, "\4\3\2\1", 4));
    CHECK(!ioctl(cpu, KVM_GET_REGS, &regs) && regs.rax != 0);
    page->request_interrupt_window = 0;
    struct kvm_interrupt irq = { .irq = 0x30 };
    CHECK(!ioctl(cpu, KVM_INTERRUPT, &irq));
    run(cpu, page, KVM_EXIT_HLT);
    CHECK(ram[0x2001] == 1);
    FAIL(ioctl(cpu, KVM_RUN, 0), EINTR); // bounded preemption of a busy guest
    slot.memory_size = 0;
    CHECK(!ioctl(vm, KVM_SET_USER_MEMORY_REGION, &slot));
    // Replace all the guest RAM, retaining the original memory. The
    // same GPA must see new instructions even on an ASID cache hit.
    uint8_t *other = mmap(NULL, bytes, rw, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
    CHECK(other != MAP_FAILED);
    memcpy(other + 0x1000, "\xb0\x5a\xe6\xe9\xf4", 5);
    slot.userspace_addr = (uintptr_t)other;
    slot.memory_size = bytes;
    CHECK(!ioctl(vm, KVM_SET_USER_MEMORY_REGION, &slot));
    regs.rip = 0x1000;
    CHECK(!ioctl(cpu, KVM_SET_REGS, &regs));
    run(cpu, page, KVM_EXIT_IO);
    CHECK(page->io.port == 0xe9 && *((uint8_t *)page + page->io.data_offset) == 'Z');
    run(cpu, page, KVM_EXIT_HLT);
    // Read-only slots allow ordinary loads. Stores exit for the device
    // model and must leave the backing bytes intact.
    struct kvm_userspace_memory_region rom = {
        .slot = 1, .guest_phys_addr = 0x6000, .userspace_addr = (uintptr_t)ram,
        .memory_size = 4096, .flags = KVM_MEM_READONLY,
    };
    ram[0] = 'R';
    CHECK(!ioctl(vm, KVM_SET_USER_MEMORY_REGION, &rom));
    static const uint8_t load_store[] = {
        0xa0, 0, 0x60, 0xa2, 1, 0x60, 0xf4, // mov al,[0x6000]; mov [0x6001],al; hlt
    };
    memcpy(other + 0x1100, load_store, sizeof(load_store));
    regs.rip = 0x1100;
    CHECK(!ioctl(cpu, KVM_SET_REGS, &regs));
    run(cpu, page, KVM_EXIT_MMIO);
    CHECK(page->mmio.is_write && page->mmio.phys_addr == 0x6001);
    CHECK(page->mmio.len == 1 && page->mmio.data[0] == 'R' && ram[1] == 0);
    run(cpu, page, KVM_EXIT_HLT);
    rom.memory_size = 0;
    CHECK(!ioctl(vm, KVM_SET_USER_MEMORY_REGION, &rom));
    regs.rip = 0x6000; // an instruction fetch cannot be an MMIO read
    CHECK(!ioctl(cpu, KVM_SET_REGS, &regs));
    run(cpu, page, KVM_EXIT_INTERNAL_ERROR);
    slot.memory_size = 0;
    CHECK(!ioctl(vm, KVM_SET_USER_MEMORY_REGION, &slot));
    CHECK(!munmap(other, bytes));
    CHECK(!munmap(ram, bytes));
    CHECK(!munmap(page, size));
    CHECK(!close(cpu) && !close(vm) && !close(kvm));
    puts("KVM ok");
    return 0;
}
