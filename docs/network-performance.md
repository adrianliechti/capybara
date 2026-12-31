# Network performance

See [the ARM64 comparison](parallel-performance.md#networking) for paired Capybara and Linux runs with the same binaries and virtual links.

[netbench](../test/netbench) moves a known pattern between two TCP endpoints. Each run has five transfers. The listener sends and receives on one stream, then sends and receives on multiple streams (four by default). The last transfer runs one stream in each direction simultaneously. Both ends report directions relative to the listener.

Each transfer carries `NET_MIB` MiB **in total**, divided evenly among its streams. The rate is verified payload in decimal Mbit/s, summed over the streams. Timing at the listener starts with its ready signal after all connections have opened. It includes the pattern check on every 64 KiB block and the final acknowledgment from each receiver. Each block identifies its stream and position. Linux and Capybara also report retransmissions from the local sockets' TCP_INFO. Check the sending end for a retransmission count.

## Repeating the tests

Choose a path according to what you want to measure. For a physical ConnectX-6 Lx, see [the optional driver and offline tests](connectx.md).

| Command | Path |
| --- | --- |
| `go test -cpu=1 -run '^$' -bench '^BenchmarkTCPStream$' -count=3 ./internal/netstack` | Both TCP endpoints and the switch in one host process, including checksums and byte comparison. Reports MB/s. |
| `make bench-net` | Host loopback through QEMU user networking to one ARM64 guest with VirtIO MMIO |
| `make bench-net-pair` | Two ARM64 guests with VirtIO MMIO connected over a private Unix socket |
| `make bench-net-pair NET_RATE=100 NET_MIB=16 NET_RUNS=3` | The same pair on a simulated 100 Mbit/s link with finite queues |
| `make bench-net-pair NET_RATE=1000 NET_MIB=64 NET_RUNS=3` | Compare single and parallel streams on a simulated gigabit link |
| `make bench-net-pair NET_RATE=1000 NET_DELAY_US=5000 NET_QUEUE=64 NET_MIB=16 NET_RUNS=3` | Add 10 ms round trip with a short queue |
| `make ARCH=arm64 PLATFORM=pc bench-net-pair` | Two UEFI ARM64 servers with VirtIO PCI |
| `make ARCH=arm64 PLATFORM=pc NIC=e1000e bench-net-pair NET_PINGS=200` | ARM64 UEFI using the Intel 82574L. Other models include `igb` and `rtl8139`. |
| `make ARCH=arm64 PLATFORM=pc NIC=igb bench-net-pair NET_MIB=127 NET_STREAMS=16 NET_PINGS=350` | Repeated ring wraps and a final partial batch. Repeat with `e1000e`, `rtl8139` and `virtio-net-pci`. |
| `make ARCH=amd64 PLATFORM=pc NIC=igb bench-net` | A UEFI PC with an Intel 82576. Other choices include `e1000e`, `rtl8139` and `virtio-net-pci`. |
| `make ARCH=amd64 PLATFORM=pc NIC=rtl8139 bench-net-pair NET_STREAMS=16` | Two PCs using the same emulated controller and independent Capybara stacks |
| `make bench-net-pi4` | Emulated Pi 4 with the GENET driver |
| `make bench-net-pi5 PI5_QEMU=/path/to/qemu-system-aarch64` | Emulated Pi 5 with Cadence GEM. Requires a [Pi 5 machine model](raspberry-pi.md). |

The QEMU runs use disposable disks and the native Linux ABI. The single-guest test binds an ephemeral port on host loopback. The pair uses distinct fixed addresses on an isolated Ethernet link. Both paths exclude startup, disk I/O and SSH from the transfer. The host path ends TCP in QEMU's user networking. The pair lets the two Capybara TCP stacks talk directly. Neither path predicts a physical line rate.

The default is one boot per machine and 64 MiB per transfer. For example, `make bench-net-pair NET_MIB=128 NET_STREAMS=8 NET_RUNS=3` performs three runs with a fresh pair each time. Use 1 to 1024 MiB and 2, 4, 8 or 16 parallel streams. Compare medians on the same host with similar load. A bad byte, timeout or failed guest fails the test. There is no host-dependent minimum speed. With Go 1.27, prefix the in-memory benchmark with `GOEXPERIMENT=simd` to use the kernel's default checksum implementation.

Set `NET_PINGS=350` to add verified eight-byte request/reply measurements. The [listener](../test/netbench/latency.go) measures a steady exchange, an exchange after an untimed 64 KiB round trip, and an exchange after a 2 ms pause. Each phase discards a warm-up and reports p50, p95, p99 and maximum round-trip time in microseconds. Set `NET_PINGS=0` for throughput alone. These probes use an established TCP connection.

The [PCI tests](../test/pc_test.go) exercise DHCP, ping, a 1 MiB transfer and reboot with each emulated adapter. ARM64 also boots with an Intel controller ahead of VirtIO to check the preference. USB and Raspberry Pi Ethernet drivers have separate tests. Emulation does not establish throughput, DMA coherence or interrupt behavior on a particular physical board.

Only the pair supports `NET_RATE`. Zero connects the two QEMU processes directly. At 1 to 1000 Mbit/s a [relay](../test/netbench_link_test.go) schedules Ethernet frames separately in each direction. It includes minimum frame padding, CRC, preamble and interframe gap, then adds `NET_DELAY_US` microseconds each way (0 to 50,000, default 350). Each queue holds the wire time of `NET_QUEUE` full frames (1 to 4,096, default 64). The relay reports how many frames it discarded on overflow across all five transfers. Host scheduling can add delay. Allow for the five-minute timeout per machine and 30 minutes for all runs. Use smaller samples on slow links, for instance `NET_MIB=4` at 1 Mbit/s.

On the delayed gigabit path, repeat with `NET_QUEUE=4096` to separate queue overflow from limits on outstanding bytes. A gigabit link with a round trip of 10 ms needs about 1.25 MB in flight. Check the relay drops and each sender's retransmissions alongside the rates. For a longer run, change `NET_MIB` to 64. The [measurements](kernel-scaling.md) include both queue sizes and a Linux control.

For VirtIO, run `go test -count=25 -run '^(TestVirtIO|TestTCPBatch)' ./internal/netstack`. The [tests](../internal/netstack/virtio_test.go) check wrapped transmit and receive rings, maximum IPv4 packet size, malformed partial checksums, software fallback, memory limits and duplex traffic with receive gaps. In the shell, `net` prints `VirtIO TCPv4 groups` when the device negotiated segmentation. Check that RX and TX both advance on a two-way transfer. A QEMU stream socket and a TAP with a VirtIO header can offer different features. Report them separately. The packet size on Ethernet stays within the MTU.

`go test -run '^TestTCP(Window|SACK)' ./internal/netstack` exercises [window growth](../internal/netstack/window_test.go), retransmission, receive gaps, storage limits, cleanup and duplex traffic. The [selective acknowledgment tests](../internal/netstack/sack_test.go) cover negotiation, malformed options, out-of-order ranges and recovery. The [pacing test](../internal/netstack/pacing_test.go) runs four streams each way over a simulated 100 Mbit/s link with a 40 ms round trip. It checks every byte and rejects queue drops and retransmissions. Its clock advances in fixed steps so host scheduling does not change the result. `go test -tags=integration -run '^TestLink' ./test` checks the relay's serialization time, delay and queue accounting without starting a VM.

The [pacing test](../internal/netstack/pacing_test.go) models a 1 Gbit/s link with 5 ms delay each way and batched acknowledgments. It checks four and sixteen streams and a duplex exchange. The slower profile uses eight streams in both directions at 100 Mbit/s. Run `go test -count=25 -run '^TestTCPWindowPacing$' ./internal/netstack` without starting QEMU.

The [loss test](../internal/netstack/throughput_test.go) first warms up four connections, then discards the next four consecutive data segments from each one. All 128 KiB must arrive in order, with 16 retransmissions and no timer ticks. The [scripted peer](../internal/netstack/recovery_test.go) also checks the retransmission timer on a slow link, timeout recovery, wrapping sequence numbers, a shrinking receive window, and reopening after a rejected one-byte probe. The shared buffer test moves a send queue containing a gap across the end of the ring. It closes the sender before the last acknowledgment and checks that both streams arrive intact. In the regular [UEFI test](../test/pc_test.go), each supported NIC pings the gateway, downloads 1 MiB from a local HTTP server and reboots. The test compares the stored file byte for byte. This transfer wraps even a 512-entry receive ring.

```sh
go test -count=1 -v -run '^TestTCP(BulkBuffer|ParallelLoss|BurstRecovery|RecoveryWindow|RepeatedLoss|RoundTripTimeout|ReopenAfterProbe|Persist.*|LocalWindow|SharingWindow)$' ./internal/netstack
go test -tags=integration -run '^TestLink(Queue|Frames)$' ./test
```

For a longer duplex test, run the following on an idle host. Each command also exercises both one-way paths. The duplex stage can expose both guest drivers waiting for transmit slots at the same time.

```sh
make bench-net-pair NET_MIB=128 NET_RUNS=3
make ARCH=arm64 PLATFORM=pc bench-net-pair NET_MIB=128 NET_RUNS=3
make ARCH=amd64 PLATFORM=pc NIC=virtio-net-pci bench-net-pair NET_MIB=32 NET_RUNS=3
```

## Reference measurements

The table shows median verified payload in Mbit/s over three fresh boots per configuration. The baseline was `341fccf` with just the benchmark added. The second build included the TCP and driver changes. The two builds alternated on the same Apple M4 Max for the host, PCI and gigabit tests. The slower links used separate batches. The host ran Go 1.27.5, QEMU 11.2.0 and a Pi 5 build of QEMU 11.1.1. ARM64 virtual machines used HVF. AMD64 PCs and the emulated boards used TCG.

| Path | MiB | Direction and streams | Baseline | Updated |
| --- | ---: | --- | ---: | ---: |
| ARM64 MMIO pair, 10 Mbit/s | 4 | Send ×4 | 2.45 | 9.44 |
| ARM64 MMIO pair, 100 Mbit/s | 16 | Send ×1 | 94.3 | 94.1 |
| ARM64 MMIO pair, 100 Mbit/s | 16 | Send ×4 | 35.9 | 94.4 |
| ARM64 MMIO pair, 100 Mbit/s | 16 | Receive ×4 | 34.4 | 94.4 |
| ARM64 MMIO pair, 1,000 Mbit/s | 64 | Send ×1 | 279.3 | 689.8 |
| ARM64 MMIO pair, 1,000 Mbit/s | 64 | Send ×4 | 866.3 | 880.5 |
| ARM64 MMIO pair, 1,000 Mbit/s | 64 | Receive ×4 | 890.7 | 867.4 |
| ARM64 PCI pair | 128 | Send ×1 | 204.5 | 2,309.1 |
| ARM64 PCI pair | 128 | Receive ×1 | 204.4 | 2,159.7 |
| Intel 82576, host path | 16 | Receive ×1 | 17.9 | 794.8 |
| Intel 82576, host path | 16 | Receive ×4 | 15.3 | 745.5 |
| RTL8139C+, host path | 16 | Receive ×1 | 8.2 | 710.9 |
| RTL8139C+, host path | 16 | Receive ×4 | 30.3 | 847.4 |
| Pi 5 GEM, host path | 64 | Send ×4 | 641.4 | 649.1 |
| Pi 5 GEM, host path | 64 | Receive ×4 | 411.1 | 1,077.3 |

The four-stream transfers recovered much faster on the 100 Mbit/s link. The median number of frames the relay discarded across all five transfers rose from 44 to 64. On the gigabit link neither build overflowed the relay. The gain there was largest on a single stream. Four-stream results varied in both directions.

To stress the shared VirtIO ring, run these two commands. Each transfers 5 GiB. In one run per path, the two 16-stream stages accounted for 5,240 retransmissions on MMIO and 4,600 on PCI before the driver limited the combined TCP window on a 128-entry queue. The repeat recorded zero retransmissions at either endpoint across all ten transfers.

```sh
make bench-net-pair NET_MIB=1024 NET_STREAMS=16
make ARCH=arm64 PLATFORM=pc bench-net-pair NET_MIB=1024 NET_STREAMS=16
```

These rates vary with CPU load and the QEMU backend. An emulated controller can transfer faster than a real port. To compare NICs, use the same host, transfer size and stream count. On the shared address, `net` reports both stack counters and any controller misses. The stack's `dropped` count also includes rejected or out-of-order frames and cannot give a wire loss percentage.

## Measuring a physical link

Use an idle machine and a peer whose negotiated link speed and route are known. On a Pi 4 or 5, `net` shows the speed and duplex mode set by the driver. On a Linux peer, check `ip route get 192.0.2.10` and `ethtool INTERFACE`. The example assumes an ARM64 board at 192.0.2.10, a peer at 192.0.2.20 and an unused guest name, image name and TCP port. Substitute your addresses and check `system guests --json` and `volume` before importing anything. The program only accepts the selected peer address.

```sh
board=root@192.0.2.10
peer=192.0.2.20
mkdir -p build
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o build/netbench.elf ./test/netbench
ssh "$board" "image import netprobe $(wc -c < build/netbench.elf | tr -d ' ')" < build/netbench.elf
ssh "$board" "write netprobe.vm guest=native image=netprobe cpus=2 memory=128 forward=8182:8182 arg=listen arg=0.0.0.0:8182 arg=$peer arg=64"
ssh "$board" 'start netprobe'
ssh "$board" 'log netprobe'
```

Once the log shows the listener, run `go run ./test/netbench connect 192.0.2.10:8182 64` from the peer. A Linux peer can append an interface name to bind only these test sockets to that interface. Use the IP address of that interface as `peer` above. On an ARM64 Linux peer the same executable also works directly. For eight streams, include `env=NET_STREAMS=8` in the guest definition and set `NET_STREAMS=8` on the peer. A new run needs another `start netprobe`.

Check `log netprobe` for all five results and `all transfers verified`. After the program exits, remove the temporary definition with `rm /netprobe.vm` in an SFTP session on the board, then run `volume rm netprobe` in the Capybara shell. This procedure runs against the board's installed kernel. A new kernel built on the host only affects the QEMU runs.

## Isolating the stack on an ARM64 board

To exercise the checkout's TCP implementation on the board's CPU without installing a new kernel, package the Go tests as a native guest. As above, choose unused names and remove the guest definition and image when done.

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 GOEXPERIMENT=simd go test -c -trimpath -ldflags="-s -w" -o build/tcpcheck.elf ./internal/netstack
ssh "$board" "image import tcpcheck $(wc -c < build/tcpcheck.elf | tr -d ' ')" < build/tcpcheck.elf
ssh "$board" "write tcpcheck.vm guest=native image=tcpcheck cpus=1 memory=256 arg=-test.run=TestTCP arg=-test.cpu=1 arg=-test.bench=BenchmarkTCPStream arg=-test.count=5 arg=-test.benchmem"
ssh "$board" 'start tcpcheck'
ssh "$board" 'log tcpcheck'
```

Read the log again after the tests finish and check for `PASS`. This benchmark runs both endpoints in one process, so its MB/s figure excludes the physical Ethernet driver and the network path.
