# Kernel scaling

For the latest ARM64 results, see [Capybara and Linux](parallel-performance.md). The runs below document earlier scheduler, memory and TCP experiments.

[Independent pipes](../kernel/pipe.go) and selected system calls can now run on different CPUs at the same time. [Copy-on-write](../kernel/cow.go) lets a child start without copying its parent's entire working set. [TCP](../internal/netstack/window.go) can borrow larger buffers on a delayed path. In the original comparison Linux led on eight-worker pipes, changes to the process-wide file creation mask, launches from large parents and direct TCP from VM to VM. A [follow-up on `umask`](#sharing-one-file-creation-mask) measures the effect of exchanging that mask atomically.

## Comparison with Linux

These are medians from fresh ARM64 QEMU guests on one Apple M4 Max on 30 December 2026. Each VM had 2 GiB of RAM, hardware acceleration through HVF and the same CPU count as its counterpart. The control used Linux 7.0.14-linuxkit booted directly in QEMU. The Capybara measurements used the native kernel. The tools were Go 1.27.5 and QEMU 11.2.0. Each application executable was identical across the two Capybara kernels and Linux. The run order rotated. Timings exclude boot, and VM scheduling still contributes to the spread.

**Before** is `debdea8` with only the benchmark harness brought forward. It already includes the earlier pipe wakeup and Ethernet fixes. **Revised** is [`44c7dcd`](https://github.com/adrianliechti/capybara/commit/44c7dcde49e2c71276275dfaca940d117190c1d0), including the earlier [scaling snapshot](https://github.com/adrianliechti/capybara/commit/e5724d836e7fff300162543cc999a1264bc9949c). The main ARM64 tables use that complete commit. Separate diagnostic runs applied the performance changes in isolation, omitting intervening disk changes. See [how to repeat the tests](#repeat-the-tests) for the exact workloads. The results describe these workloads on this machine. A direct QEMU pair does not establish a physical NIC's maximum speed.

### Independent work and serialization

Rates are millions of verified operations per second across all workers. One pipe operation is a complete 1 KiB write, read and byte comparison on a worker's own pipe. The other rows count raw system calls. Each worker count used as many virtual CPUs as workers. Each system ran six times, covering all six possible boot orders of the three systems.

| Operation | Workers | Before | Revised | Linux |
| --- | ---: | ---: | ---: | ---: |
| `getpid` | 4 | 12.66 | 57.10 | 40.28 |
| `getpid` | 8 | 7.64 | 111.71 | 75.56 |
| `clock_gettime` | 4 | 8.73 | 36.07 | 30.76 |
| `clock_gettime` | 8 | 5.60 | 65.88 | 57.57 |
| `F_GETFD` | 4 | 11.07 | 49.88 | 33.15 |
| `F_GETFD` | 8 | 8.11 | 86.60 | 58.07 |
| `F_SETFD` | 4 | 10.29 | 38.00 | 8.62 |
| `F_SETFD` | 8 | 7.54 | 40.83 | 5.52 |
| `F_SETFL` | 4 | 10.65 | 46.97 | 33.97 |
| `F_SETFL` | 8 | 7.76 | 82.38 | 60.37 |
| `umask` | 4 | 10.03 | 10.70 | 23.48 |
| `umask` | 8 | 5.81 | 6.25 | 22.56 |
| Pipe round trip | 4 | 1.25 | 13.98 | 11.31 |
| Pipe round trip | 8 | 0.95 | 13.07 | 16.95 |

At four workers, the median pipe rate rose 11.19×. The middle half of runs ranged from 13.59 to 14.31 million round trips/s on Capybara and 9.25 to 11.78 million on Linux.

A separate comparison applied the performance changes to `debdea8` in isolation. It omitted intervening storage changes. With four workers, nine boots per system gave 14.06 million pipe round trips/s on Capybara and 11.71 million on Linux. With eight workers, six boots per system gave 13.04 million and 16.56 million. Treat small differences between batches with care. The host can schedule the VM threads differently on each boot.

`getpid` can return from the calling thread's state. `clock_gettime` enters the kernel here, bypassing the vDSO. `F_SETFD` changes one descriptor's close-on-exec bit. `F_SETFL` replaces the two mutable bits of the open description in one aligned store. Duplicates and children that share it see the same status. Each benchmark worker used its own pipe. The [regression program](../test/native/scale.go) also checks updates through duplicates during I/O and inheritance across a fork. During development the four-worker `F_SETFL` test reached 9.34 million calls/s while it still took the global lock. Both Capybara versions in this table took the global lock for `umask`. Throughput fell as the worker count increased from four to eight.

For a separate diagnostic, temporary counters ran for five boots with four CPUs on each isolated Capybara build. Across 1,000 pipe round trips the VM took the global lock about 2,005 times before and 9 times after the change. The count includes runtime activity. The fast path requires resident buffers and complete transfers of at most 4 KiB, with no waiting thread or notification to service. The [ordinary path](../kernel/fileio.go) still handles faults, blocking, partial transfers and wakeups.

### Sharing one file creation mask

On the [merged kernel](https://github.com/adrianliechti/capybara/commit/2007ae73f7261acd8198031698d6cf7a51eec414), an eight-CPU guest repeated the gap in the original table. One worker made 12.54 million `umask` calls/s on Capybara and 11.84 million on Linux. Eight workers made 6.45 million in total on Capybara and 22.11 million on Linux.

The [new syscall path](../kernel/cpu.go) uses an atomic exchange of the process’s mask, as [Linux does](https://github.com/torvalds/linux/blob/v7.0/kernel/sys.c#L1853-L1857). In a separate diagnostic over six boots per Capybara build, all 2.4 million calls previously went through the global lock. With the exchange, the median was 9,222 calls (0.38%). The scheduler still takes control after at most 255 direct calls.

For the longer check, each worker alternated `0022` and `0077` three million times on the same process. All rows used eight virtual CPUs. Rates are median millions of verified calls per second across twelve boots per system, rotating the order twice through all six permutations. The systems ran the same executable under the conditions above.

| Workers | Merged `2007ae7` | With exchange | Linux |
| ---: | ---: | ---: | ---: |
| 1 | 11.42 | 13.71 | 10.45 |
| 2 | 11.03 | 21.05 | 15.36 |
| 4 | 8.73 | 24.95 | 23.39 |
| 8 | 5.85 | 19.75 | 17.66 |

At eight workers the exchange improved throughput 3.37×. Runs ranged from 19.05 to 20.48 million calls/s with the exchange and 16.88 to 18.06 million on Linux. The ordinary 300,000-call benchmark gave 5.87, 19.93 and 17.21 million calls/s in the same column order over six boots. Linux reached 22.74 million calls/s in the fastest boot of a separate twelve-round batch. Both systems still contend on one shared word. These rates measure repeated changes to the mask. They do not predict how much faster an application will create files.

### Computation and memory

These controls used six more boots per system at each CPU count. Each worker ran 100 million iterations of the same integer loop. The first-write test divided a fresh 128 MiB private mapping among the workers. Each worker wrote one byte per 4 KiB page to bring the pages into memory. The copy test used two already resident 128 MiB buffers and copied 1 GiB of payload in all. The timer excluded setup, verification and release.

| Workload | Workers | Before | Revised | Linux |
| --- | ---: | ---: | ---: | ---: |
| Integer loop, million iterations/s | 4 | 2644.12 | 2636.63 | 2578.46 |
| Integer loop, million iterations/s | 8 | 5162.58 | 5149.70 | 4738.23 |
| First write, million pages/s | 4 | 2.42 | 2.66 | 5.32 |
| First write, million pages/s | 8 | 2.22 | 2.37 | 4.85 |
| Resident copy, GiB/s | 4 | 104.90 | 95.71 | 112.32 |
| Resident copy, GiB/s | 8 | 127.20 | 122.82 | 129.27 |

The four-worker integer rates were within 3% of each other. First writes exposed a different limit. With eight workers the revised Capybara handled about half as many fresh pages per second as Linux. [Page faults](../kernel/process.go) still return to the kernel lock for mapping and allocation. These times include the cost of backing and clearing memory as well as any wait for that lock.

For large buffers, applications can ask for 2 MiB pages with `MADV_HUGEPAGE`. A separate test compared two 128 MiB anonymous ranges aligned to 2 MiB. It touched each at 4 KiB intervals after `MADV_DONTNEED`. Each boot alternated which range went first over six timed passes after warmup. The table shows median milliseconds across six boots. Lower is better.

| Workers | Page hint | Before | Revised | Linux |
| ---: | --- | ---: | ---: | ---: |
| 4 | Normal | 10.73 | 8.43 | 5.57 |
| 4 | Large | 0.67 | 0.63 | 0.67 |
| 8 | Normal | 14.06 | 13.88 | 5.53 |
| 8 | Large | 0.70 | 0.73 | 0.93 |

The hint suits dense, aligned buffers. A sparse application that touches only one page in each block could pay for large allocations it barely uses. Actual backing depends on alignment and free memory.

### Launch cost and physical memory

Lower values are better. Each boot timed 20 launches after a warmup. The parent touched every 4 KiB page of the extra mapping before starting `/proc/self/exe` and waiting for each child. The latency columns show milliseconds per child on four CPUs. Separate diagnostic boots sampled the low point of free physical memory on every allocation. The last two columns give the median extra MiB used above the already resident parent during the 20 launches.

| Extra parent MiB | Before ms | Revised ms | Linux ms | Before peak MiB | Revised peak MiB |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 0 | 0.386 | 0.332 | 0.366 | 3.73 | 1.98 |
| 16 | 1.087 | 0.339 | 0.282 | 19.88 | 2.00 |
| 64 | 3.230 | 0.405 | 0.334 | 68.12 | 2.01 |
| 128 | 6.200 | 0.536 | 0.327 | 132.24 | 2.00 |

This measures the full launch and wait. [Go's Linux launcher](https://go.dev/src/syscall/exec_linux.go) requests `CLONE_VM` and `CLONE_VFORK` for this operation. [Linux](https://man7.org/linux/man-pages/man2/clone.2.html) lets the child use the parent's address space until exec or exit. [Capybara](../kernel/fork.go) suspends the caller and creates a private snapshot to protect other threads if the launch fails. Copy-on-write saves the data copy, while the page tables still cost time and memory.

In a different stress test the parent kept a touched 128 MiB mapping while it held 62 children open. The three four-CPU ARM64 runs used a median of 50.9 MiB of additional physical memory. The next child had to fail cleanly. The [regression program](../test/native/scale.go) also forces two partial forks to run out of page-table memory, checks the original data and verifies a later fork succeeds.

The machine now allows 63 process slots and up to 4,096 descriptor numbers per native process. Open descriptions have a separate limit of 4,096 per family, shared by duplicates and children. Private guest networks and shadow MMU banks remain limited to 12 each. See [native limits](native.md#process-and-system-call-benchmarks) and the [kernel design](kernel.md) for the memory and scheduling constraints.

### Sparse mappings and AMD64

The [unmap path](../kernel/memory.go) now looks up each 2 MiB leaf table once and visits only the relevant entries in it. Partial changes to a large page still split it first. The regression checks both edges of a protected or discarded range, the neighboring pages and failed forks.

A separate test reserved 120 GiB of virtual addresses and touched one page every 2 MiB. It timed only `munmap` after two intentionally failed forks. The table shows median milliseconds over three fresh four-CPU boots per build, using the same application executable. Lower is better.

| QEMU guest | Snapshot `e5724d8` | With pacing and file flags | With the new page table walk |
| --- | ---: | ---: | ---: |
| ARM64, HVF | 129.16 | 134.64 | 14.46 |
| AMD64, TCG | 1,555.17 | 15,539.73 | 148.89 |

The intermediate AMD64 build showed a large slowdown under software emulation. The source of the variation in TCG is uncertain. In a separate four-boot AMD64 comparison against `debdea8`, four-worker pipe throughput went from 0.067 to 0.977 million round trips/s, `F_SETFL` from 2.56 to 4.46 million calls/s and 128 MiB launch time from 123.41 to 65.71 ms. These are comparisons between Capybara revisions on the same emulator. The Linux control was ARM64 only.

### TCP and queue depth

Each system ran as both ends of a private Ethernet link between two four-CPU VMs. The same [TCP program](../test/netbench/main.go) used two Go processors per endpoint. Each row is median payload in Mbit/s at the listening guest across three fresh pairs. The listener sent the stated MiB in total, divided across its streams. Every transfer checked the received bytes. The Linux image reported CUBIC with [selective acknowledgments](https://www.rfc-editor.org/rfc/rfc2018.html) enabled.

Direct runs used a Unix socket between QEMU processes. In the other rows the [relay](../test/netbench_link_test.go) limited each direction to 1,000 Mbit/s and added half the stated round trip time each way. Its queues are measured in the wire time of full Ethernet frames. QEMU and the host add latency of their own.

| Added round trip | Queue frames | MiB | Streams | Before | Revised | Linux |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Direct | – | 128 | 1 | 1,974.5 | 2,853.3 | 6,799.4 |
| Direct | – | 128 | 4 | 1,920.9 | 3,259.9 | 6,663.3 |
| 0.7 ms | 64 | 64 | 1 | 738.4 | 775.1 | 900.7 |
| 0.7 ms | 64 | 64 | 4 | 935.9 | 938.6 | 923.2 |
| 10 ms | 64 | 16 | 1 | 60.4 | 399.5 | 97.2 |
| 10 ms | 64 | 16 | 4 | 85.0 | 502.1 | 153.5 |
| 10 ms | 256 | 16 | 1 | 61.3 | 418.1 | 504.7 |
| 10 ms | 256 | 16 | 4 | 90.1 | 497.9 | 594.1 |
| 10 ms | 1,024 | 16 | 1 | 61.6 | 411.9 | 615.6 |
| 10 ms | 1,024 | 16 | 4 | 90.5 | 497.0 | 607.8 |
| 10 ms | 4,096 | 16 | 1 | 60.1 | 409.9 | 592.3 |
| 10 ms | 4,096 | 16 | 4 | 89.0 | 501.3 | 683.9 |
| 10 ms | 64 | 64 | 1 | 62.1 | 697.8 | 134.7 |
| 10 ms | 64 | 64 | 4 | 88.0 | 699.1 | 228.1 |
| 10 ms | 4,096 | 64 | 1 | 61.7 | 617.3 | 833.6 |
| 10 ms | 4,096 | 64 | 4 | 89.5 | 689.7 | 840.4 |

The direction of the comparison changed with queue depth. In the 16 MiB tests with 10 ms added, a 64-frame queue favored Capybara. Linux led by 256 frames. The relay discarded no frames across the three revised pairs with the 64-frame queue. The Linux median was 1,008 drops per pair across all five stages, including reverse transfers and duplex. A larger queue can also add latency. At 1 Gbit/s, 4,096 full frames take about 50 ms to transmit.

The Linux single-stream runs with 1,024 frames varied from 189 to 624 Mbit/s, including a slow run with no sender retransmissions. The table keeps all three runs. On the direct path Linux still delivered more than twice the single-stream throughput of the revision. On the 0.7 ms gigabit path both systems delivered over 920 Mbit/s with four streams.

A gigabit link with a 10 ms round trip needs about 1.25 MB in flight. A single sender on the old kernel could hold at most 88 KiB in its transmit ring. On a delayed path each new ring can grow to 2 MiB. Additional buffers share a 16 MiB budget per host and 32 MiB per machine. Short paths and inactive sockets keep their small rings. The [kernel notes](kernel.md#networking) cover placement, memory pressure, pacing and recovery.

### Keeping the Linux peer fixed

The Linux guest always connected to a Capybara listener. These runs used the performance changes in isolation. Each row shows a single stream. These are medians in Mbit/s over four fresh pairs per path. The added delay, queue sizes and sample sizes match the corresponding rows above.

| Path | Before to Linux | Revised to Linux | Linux to before | Linux to revised |
| --- | ---: | ---: | ---: | ---: |
| Direct | 2,601.9 | 3,827.8 | 2,709.3 | 3,394.4 |
| 0.7 ms, 64 frames | 767.5 | 794.5 | 779.5 | 835.9 |
| 10 ms, 64 frames, 16 MiB | 59.4 | 397.6 | 86.7 | 80.0 |
| 10 ms, 4,096 frames, 16 MiB | 59.7 | 393.5 | 87.1 | 596.2 |
| 10 ms, 64 frames, 64 MiB | 61.9 | 687.0 | 86.6 | 115.5 |

In the 16 MiB transfer with 10 ms added and 64 frames, the Linux sender reported a median of 46 retransmissions with the revised receiver, up from one. Its median goodput fell about 8%. All four revised runs were slower. With 64 MiB on that path, median goodput rose 33%. On a separate 100 Mbit/s link with 10 ms added, four streams carrying 4 MiB from Linux together fell from 87.0 to 76.6 Mbit/s. The gains depend on the direction, queue and transfer length.

In a separate Linux-only check, we read back the VirtIO feature settings at both ends for four pairs per path and mode. TCP segmentation offload and generic segmentation offload were already off. Switching off [generic receive offload](https://docs.kernel.org/networking/segmentation-offloads.html) changed the direct single-stream median from 6,492 to 6,374 Mbit/s. That small change leaves most of the direct gap unexplained. On the delayed 16 MiB path with 64 frames the same change raised the Linux median from 86 to 98 Mbit/s. The main tables use the default settings.

**What pacing costs.** Two deterministic sweeps of the Capybara stack covered 3,150 combinations of rate, delay, direction, stream count and clock step. The snapshot dropped 674 frames in 45 cases. The revision dropped none. The geometric mean of the per-case throughput ratios was 0.956, a 4.4% cost. A separate 504-case sweep with larger transfers went from 816 drops in 36 cases to 25 drops in four cases. All four remaining cases used 12 or 16 streams with 64 ms of added round-trip delay. The simulations used 64-frame queues. They exclude device drivers and VM scheduling. Burst losses remain possible on real hardware.

### Application compatibility

The same Linux ARM64 executable tried 19 selected operations on each kernel. Both Capybara revisions succeeded on the same eight. The Linux control succeeded on all 19. These checks target specific gaps and do not measure the fraction of Linux software that will run.

| Result in native Capybara | Operations |
| --- | --- |
| Worked | Private file mapping, shared anonymous mapping, `flock`, symbolic link, `eventfd`, `epoll`, Unix socket pair and a nonempty `/proc/self/auxv` |
| Unsupported or absent | Shared file mapping, hard link, `inotify` watch, `memfd`, `timerfd`, `pidfd_open` on self, opening `/dev/ptmx`, binding IPv6 loopback, reading `/proc/self/status`, `/proc/meminfo` or `/proc/self/mountinfo` |

The program observed soft and hard descriptor limits of 512 and 512 before, 4,096 and 4,096 after, and 4,095 and 4,096 in this Linux guest. A higher descriptor limit does not add file watching, shared file writeback or pseudo-terminals.

## Repeat the tests

Run the Capybara tests in a clean checkout with the [normal build tools](../README.md). The commands below use ARM64. Set `ARCH=amd64` for the other architecture and `CPUS=8` for the larger worker counts. To compare kernels, keep the machine, guest RAM, application ELF, CPU count and network path fixed. Save individual runs and compare medians across fresh boots. Use the [native benchmarks](native.md#process-and-system-call-benchmarks) and the [network guide](network-performance.md) for other sizes and device models.

```sh
make ARCH=arm64 CPUS=4 MEMORY=2048 bench-scale SCALE_RUNS=9
make ARCH=arm64 CPUS=8 MEMORY=2048 bench-scale SCALE_CALL=umask SCALE_RUNS=12
make ARCH=arm64 CPUS=4 MEMORY=2048 bench-pipe PIPE_RUNS=9
make ARCH=arm64 CPUS=4 MMU=shadow test-scale SCALE_RUNS=3
go test -count=1 -run '^TestTCP(SACK|Window|BurstRecovery)' ./internal/netstack
go test -count=1 -tags=integration -run '^TestLink' ./test
make ARCH=arm64 CPUS=4 MEMORY=2048 bench-net-pair NET_RATE=1000 NET_DELAY_US=5000 NET_QUEUE=64 NET_MIB=16 NET_RUNS=3
make ARCH=arm64 CPUS=4 MEMORY=2048 bench-net-pair NET_RATE=1000 NET_DELAY_US=5000 NET_QUEUE=4096 NET_MIB=16 NET_RUNS=3
```

For the Linux control we used the same core count, a QEMU `virt` machine with GICv3 and one VirtIO MMIO network device. Run the static Linux ARM64 programs from `test/bench` and `test/netbench` with the CPU and transfer settings above. Compare the executable bytes before comparing their results. For TCP, run each end in a separate VM. The listener starts timing after all streams connect and includes the receiver's final confirmation.

The tests fail on corrupted data, incorrect isolation, missing wakeups or leaked pages. They impose no machine-specific rate threshold. The [deterministic pacing regression](../internal/netstack/pacing_test.go) additionally requires zero drops and retransmissions on its simulated 100 Mbit/s path with four streams each way and a 40 ms round trip.
