# Kernel scaling

Use disposable VMs and identical binaries to compare native Capybara with Linux. Compare medians across fresh boots at the same CPU count. For the earlier Capybara baseline, use `debdea8` with the benchmark programs and harness from this revision.

| Question | Repeatable check |
| --- | --- |
| Can independent threads enter the kernel concurrently? | `make CPUS=4 bench-scale SCALE_RUNS=5` and `make CPUS=4 bench-pipe PIPE_RUNS=5` |
| How much does the parent's working set cost at launch? | Compare the 0, 16, 64 and 128 MiB cases in `bench-scale`. Lower milliseconds per child are better. |
| Do the higher limits and copy-on-write mappings survive exhaustion and reuse? | `make CPUS=4 MMU=shadow test-scale SCALE_RUNS=3` |
| Does a longer path make TCP run out of space? | `make bench-net-pair NET_RATE=1000 NET_DELAY_US=5000 NET_QUEUE=64 NET_MIB=16 NET_RUNS=3` and repeat with `NET_QUEUE=4096` |
| Does the receiver recover from a burst loss? | `go test -run '^TestTCP(SACK|Window|BurstRecovery)' ./internal/netstack` |

The [native benchmarks](native.md#process-and-system-call-benchmarks) include a control that still takes the ordinary kernel lock. The [network tests](network-performance.md) check received data and report drops separately from retransmissions. A short queue with traffic in both directions can still overflow under a burst of acknowledgments. The [kernel notes](kernel.md) describe the remaining serialization points and the limits on additional memory.
