# Kernel notes

## Boot

QEMU loads the Go-linked ELF and enters [`_start`](../kernel/boot_arm64.s) at EL1. The loader initializes the ELF segments, including zeroing BSS. The assembly sets up the kernel stack, Go's `g` register, exception vectors and floating-point access. [`main`](../kernel/main.go) configures the PL011 UART, enables address translation and probes the VirtIO MMIO transports.

The Makefile selects `GOOS=linux GOARCH=arm64` for Go's ELF format and calling convention. It compiles each kernel package directly with `go tool compile` and links [the local runtime](../kernel/runtime) with `go tool link`. There is no host kernel under Wingman. The ARM64 assembly handles boot, registers, exception entry, barriers, MMIO, memory primitives and PSCI shutdown and reset.

The kernel has a fixed stack, static buffers and bounds checks. It has no Go heap, garbage collector, package initialization runner or goroutine scheduler. Keep kernel code allocation-free and initialize state explicitly. Compiler calls that require unsupported runtime services usually fail to link. A failed stack guard or bounds check reaches the diagnostic exception vector. Use `go tool nm build/kernel.elf` and `go tool objdump build/kernel.elf` to locate a reported PC or LR. The runtime relies on Go's internal ABI, so repeat the boot tests after a toolchain upgrade.

## Address space and devices

The current target is a single virtual CPU with GICv2 and a fixed QEMU `virt` memory map. The MMU uses four levels and 4 KiB pages. Kernel code is read-only and executable. The data, stack and device mappings are execute-never. The shell idles with WFI until the UART interrupt is pending.

| Address | Purpose |
| --- | --- |
| `0x08000000` | GICv2 distributor, CPU interface at `+0x10000` |
| `0x09000000` | PL011 serial console |
| `0x09010000` | PL031 real-time clock |
| `0x0a000000` | 32 VirtIO MMIO slots at 512-byte intervals |
| `0x40000000` | Start of RAM, kernel text at `0x40080000` |
| `0x40200000` | Kernel translation tables |
| `0x40400000` | Unmapped stack guard |
| `0x40600000` | 2 MiB kernel stack growing down from `0x40800000` |
| `0x41fff000` | Optional user ELF length and boot mode as two little-endian uint32 values |
| `0x42000000` | Optional raw ELF, up to 96 MiB |
| `0x48000000` – `0x7fffffff` | Demand-allocated process pages and translation tables |

## Storage

[`kernel/virtio.go`](../kernel/virtio.go) negotiates modern VirtIO, sets up a split queue per device and issues one synchronous request at a time. The disk and entropy devices each own a DMA buffer. The block interface transfers 512-byte sectors in requests up to 64 KiB. A read-only disk or one without flush support mounts read-only.

WFS1 occupies 8,208 sectors. [The encoder](../internal/fs/layout.go) uses explicit little-endian fields. Sectors 0–7 and 8–15 hold two directory snapshots. Each has a 64-byte header with an IEEE CRC-32, magic and generation, followed by 63 fixed-size records. The 64 data extents start at sector 16 and each hold 128 sectors. A full volume retains one spare extent for replacement writes.

A mutation writes the new contents to a free extent and flushes the device before publishing a new directory snapshot to the inactive slot. A second flush completes the commit. Rename and removal only change the directory. Mount selects the newest structurally valid snapshot with a matching checksum. Reads verify file data separately. After an ambiguous write or flush error, Wingman disables further writes until remount. This design assumes the device honors flush requests. It has no partitions, directories, timestamps, permissions or secure erase.

## Roomette

The optional build cross-compiles [the launcher](../guest/main.go) as a static Go Linux/arm64 executable using the sibling Roomette checkout. QEMU stages the bytes in guest RAM. Wingman validates the ELF and loads its pages, constructs the initial user stack and auxiliary vector, and enters the process at EL0. The process runs its own normal Go runtime. Roomette compiles its embedded WebAssembly Linux kernel and boots either its BusyBox initramfs or the compressed Debian root from Mola.

Wingman implements a small subset of Linux's ARM64 syscall ABI for this one process. It schedules up to 32 threads on one CPU, saves general and SIMD registers, and handles anonymous memory mappings, page faults, futexes, timer waits, one eventfd and epoll pair, serial I/O and entropy. The ARM virtual timer preempts user threads. Sparse reservations let Roomette reserve a large address range while backing only the pages in use.

This is an experimental environment for trusted builds. The ABI lacks general file access, networking and signal delivery. The runtime starts with asynchronous signal preemption disabled. User faults outside permitted mappings end the process and return to the shell. Roomette requires writable and executable user memory for generated code. There is no support for running arbitrary applications, multiple simultaneous guests or physical boards.
