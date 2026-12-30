// A native Linux/arm64 VMM using the Linux UAPI without a Capybara shim.
#include <errno.h>
#include <fcntl.h>
#include <linux/kvm.h>
#include <stdint.h>
#include <stddef.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/eventfd.h>
#include <sys/ioctl.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <sys/uio.h>
#include <unistd.h>

#define CHECK(expr) do { if (!(expr)) { \
    printf("KVM test line %d: %s (%s)\n", __LINE__, #expr, strerror(errno)); \
    exit(1); } } while (0)
#define FAIL(expr, e) do { errno = 0; CHECK((expr) == -1 && errno == (e)); } while (0)
#define CORE(member) (KVM_REG_ARM64 | KVM_REG_SIZE_U64 | KVM_REG_ARM_CORE | \
                      KVM_REG_ARM_CORE_REG(member))

extern const unsigned char guest[], end_guest[], irq_guest[], secondary[];
extern const unsigned char spin[], reset_guest[];

// EDK2 reads the partition table in vectors split at a guest page
// boundary. Only the aggregate transfer has to be sector aligned.
static void volume(void)
{
    int fd = open("/dev/volume/raw", O_RDWR);
    CHECK(fd >= 0);
    CHECK(lseek(fd, 0, SEEK_END) == 8 << 20);
    CHECK(lseek(fd, -512, SEEK_CUR) == (8 << 20) - 512);
    CHECK(lseek(fd, -512, SEEK_END) == (8 << 20) - 512);
    CHECK(lseek(fd, 128, SEEK_SET) == 128);
    FAIL(lseek(fd, -129, SEEK_CUR), EINVAL);
    FAIL(lseek(fd, 1, SEEK_END), EINVAL);
    FAIL(lseek(fd, 0, 3), EINVAL);
    CHECK(lseek(fd, 0, SEEK_CUR) == 128);
    static uint8_t send[128 << 10], receive[sizeof(send)];
    for (size_t i = 0; i < sizeof(send); i++) {
        send[i] = i * 37 + (i >> 8);
    }
    struct iovec out[] = {
        {0}, {send, 4072}, {0}, {send + 4072, sizeof(send) - 4072}, {0},
    };
    struct iovec in[] = {
        {receive, 65539}, {receive + 65539, sizeof(receive) - 65539},
    };
    CHECK(pwritev(fd, out, 5, 1024) == (ssize_t)sizeof(send));
    // Some C libraries use pwritev2 for pwritev. Check both ABIs on
    // a raw descriptor, independently of the linked libc.
    const long second = 2 * sizeof(send);
    const int no_append = 32, nowait = 8;
    CHECK(syscall(SYS_pwritev2, fd, out, 5, second, 0, no_append) == (ssize_t)sizeof(send));
    CHECK(syscall(SYS_preadv, fd, in, 2, second, 0) == (ssize_t)sizeof(receive));
    CHECK(!memcmp(send, receive, sizeof(send)));
    memset(receive, 0, sizeof(receive));
    CHECK(syscall(SYS_preadv2, fd, in, 2, second, 0, 0) == (ssize_t)sizeof(receive));
    CHECK(!memcmp(send, receive, sizeof(send)));
    FAIL(syscall(SYS_pwritev2, fd, out, 5, second, 0, nowait), EOPNOTSUPP);
    CHECK(lseek(fd, 0, SEEK_CUR) == 128);
    memset(receive, 0, sizeof(receive));
    out[3].iov_len--;
    FAIL(pwritev(fd, out, 5, 1024), EINVAL);
    CHECK(preadv(fd, in, 2, 1024) == (ssize_t)sizeof(receive));
    CHECK(!memcmp(send, receive, sizeof(send)));
    CHECK(close(fd) == 0);
}

static void set(int cpu, uint64_t id, uint64_t value)
{
    struct kvm_one_reg reg = { .id = id, .addr = (uintptr_t)&value };
    CHECK(ioctl(cpu, KVM_SET_ONE_REG, &reg) == 0);
}

static uint64_t get(int cpu, uint64_t id)
{
    uint64_t value = 0;
    struct kvm_one_reg reg = { .id = id, .addr = (uintptr_t)&value };
    CHECK(ioctl(cpu, KVM_GET_ONE_REG, &reg) == 0);
    return value;
}

static void run(int cpu, struct kvm_run *page, unsigned int expected)
{
    for (int i = 0; i < 1000; i++) {
        int result = ioctl(cpu, KVM_RUN, 0);
        if (result < 0 && errno == EINTR) {
            continue;
        }
        CHECK(result == 0);
        if (page->exit_reason != expected) {
            printf("unexpected exit %u (wanted %u), PC=%llx\n", page->exit_reason,
                   expected, (unsigned long long)get(cpu, CORE(regs.pc)));
            exit(1);
        }
        return;
    }
    CHECK(0 && "no guest progress");
}

// With a userspace interrupt controller the VMM must see each timer
// transition before the next instruction. Its shared page is writable.
static void timers(int cpu, struct kvm_run *r)
{
    const uint64_t pc = get(cpu, CORE(regs.pc));
    set(cpu, KVM_REG_ARM_TIMER_CVAL, 0);
    set(cpu, KVM_REG_ARM_PTIMER_CVAL, 0);
    set(cpu, KVM_REG_ARM_TIMER_CTL, 1);
    r->s.regs.device_irq_level = KVM_ARM_DEV_EL1_VTIMER;
    FAIL(ioctl(cpu, KVM_RUN, 0), EINTR);
    CHECK(r->exit_reason == KVM_EXIT_INTR);
    CHECK(r->s.regs.device_irq_level == KVM_ARM_DEV_EL1_VTIMER);
    set(cpu, KVM_REG_ARM_TIMER_CTL, 3); // mask the virtual timer
    set(cpu, KVM_REG_ARM_PTIMER_CTL, 1);
    FAIL(ioctl(cpu, KVM_RUN, 0), EINTR);
    CHECK(r->s.regs.device_irq_level == KVM_ARM_DEV_EL1_PTIMER);
    set(cpu, KVM_REG_ARM_TIMER_CTL, 0);
    set(cpu, KVM_REG_ARM_PTIMER_CTL, 0);
    FAIL(ioctl(cpu, KVM_RUN, 0), EINTR);
    CHECK(r->s.regs.device_irq_level == 0 && get(cpu, CORE(regs.pc)) == pc);
}

static void preemption(int cpu, struct kvm_run *r)
{
    set(cpu, CORE(regs.pc), 0x10000 + (spin - guest));
    set(cpu, CORE(regs.regs[6]), 0);
    // No I/O or traps. Even a busy EL1 loop must return to the host.
    for (int i = 0; i < 20 && !get(cpu, CORE(regs.regs[6])); ++i) {
        FAIL(ioctl(cpu, KVM_RUN, 0), EINTR);
        CHECK(r->exit_reason == KVM_EXIT_INTR);
    }
    CHECK(get(cpu, CORE(regs.regs[6])) != 0);
    set(cpu, CORE(regs.pc), 0x10000 + (reset_guest - guest));
    run(cpu, r, KVM_EXIT_SYSTEM_EVENT);
    CHECK(r->system_event.type == KVM_SYSTEM_EVENT_RESET);
}

static int controller(int vm, unsigned type)
{
    struct kvm_create_device dev = { .type = type, .flags = KVM_CREATE_DEVICE_TEST };
    CHECK(ioctl(vm, KVM_CREATE_DEVICE, &dev) == 0);
    dev.flags = 0;
    CHECK(ioctl(vm, KVM_CREATE_DEVICE, &dev) == 0);
    return dev.fd;
}

static void attr(int dev, unsigned group, uint64_t type, void *p)
{
    struct kvm_device_attr a = { .group = group, .attr = type, .addr = (uintptr_t)p };
    CHECK(ioctl(dev, KVM_HAS_DEVICE_ATTR, &a) == 0);
    CHECK(ioctl(dev, KVM_SET_DEVICE_ATTR, &a) == 0);
}

static void interrupts(int vm, int cpu, struct kvm_run *r, int size)
{
    int second = ioctl(vm, KVM_CREATE_VCPU, 1);
    CHECK(second >= 0);
    struct kvm_vcpu_init init = {0};
    CHECK(ioctl(vm, KVM_ARM_PREFERRED_TARGET, &init) == 0);
    init.features[0] = (1 << KVM_ARM_VCPU_PSCI_0_2) | (1 << KVM_ARM_VCPU_POWER_OFF);
    CHECK(ioctl(second, KVM_ARM_VCPU_INIT, &init) == 0);
    struct kvm_mp_state state;
    CHECK(ioctl(second, KVM_GET_MP_STATE, &state) == 0 && state.mp_state == KVM_MP_STATE_STOPPED);

    int gic = controller(vm, KVM_DEV_TYPE_ARM_VGIC_V3);
    int its = controller(vm, KVM_DEV_TYPE_ARM_VGIC_ITS);
    uint32_t count = 96;
    uint64_t dist = 0x8000000, redist = 0x80a0000, translator = 0x8080000;
    attr(gic, KVM_DEV_ARM_VGIC_GRP_NR_IRQS, 0, &count);
    attr(gic, KVM_DEV_ARM_VGIC_GRP_CTRL, KVM_DEV_ARM_VGIC_CTRL_INIT, NULL);
    FAIL(ioctl(vm, KVM_CREATE_VCPU, 2), EBUSY);
    attr(gic, KVM_DEV_ARM_VGIC_GRP_ADDR, KVM_VGIC_V3_ADDR_TYPE_DIST, &dist);
    uint64_t bad = dist;
    struct kvm_device_attr address = {
        .group = KVM_DEV_ARM_VGIC_GRP_ADDR, .attr = KVM_VGIC_V3_ADDR_TYPE_REDIST,
        .addr = (uintptr_t)&bad,
    };
    FAIL(ioctl(gic, KVM_SET_DEVICE_ATTR, &address), EINVAL); // overlaps distributor
    bad = redist + 1;
    FAIL(ioctl(gic, KVM_SET_DEVICE_ATTR, &address), EINVAL);
    bad = (1ULL << 40) - 0x20000;
    FAIL(ioctl(gic, KVM_SET_DEVICE_ATTR, &address), EINVAL); // only one vCPU fits
    attr(gic, KVM_DEV_ARM_VGIC_GRP_ADDR, KVM_VGIC_V3_ADDR_TYPE_REDIST, &redist);
    attr(its, KVM_DEV_ARM_VGIC_GRP_CTRL, KVM_DEV_ARM_VGIC_CTRL_INIT, NULL);
    bad = redist + 0x20000;
    address.attr = KVM_VGIC_ITS_ADDR_TYPE;
    FAIL(ioctl(its, KVM_SET_DEVICE_ATTR, &address), EINVAL);
    attr(its, KVM_DEV_ARM_VGIC_GRP_ADDR, KVM_VGIC_ITS_ADDR_TYPE, &translator);

    const int rw = PROT_READ | PROT_WRITE;
    uint8_t *tables = mmap(NULL, 0x20000, rw, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
    CHECK(tables != MAP_FAILED);
    struct kvm_userspace_memory_region slot = {
        .slot = 2, .guest_phys_addr = 0x50000000, .userspace_addr = (uintptr_t)tables,
        .memory_size = 0x20000,
    };
    CHECK(ioctl(vm, KVM_SET_USER_MEMORY_REGION, &slot) == 0);
    // Map device 8, event 1 to LPI 8192 on collection 2 (CPU 0).
    const uint64_t valid = 1ULL << 63;
    const uint64_t commands[][4] = {
        {8 | 8ULL << 32, 0, valid | (slot.guest_phys_addr + 0x3000), 0},
        {9, 0, valid | 2, 0},
        {10 | 8ULL << 32, 1 | 8192ULL << 32, 2, 0},
    };
    memcpy(tables, commands, sizeof(commands));
    tables[0x4000] = 0xa3;
    struct kvm_ioeventfd io = {
        .addr = 0x9000100, .len = 4, .fd = eventfd(0, EFD_NONBLOCK),
        .flags = KVM_IOEVENTFD_FLAG_DATAMATCH, .datamatch = 42,
    };
    CHECK(io.fd >= 0 && ioctl(vm, KVM_IOEVENTFD, &io) == 0);
    struct kvm_irqfd irq = { .fd = eventfd(0, EFD_NONBLOCK), .gsi = 8 };
    CHECK(ioctl(vm, KVM_IRQFD, &irq) == 0);
    set(cpu, CORE(regs.pc), 0x10000 + (irq_guest - guest));
    set(cpu, CORE(regs.regs[0]), dist);
    set(cpu, CORE(regs.regs[1]), redist);
    set(cpu, CORE(regs.regs[2]), translator);
    set(cpu, CORE(regs.regs[3]), slot.guest_phys_addr);
    set(cpu, CORE(regs.regs[4]), io.addr);
    set(cpu, CORE(regs.regs[5]), 0x10000 + (secondary - guest));
    run(cpu, r, KVM_EXIT_MMIO);
    CHECK(r->mmio.is_write && r->mmio.phys_addr == io.addr + 8);
    CHECK(get(cpu, CORE(regs.regs[7])) == sizeof(commands));
    uint64_t v = 0;
    CHECK(eventfd_read(io.fd, &v) == 0 && v == 1);
    CHECK(eventfd_write(irq.fd, 1) == 0);
    struct kvm_msi msi = {
        .address_lo = translator + 0x10040, .data = 1, .devid = 8,
        .flags = KVM_MSI_VALID_DEVID,
    };
    CHECK(ioctl(vm, KVM_SIGNAL_MSI, &msi) == 1);
    CHECK(ioctl(vm, KVM_SIGNAL_MSI, &msi) == 1); // coalesces while pending
    run(cpu, r, KVM_EXIT_SYSTEM_EVENT);
    CHECK(get(cpu, CORE(regs.regs[8])) == 40);
    CHECK(get(cpu, CORE(regs.regs[9])) == 8192);
    CHECK(get(cpu, CORE(regs.regs[10])) == 1023);
    CHECK(get(cpu, CORE(regs.regs[11])) == 0);
    CHECK(ioctl(second, KVM_GET_MP_STATE, &state) == 0 && state.mp_state == KVM_MP_STATE_RUNNABLE);
    struct kvm_run *r2 = mmap(NULL, size, rw, MAP_SHARED, second, 0);
    CHECK(r2 != MAP_FAILED);
    run(second, r2, KVM_EXIT_SYSTEM_EVENT);
    CHECK(get(second, CORE(regs.regs[1])) == 123);
    CHECK(get(second, CORE(regs.regs[2])) == 0x80000001);
    CHECK(munmap(r2, size) == 0 && close(second) == 0);
    io.flags |= KVM_IOEVENTFD_FLAG_DEASSIGN;
    CHECK(ioctl(vm, KVM_IOEVENTFD, &io) == 0 && close(io.fd) == 0);
    irq.flags = KVM_IRQFD_FLAG_DEASSIGN;
    CHECK(ioctl(vm, KVM_IRQFD, &irq) == 0 && close(irq.fd) == 0);
    slot.memory_size = 0;
    CHECK(ioctl(vm, KVM_SET_USER_MEMORY_REGION, &slot) == 0);
    CHECK(ioctl(vm, KVM_SIGNAL_MSI, &msi) == 0);
    CHECK(munmap(tables, 0x20000) == 0);
    CHECK(close(its) == 0 && close(gic) == 0);
}

int main(int argc, char **argv)
{
    CHECK(argc == 2);
    volume();
    int kvm = open("/dev/kvm", O_RDWR | O_CLOEXEC);
    if (!strcmp(argv[1], "off")) {
        CHECK(kvm == -1 && (errno == ENOENT || errno == EACCES));
        puts("KVM unavailable");
        return 0;
    }
    CHECK(kvm >= 0);
    struct stat st;
    CHECK(fstat(kvm, &st) == 0 && S_ISCHR(st.st_mode));
    CHECK(ioctl(kvm, KVM_GET_API_VERSION, 0) == KVM_API_VERSION);
    CHECK(ioctl(kvm, KVM_CHECK_EXTENSION, KVM_CAP_USER_MEMORY) == 1);
    CHECK(ioctl(kvm, KVM_CHECK_EXTENSION, KVM_CAP_ONE_REG) == 1);
    CHECK(ioctl(kvm, KVM_CHECK_EXTENSION, KVM_CAP_ARM_PSCI_0_2) == 1);
    CHECK(ioctl(kvm, KVM_CHECK_EXTENSION, KVM_CAP_ARM_USER_IRQ) == 1);
    CHECK(ioctl(kvm, KVM_CHECK_EXTENSION, 0x7777) == 0);
    FAIL(ioctl(kvm, KVM_RUN, 0), ENOTTY);
    FAIL(ioctl(kvm, KVM_CREATE_VM, 48), EINVAL);
    int vm = ioctl(kvm, KVM_CREATE_VM, 0);
    CHECK(vm >= 0);
    int probe = ioctl(kvm, KVM_CREATE_VM, 36);
    CHECK(probe >= 0 && close(probe) == 0);
    CHECK(ioctl(vm, KVM_CHECK_EXTENSION, KVM_CAP_NR_MEMSLOTS) >= 2);
    FAIL(ioctl(vm, KVM_SET_USER_MEMORY_REGION, NULL), EFAULT);

    const int rw = PROT_READ | PROT_WRITE;
    const size_t page = getpagesize();
    size_t bytes = 2 * page;
    uint8_t *mem = mmap(NULL, bytes, rw, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
    CHECK(mem != MAP_FAILED);
    memcpy(mem, guest, end_guest - guest);
    struct kvm_userspace_memory_region rom = {
        .slot = 1, .guest_phys_addr = 0x10000, .userspace_addr = (uintptr_t)mem,
        .memory_size = page, .flags = KVM_MEM_READONLY,
    };
    CHECK(ioctl(vm, KVM_SET_USER_MEMORY_REGION, &rom) == 0);
    struct kvm_userspace_memory_region ram = rom;
    ram.flags = 0;
    ram.slot = 0;
    ram.userspace_addr += page;
    FAIL(ioctl(vm, KVM_SET_USER_MEMORY_REGION, &ram), EEXIST);
    ram.guest_phys_addr = 0x12345000;
    CHECK(ioctl(vm, KVM_SET_USER_MEMORY_REGION, &ram) == 0);
    FAIL(munmap(mem, bytes), EBUSY);
    FAIL(mprotect(mem, bytes, PROT_READ), EBUSY);

    struct kvm_vcpu_init init = {0};
    CHECK(ioctl(vm, KVM_ARM_PREFERRED_TARGET, &init) == 0);
    int cpu = ioctl(vm, KVM_CREATE_VCPU, 0);
    CHECK(cpu >= 0);
    FAIL(ioctl(vm, KVM_CREATE_VCPU, 0), EEXIST);
    FAIL(ioctl(cpu, KVM_RUN, 0), ENOEXEC);
    init.features[0] |= 1 << KVM_ARM_VCPU_PSCI_0_2;
    CHECK(ioctl(cpu, KVM_ARM_VCPU_INIT, &init) == 0);
    struct kvm_reg_list header = {0};
    FAIL(ioctl(cpu, KVM_GET_REG_LIST, &header), E2BIG);
    CHECK(header.n > 32 && header.n < 1024);
    struct kvm_reg_list *list = calloc(1, sizeof(header) + header.n * sizeof(uint64_t));
    CHECK(list);
    list->n = header.n;
    CHECK(ioctl(cpu, KVM_GET_REG_LIST, list) == 0);
    for (unsigned int i = 0; i < list->n; i++) {
        uint64_t value[2];
        struct kvm_one_reg reg = { .id = list->reg[i], .addr = (uintptr_t)value };
        CHECK(ioctl(cpu, KVM_GET_ONE_REG, &reg) == 0);
    }
    free(list);
    struct kvm_one_reg psr = { .id = CORE(regs.pstate) };
    FAIL(ioctl(cpu, KVM_SET_ONE_REG, &psr), EFAULT);
    uint64_t el2 = 0x3c9;
    psr.addr = (uintptr_t)&el2;
    FAIL(ioctl(cpu, KVM_SET_ONE_REG, &psr), EINVAL);
    CHECK(get(cpu, CORE(regs.pstate)) == 0x3c5);
    set(cpu, CORE(regs.pc), rom.guest_phys_addr);
    set(cpu, CORE(regs.regs[1]), ram.guest_phys_addr);
    set(cpu, CORE(regs.regs[3]), 0x9000018);
    int size = ioctl(kvm, KVM_GET_VCPU_MMAP_SIZE, 0);
    CHECK(size >= (int)sizeof(struct kvm_run));
    struct kvm_run *r = mmap(NULL, size, rw, MAP_SHARED, cpu, 0);
    CHECK(r != MAP_FAILED);
    struct kvm_run *alias = mmap(NULL, size, rw, MAP_SHARED, cpu, 0);
    CHECK(alias != MAP_FAILED);
    alias->immediate_exit = 1;
    FAIL(ioctl(cpu, KVM_RUN, 0), EINTR);
    CHECK(r->immediate_exit == 1 && munmap(alias, size) == 0);
    r->immediate_exit = 0;
    timers(cpu, r);
    run(cpu, r, KVM_EXIT_MMIO);
    CHECK(mem[page] == 42 && get(cpu, CORE(regs.regs[0])) == 42);
    CHECK(!r->mmio.is_write && r->mmio.len == 4 && r->mmio.phys_addr == 0x9000018);
    uint64_t value = 0x1234567887654321ULL;
    memcpy(r->mmio.data, &value, sizeof(value));
    // Malformed output fields must not influence MMIO completion.
    r->mmio.len = 0xff;
    run(cpu, r, KVM_EXIT_MMIO);
    CHECK(r->mmio.is_write && r->mmio.len == 8 && r->mmio.phys_addr == 0x9000020);
    memcpy(&value, r->mmio.data, sizeof(value));
    CHECK(value == 0x87654321);
    run(cpu, r, KVM_EXIT_MMIO);
    CHECK(!r->mmio.is_write && r->mmio.len == 1);
    r->mmio.data[0] = 0xfe;
    run(cpu, r, KVM_EXIT_MMIO);
    CHECK(r->mmio.is_write && r->mmio.len == 4 && r->mmio.phys_addr == rom.guest_phys_addr);
    CHECK(!memcmp(mem, guest, end_guest - guest));
    run(cpu, r, KVM_EXIT_SYSTEM_EVENT);
    CHECK(r->system_event.type == KVM_SYSTEM_EVENT_SHUTDOWN);
    CHECK(get(cpu, CORE(regs.regs[2])) == UINT64_MAX - 1);
    CHECK(get(cpu, CORE(regs.regs[4])) == 0x80000000ul);
    preemption(cpu, r);
    interrupts(vm, cpu, r, size);
    ram.memory_size = 0;
    CHECK(ioctl(vm, KVM_SET_USER_MEMORY_REGION, &ram) == 0);
    CHECK(munmap(mem + page, page) == 0);
    CHECK(close(vm) == 0);
    FAIL(munmap(mem, page), EBUSY);
    CHECK(get(cpu, CORE(regs.regs[9])) == 8192);
    CHECK(munmap(r, size) == 0 && close(cpu) == 0);
    CHECK(munmap(mem, page) == 0 && close(kvm) == 0);
    puts("KVM ok");
    return 0;
}
