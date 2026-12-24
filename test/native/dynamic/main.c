#define _GNU_SOURCE
#include <assert.h>
#include <dlfcn.h>
#include <elf.h>
#include <errno.h>
#include <fcntl.h>
#include <pthread.h>
#include <sched.h>
#include <setjmp.h>
#include <signal.h>
#include <stdio.h>
#include <string.h>
#include <sys/auxv.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>

extern int count(int);
static int (*multiply)(int);

static void *worker(void *p) {
    struct sched_param param = { .sched_priority = -1 };
    pid_t tid = syscall(SYS_gettid);
    // musl's libc wrappers return ENOSYS without entering the kernel.
    assert(syscall(SYS_sched_getscheduler, 0) == SCHED_OTHER);
    assert(syscall(SYS_sched_getparam, tid, &param) == 0 && param.sched_priority == 0);
    assert(syscall(SYS_sched_getscheduler, -1) == -1 && errno == EINVAL);
    assert(syscall(SYS_sched_getscheduler, 0x7fffffff) == -1 && errno == ESRCH);
    assert(count(3) == 43);
    assert(multiply(7) == 42);
    return p;
}

static void libraries(void) {
#ifdef __GLIBC__
    // Verify the versioned symbol directly. clock_gettime on its own can
    // fall back to a syscall even if the vDSO cannot be resolved.
    void *vdso = dlopen("linux-vdso.so.1", RTLD_NOW | RTLD_NOLOAD);
    assert(vdso);
    int (*read_clock)(clockid_t, struct timespec *);
#ifdef __aarch64__
    read_clock = dlvsym(vdso, "__kernel_clock_gettime", "LINUX_2.6.39");
#else
    read_clock = dlvsym(vdso, "__vdso_clock_gettime", "LINUX_2.6");
#endif
    struct timespec now;
    assert(read_clock && read_clock(CLOCK_MONOTONIC, &now) == 0);
    assert(now.tv_nsec >= 0 && now.tv_nsec < 1000000000);
    assert(dlclose(vdso) == 0);
#endif
    assert(count(2) == 42);
    assert(dlopen("/missing.so", RTLD_NOW) == NULL && dlerror() != NULL);
    void *plugin = dlopen("/lib/plugin.so", RTLD_NOW | RTLD_LOCAL);
    if (!plugin)
        fprintf(stderr, "%s\n", dlerror());
    assert(plugin);
    multiply = dlsym(plugin, "multiply");
    assert(multiply && multiply(7) == 42);
    pthread_t thread;
    void *result;
    assert(pthread_create(&thread, NULL, worker, plugin) == 0);
    assert(pthread_join(thread, &result) == 0 && result == plugin);
    assert(count(0) == 42 && multiply(6) == 42);
    assert(dlclose(plugin) == 0);
}

// The interpreter needs to reserve longer mappings than the backing file.
// A whole page past EOF must give SIGBUS until MAP_FIXED replaces it.
static sigjmp_buf resume;
static void on_bus(int sig, siginfo_t *info, void *context) {
    (void)context;
    if (sig != SIGBUS || info->si_code != BUS_ADRERR)
        _exit(88);
    siglongjmp(resume, 1);
}

static void past_eof(void) {
    int fd = open("/test.tmp", O_CREAT | O_RDWR | O_TRUNC, 0600);
    assert(fd >= 0 && write(fd, "x", 1) == 1);
    off_t from = 0, to = 1;
    // Only the low 32 bits of flags are part of the Linux ABI.
    assert(syscall(SYS_copy_file_range, fd, &from, fd, &to, 1UL, 1UL << 32) == 1);
    assert(from == 1 && to == 2);
    char *p = mmap(NULL, 8192, PROT_READ, MAP_PRIVATE, fd, 0);
    assert(p != MAP_FAILED && p[0] == 'x' && p[4095] == 0);
    close(fd);
    unlink("/test.tmp");
    struct sigaction action = { .sa_sigaction = on_bus, .sa_flags = SA_SIGINFO }, old;
    assert(sigaction(SIGBUS, &action, &old) == 0);
    if (!sigsetjmp(resume, 1)) {
        (void)*(volatile char *)(p + 4096);
        _exit(89);
    }
    assert(sigaction(SIGBUS, &old, NULL) == 0);
    assert(mmap(p + 4096, 4096, PROT_READ, MAP_PRIVATE | MAP_ANONYMOUS | MAP_FIXED, -1, 0) == p + 4096);
    assert(p[4096] == 0 && p[0] == 'x');
    assert(munmap(p, 8192) == 0);
}

static void child(void) {
    execl("/bin/child", "child", (char *)NULL);
}

static void private_write(unsigned char *page) {
    assert(mprotect(page, 4096, PROT_NONE) == 0);
    assert(mprotect(page, 4096, PROT_READ | PROT_WRITE) == 0);
    page[0] = 42;
    assert(mprotect(page, 4096, PROT_READ) == 0 && page[0] == 42);
    assert(madvise(page, 4096, MADV_DONTNEED) == 0);
    assert(page[0] == ELFMAG0);
    assert(munmap(page, 4096) == 0);
}

// Map a subrange of an existing snapshot, then change the file in place.
// The new mapping must see the new contents even if the size is unchanged.
static void file_versions(void) {
    int fd = open("/versions", O_CREAT | O_RDWR | O_TRUNC, 0600);
    assert(fd >= 0 && ftruncate(fd, 8192) == 0);
    assert(pwrite(fd, "a", 1, 4096) == 1);
    char *both = mmap(NULL, 8192, PROT_READ, MAP_PRIVATE, fd, 0);
    char *tail = mmap(NULL, 4096, PROT_READ, MAP_PRIVATE, fd, 4096);
    assert(both != MAP_FAILED && tail != MAP_FAILED && tail[0] == 'a');
    assert(pwrite(fd, "b", 1, 4096) == 1);
    char *next = mmap(NULL, 4096, PROT_READ, MAP_PRIVATE, fd, 4096);
    assert(next != MAP_FAILED && close(fd) == 0 && unlink("/versions") == 0);
    assert(next[0] == 'b' && both[4096] == 'a');
    assert(munmap(both, 8192) == 0);
    assert(tail[0] == 'a' && next[0] == 'b');
    assert(munmap(tail, 4096) == 0 && munmap(next, 4096) == 0);
}

// A child can replace its library mappings while its parent still uses
// the originals. Each process stays below the per-process mapping limit.
static void family_mappings(void) {
    enum { span = 128 * 4096 };
    int fd = open("/pages", O_CREAT | O_RDWR | O_TRUNC, 0600);
    assert(fd >= 0 && ftruncate(fd, 2 * span) == 0);
    assert(pwrite(fd, "p", 1, 0) == 1 && pwrite(fd, "c", 1, span) == 1);
    char *base = mmap(NULL, span, PROT_NONE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
    assert(base != MAP_FAILED);
    for (int i = 0; i < span; i += 4096)
        assert(mmap(base + i, 4096, PROT_READ, MAP_PRIVATE | MAP_FIXED, fd, i) == base + i);
    assert(base[0] == 'p');
    pid_t pid = fork();
    assert(pid >= 0);
    if (!pid) {
        for (int i = 0; i < span; i += 4096)
            assert(mmap(base + i, 4096, PROT_READ, MAP_PRIVATE | MAP_FIXED, fd, span + i) == base + i);
        _exit(base[0] == 'c' ? 0 : 1);
    }
    int status;
    assert(waitpid(pid, &status, 0) == pid && WIFEXITED(status) && WEXITSTATUS(status) == 0);
    assert(base[0] == 'p' && munmap(base, span) == 0);
    assert(close(fd) == 0 && unlink("/pages") == 0);
}

int main(int argc, char **argv) {
    assert(argc == 1);
    assert(getauxval(AT_BASE) && getauxval(AT_ENTRY));
    assert(getauxval(AT_PHDR) && getauxval(AT_PHNUM) && getauxval(AT_PHENT) == sizeof(Elf64_Phdr));
    libraries();
    if (!strcmp(argv[0], "child")) {
        assert(!strcmp((char *)getauxval(AT_EXECFN), "/bin/child"));
        puts("dynamic child ok");
        return 0;
    }
    past_eof();
    file_versions();
    family_mappings();
    // Failed exec must leave the current image and CLOEXEC files intact.
    int fd = open("/bin/child", O_RDONLY | O_CLOEXEC);
    assert(fd >= 0 && rename("/lib/loader.so", "/lib/hold.so") == 0);
    child();
    assert(errno == ENOENT);
    int invalid = open("/lib/loader.so", O_WRONLY | O_CREAT | O_EXCL, 0755);
    // This header passes the file size check but the ELF is incomplete.
    Elf64_Ehdr header;
    assert(invalid >= 0 && read(fd, &header, sizeof(header)) == sizeof(header));
    assert(write(invalid, &header, sizeof(header)) == sizeof(header));
    assert(close(invalid) == 0);
    child();
    assert(errno == ENOEXEC);
    assert(unlink("/lib/loader.so") == 0);
    assert(rename("/lib/hold.so", "/lib/loader.so") == 0);
    assert(chmod("/lib/loader.so", 0644) == 0);
    child();
    assert(errno == EACCES);
    assert(chmod("/lib/loader.so", 0755) == 0);
    assert(fcntl(fd, F_GETFD) == FD_CLOEXEC && count(0) == 42);
    // Fault in a whole read-only file page. Neither process can write
    // through the original snapshot when it gains write permission.
    unsigned char *page = mmap(NULL, 4096, PROT_READ, MAP_PRIVATE, fd, 0);
    assert(page != MAP_FAILED && page[0] == ELFMAG0);
    close(fd);
    // A missing dependency is diagnosed by the loader after exec succeeds.
    assert(rename("/lib/libcount.so.1", "/lib/hold.so") == 0);
    pid_t pid = fork();
    assert(pid >= 0);
    if (!pid) {
        child();
        _exit(90);
    }
    int status;
    assert(waitpid(pid, &status, 0) == pid && WIFEXITED(status) && WEXITSTATUS(status) == 127);
    assert(rename("/lib/hold.so", "/lib/libcount.so.1") == 0);
    pid = fork();
    assert(pid >= 0);
    if (!pid) {
        private_write(page);
        assert(count(2) == 44);
        child();
        _exit(90);
    }
    assert(waitpid(pid, &status, 0) == pid && WIFEXITED(status) && WEXITSTATUS(status) == 0);
    assert(page[0] == ELFMAG0);
    private_write(page);
    assert(count(0) == 42);
    puts("dynamic parent ok");
    return 0;
}
