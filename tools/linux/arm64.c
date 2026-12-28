#include "machine.h"
#include <stdio.h>
#include <string.h>

__asm__(".section .rodata\n.global dtb,dtb_end\n"
        "dtb: .incbin \"/out/guest.dtb\"\ndtb_end:\n.previous");
extern const unsigned char dtb[], dtb_end[];
#define REG(r) (KVM_REG_ARM64 | KVM_REG_SIZE_U64 | KVM_REG_ARM_CORE | KVM_REG_ARM_CORE_REG(r))

static void set(uint64_t id, uint64_t value)
{
    struct kvm_one_reg reg = { .id = id, .addr = (uintptr_t)&value };
    CHECK(!ioctl(cpu, KVM_SET_ONE_REG, &reg));
}
static void attr(int fd, unsigned group, uint64_t type, void *data)
{
    struct kvm_device_attr a = { .group = group, .attr = type, .addr = (uintptr_t)data };
    CHECK(!ioctl(fd, KVM_SET_DEVICE_ATTR, &a));
}
void setup(void)
{
    struct kvm_vcpu_init init;
    CHECK(!ioctl(vm, KVM_ARM_PREFERRED_TARGET, &init));
    init.features[0] |= 1 << KVM_ARM_VCPU_PSCI_0_2;
    CHECK(!ioctl(cpu, KVM_ARM_VCPU_INIT, &init));
    struct kvm_create_device gic = { .type = KVM_DEV_TYPE_ARM_VGIC_V3 };
    CHECK(!ioctl(vm, KVM_CREATE_DEVICE, &gic));
    uint64_t dist = 0x08000000, redist = 0x080a0000;
    attr(gic.fd, KVM_DEV_ARM_VGIC_GRP_ADDR, KVM_VGIC_V3_ADDR_TYPE_DIST, &dist);
    attr(gic.fd, KVM_DEV_ARM_VGIC_GRP_ADDR, KVM_VGIC_V3_ADDR_TYPE_REDIST, &redist);
    attr(gic.fd, KVM_DEV_ARM_VGIC_GRP_CTRL, KVM_DEV_ARM_VGIC_CTRL_INIT, NULL);
    CHECK(kernel_end - kernel < 94 << 20 && initrd_end - initrd < 16 << 20 &&
          dtb_end - dtb < 2 << 20);
    memcpy(ram + (2 << 20), kernel, kernel_end - kernel);
    memcpy(ram + (96 << 20), initrd, initrd_end - initrd);
    memcpy(ram + (112 << 20), dtb, dtb_end - dtb);
    set(REG(regs.regs[0]), RAM_BASE + (112 << 20));
    set(REG(regs.pc), RAM_BASE + (2 << 20));
    set(REG(regs.pstate), 0x3c5);
}
void console_irq(unsigned level)
{
    struct kvm_irq_level line = {
        .irq = (KVM_ARM_IRQ_TYPE_SPI << KVM_ARM_IRQ_TYPE_SHIFT) | 33, .level = level,
    };
    CHECK(!ioctl(vm, KVM_IRQ_LINE, &line));
}
int handle_exit(void)
{
    return page->exit_reason == KVM_EXIT_MMIO ? console_mmio() : -1;
}
void dump_state(void)
{
    uint64_t pc = 0;
    struct kvm_one_reg reg = { .id = REG(regs.pc), .addr = (uintptr_t)&pc };
    if (!ioctl(cpu, KVM_GET_ONE_REG, &reg)) fprintf(stderr, "PC %#lx\n", pc);
}
