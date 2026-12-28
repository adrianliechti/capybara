#include <linux/kvm.h>
#include <stdint.h>
#include <stddef.h>
#include <sys/ioctl.h>

#define RAM_BYTES (128U << 20)
#ifdef __aarch64__
#define RAM_BASE 0x40000000U
#else
#define RAM_BASE 0
#endif
#define CHECK(expr) do { if (!(expr)) fail(#expr); } while (0)
_Noreturn void fail(const char *where);
extern int kvm, vm, cpu;
extern unsigned char *ram;
extern struct kvm_run *page;
extern const unsigned char kernel[], kernel_end[], initrd[], initrd_end[];
uint64_t now_us(void);
#define CONSOLE 0x10000000U
void setup(void);
void start_console(void);
void poll_console(int timeout_us);
void interrupts(void);
void console_irq(unsigned level);
int console_mmio(void);
int handle_exit(void);
void dump_state(void);
