// One native process. The KVM ABI is the only guest execution interface.
#define _GNU_SOURCE
#include "machine.h"
#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <time.h>
#include <termios.h>
#include <unistd.h>

__asm__(".section .rodata\n.balign 16\n.global kernel,kernel_end,initrd,initrd_end\n"
        "kernel: .incbin \"/out/kernel\"\nkernel_end:\n"
        "initrd: .incbin \"/out/initrd\"\ninitrd_end:\n.previous");

int kvm, vm, cpu;
unsigned char *ram;
struct kvm_run *page;

_Noreturn void fail(const char *where)
{
    fprintf(stderr, "linux: %s: %s\n", where, strerror(errno));
    exit(1);
}

uint64_t now_us(void)
{
    struct timespec ts;
    CHECK(!clock_gettime(CLOCK_MONOTONIC, &ts));
    return (uint64_t)ts.tv_sec * 1000000 + ts.tv_nsec / 1000;
}

static struct termios saved;
static void restore(void)
{
    tcsetattr(0, TCSANOW, &saved);
}

int main(void)
{
    uint64_t start = now_us(), runs = 0, intr = 0;
    setvbuf(stdout, NULL, _IOLBF, 0);
    CHECK((kvm = open("/dev/kvm", O_RDWR | O_CLOEXEC)) >= 0);
    CHECK(ioctl(kvm, KVM_GET_API_VERSION, 0) == KVM_API_VERSION);
    CHECK((vm = ioctl(kvm, KVM_CREATE_VM, 0)) >= 0);
    ram = mmap(NULL, RAM_BYTES, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
    CHECK(ram != MAP_FAILED);
    struct kvm_userspace_memory_region slot = {
        .guest_phys_addr = RAM_BASE, .userspace_addr = (uintptr_t)ram, .memory_size = RAM_BYTES,
    };
    CHECK(!ioctl(vm, KVM_SET_USER_MEMORY_REGION, &slot));
    CHECK((cpu = ioctl(vm, KVM_CREATE_VCPU, 0)) >= 0);
    int size = ioctl(kvm, KVM_GET_VCPU_MMAP_SIZE, 0);
    CHECK(size >= (int)sizeof(*page));
    page = mmap(NULL, size, PROT_READ | PROT_WRITE, MAP_SHARED, cpu, 0);
    CHECK(page != MAP_FAILED);
    setup();
    if (!tcgetattr(0, &saved)) {
        struct termios raw = saved;
        cfmakeraw(&raw);
        CHECK(!tcsetattr(0, TCSANOW, &raw));
        atexit(restore);
    }
    puts("Starting Linux with /dev/kvm");
#ifdef __aarch64__
    start_console();
#endif
    for (;;) {
#ifndef __aarch64__
        interrupts();
#endif
        runs++;
        if (ioctl(cpu, KVM_RUN, 0) < 0) {
            if (errno == EINTR) { intr++; continue; }
            fail("KVM_RUN");
        }
        if (page->exit_reason == KVM_EXIT_SYSTEM_EVENT &&
            page->system_event.type == KVM_SYSTEM_EVENT_SHUTDOWN) break;
        int status = handle_exit();
        if (status > 0) break;
        if (status < 0) {
            fprintf(stderr, "Linux exit %u detail %#llx %#llx\n", page->exit_reason,
                    (unsigned long long)page->mmio.phys_addr,
                    (unsigned long long)page->internal.data[0]);
            dump_state();
            return 1;
        }
    }
    printf("Linux stopped after %lu ms, %lu runs, %lu interrupted\n",
           (now_us() - start) / 1000, runs, intr);
    return 0;
}
