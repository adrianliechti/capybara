#define _GNU_SOURCE
// VirtIO 1.2 MMIO console. One port, two split queues. The guest writes
// whole buffers and reads completions directly from guest RAM.
#include "machine.h"
#include <errno.h>
#include <linux/virtio_config.h>
#include <linux/virtio_ids.h>
#include <linux/virtio_mmio.h>
#include <linux/virtio_ring.h>
#include <poll.h>
#include <pthread.h>
#include <stdio.h>
#include <string.h>
#include <unistd.h>

enum { RX, TX, MAX_QUEUE = 32 };
struct queue {
    uint64_t desc, avail, used;
    unsigned size, ready;
    uint16_t head, tail;
};
static struct {
    struct queue q[2];
    uint32_t features, driver, version, selected, status, irq;
} dev;

static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
static uint8_t input[4096];
static size_t pos, end;

static void interrupt(unsigned level)
{
    if (dev.irq == level) return;
    dev.irq = level;
    console_irq(level);
}

// Only RAM is accessible, even if a guest races a descriptor update.
static void *buffer(uint64_t addr, size_t len, unsigned align)
{
    CHECK(!(addr & (align - 1)) && len <= RAM_BYTES && addr - RAM_BASE <= RAM_BYTES - len);
    return ram + (addr - RAM_BASE);
}

static void drain(unsigned index)
{
    struct queue *q = &dev.q[index];
    if (!q->ready || !(dev.status & VIRTIO_CONFIG_S_DRIVER_OK)) return;
    unsigned n = q->size;
    struct vring_desc *desc = buffer(q->desc, n * sizeof(*desc), 16);
    struct vring_avail *a = buffer(q->avail, 4 + 2*n, 2);
    struct vring_used *u = buffer(q->used, 4 + 8*n, 4);
    uint16_t limit = __atomic_load_n(&a->idx, __ATOMIC_ACQUIRE);
    CHECK((uint16_t)(limit - q->head) <= n);
    uint16_t before = q->tail;
    while (q->head != limit && (index == TX || pos != end)) {
        unsigned first = a->ring[q->head++ % n], next = first, written = 0;
        for (unsigned i = 0; ; i++) {
            CHECK(i < n && next < n);
            struct vring_desc d = desc[next];
            CHECK(!(d.flags & VRING_DESC_F_INDIRECT));
            CHECK(!!(d.flags & VRING_DESC_F_WRITE) == (index == RX));
            uint8_t *p = buffer(d.addr, d.len, 1);
            if (index == TX) {
                CHECK(fwrite(p, 1, d.len, stdout) == d.len);
            } else {
                size_t bytes = end - pos;
                if (bytes > d.len) bytes = d.len;
                memcpy(p, input + pos, bytes);
                written += bytes;
                pos += bytes;
            }
            if (!(d.flags & VRING_DESC_F_NEXT)) break;
            next = d.next;
        }
        u->ring[q->tail++ % n] = (struct vring_used_elem){first, written};
    }
    if (before == q->tail) return;
    __atomic_store_n(&u->idx, q->tail, __ATOMIC_RELEASE);
    if (index == TX) CHECK(!fflush(stdout));
    // Pair with the driver enabling callbacks and rechecking used.idx.
    __atomic_thread_fence(__ATOMIC_SEQ_CST);
    if (!(__atomic_load_n(&a->flags, __ATOMIC_RELAXED) & VRING_AVAIL_F_NO_INTERRUPT))
        interrupt(1);
}

// Drivers can program either half first, including after a queue reset.
static void address(uint64_t *addr, unsigned high, uint32_t value)
{
    unsigned shift = high ? 32 : 0;
    *addr = (*addr & ~((uint64_t)UINT32_MAX << shift)) | (uint64_t)value << shift;
}

static uint32_t access_register(unsigned reg, int write, uint32_t value)
{
    struct queue *q = dev.selected < 2 ? &dev.q[dev.selected] : NULL;
    if (!write) {
        switch (reg) {
        case VIRTIO_MMIO_MAGIC_VALUE: return 0x74726976;
        case VIRTIO_MMIO_VERSION: return 2;
        case VIRTIO_MMIO_DEVICE_ID: return VIRTIO_ID_CONSOLE;
        case VIRTIO_MMIO_VENDOR_ID: return 0x43505942;
        case VIRTIO_MMIO_DEVICE_FEATURES: return dev.features == 1 ? 1 : 0; // VERSION_1
        case VIRTIO_MMIO_QUEUE_NUM_MAX: return q ? MAX_QUEUE : 0;
        case VIRTIO_MMIO_QUEUE_READY: return q ? q->ready : 0;
        case VIRTIO_MMIO_INTERRUPT_STATUS: return dev.irq;
        case VIRTIO_MMIO_STATUS: return dev.status;
        default: return 0;
        }
    }
    switch (reg) {
    case VIRTIO_MMIO_DEVICE_FEATURES_SEL: dev.features = value; break;
    case VIRTIO_MMIO_DRIVER_FEATURES_SEL: dev.driver = value; break;
    case VIRTIO_MMIO_DRIVER_FEATURES:
        if (dev.driver == 1) dev.version = value & 1;
        break;
    case VIRTIO_MMIO_QUEUE_SEL: dev.selected = value; break;
    case VIRTIO_MMIO_QUEUE_NOTIFY:
        if (value < 2) drain(value);
        break;
    case VIRTIO_MMIO_INTERRUPT_ACK: interrupt(dev.irq & ~value); break;
    case VIRTIO_MMIO_STATUS:
        if (!value) {
            interrupt(0);
            memset(&dev, 0, sizeof(dev));
        } else {
            dev.status = value;
            if (!dev.version) dev.status &= ~VIRTIO_CONFIG_S_FEATURES_OK;
            drain(RX);
        }
        break;
    case VIRTIO_MMIO_QUEUE_READY:
        if (q) {
            CHECK(!value || (q->size && q->size <= MAX_QUEUE && !(q->size & (q->size - 1))));
            q->ready = value & 1;
        }
        break;
    default:
        if (!q || q->ready) break;
        switch (reg) {
        case VIRTIO_MMIO_QUEUE_NUM: q->size = value; break;
        case VIRTIO_MMIO_QUEUE_DESC_LOW: address(&q->desc, 0, value); break;
        case VIRTIO_MMIO_QUEUE_DESC_HIGH: address(&q->desc, 1, value); break;
        case VIRTIO_MMIO_QUEUE_AVAIL_LOW: address(&q->avail, 0, value); break;
        case VIRTIO_MMIO_QUEUE_AVAIL_HIGH: address(&q->avail, 1, value); break;
        case VIRTIO_MMIO_QUEUE_USED_LOW: address(&q->used, 0, value); break;
        case VIRTIO_MMIO_QUEUE_USED_HIGH: address(&q->used, 1, value); break;
        }
    }
    return 0;
}

#ifdef __aarch64__
static pthread_cond_t consumed = PTHREAD_COND_INITIALIZER;

// A vCPU sleeping in WFI may have no timer armed. A blocking tty read
// delivers an SPI directly, even when the machine is completely idle.
static void *receive(void *unused)
{
    (void)unused;
    for (;;) {
        ssize_t n = read(0, input, sizeof(input));
        if (n < 0 && errno == EINTR) continue;
        if (n <= 0) return NULL;
        pthread_mutex_lock(&lock);
        pos = 0;
        end = n;
        drain(RX);
        while (pos != end) pthread_cond_wait(&consumed, &lock);
        pthread_mutex_unlock(&lock);
    }
}
void start_console(void)
{
    pthread_t thread;
    CHECK(!pthread_create(&thread, NULL, receive, NULL));
}
#else
// The userspace PIC already has to wait for the PIT on HLT. Include
// the terminal in that wait instead of running a second thread.
void poll_console(int timeout_us)
{
    struct pollfd p = {.fd = pos == end ? 0 : -1, .events = POLLIN};
    struct timespec timeout = {.tv_nsec = timeout_us * 1000L};
    if (ppoll(&p, 1, &timeout, NULL) <= 0 || !(p.revents & POLLIN)) return;
    ssize_t n = read(0, input, sizeof(input));
    if (n > 0) {
        pos = 0;
        end = n;
        drain(RX);
    }
}
#endif

int console_mmio(void)
{
    uint64_t offset = page->mmio.phys_addr - CONSOLE;
    if (offset >= 4096 || (offset & 3) || page->mmio.len != 4) return -1;
    uint32_t value;
    memcpy(&value, page->mmio.data, 4);
    pthread_mutex_lock(&lock);
#ifdef __aarch64__
    int waiting = pos != end;
#endif
    value = access_register(offset, page->mmio.is_write, value);
#ifdef __aarch64__
    if (waiting && pos == end) pthread_cond_signal(&consumed);
#endif
    pthread_mutex_unlock(&lock);
    memcpy(page->mmio.data, &value, 4);
    return 0;
}
