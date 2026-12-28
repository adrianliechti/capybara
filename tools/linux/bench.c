// A small in-guest CPU and anonymous memory workload.
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <time.h>
static uint64_t ns(void)
{
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (uint64_t)ts.tv_sec * 1000000000 + ts.tv_nsec;
}
int main(void)
{
    size_t count = 16 * 1024 * 1024 / sizeof(uint64_t);
    volatile uint64_t *p = malloc(count * sizeof(*p));
    if (!p) return 1;
    uint64_t a = ns(), x = 1;
    for (size_t i = 0; i < 10000000; i++) x = x * 6364136223846793005ULL + 1;
    uint64_t b = ns();
    for (size_t i = 0; i < count; i++) p[i] = i ^ x;
    uint64_t c = ns();
    for (int j = 0; j < 8; j++)
        for (size_t i = 0; i < count; i++) x += p[i];
    uint64_t d = ns();
    printf("cpu=%lu us fault+store=%lu us read128MiB=%lu us checksum=%lx\n",
           (b-a)/1000, (c-b)/1000, (d-c)/1000, x);
    free((void *)p);
}
