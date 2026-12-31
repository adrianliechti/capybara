# ConnectX-6 Lx Ethernet

The optional [PCI driver](../kernel/mlx5_pci.go) supports a ConnectX-6 Lx Ethernet physical function with PCI ID `15b3:101f`. Capybara leaves it disabled by default. The implementation targets a polling system with coherent DMA, the normal Ethernet MTU of 1500 bytes and a 32 MiB register window. It has run on an AMD64 server with a real adapter assigned to a KVM guest. ARM64 has build coverage.

## Build and test

Run the host tests and check the symbols in successive builds, including switches back out of diagnostic mode. These commands require no device.

```sh
make ARCH=amd64 test-mlx5
make ARCH=arm64 test-mlx5
```

To inspect the physical link without sending or receiving frames, use the info image.

```sh
make ARCH=amd64 PLATFORM=pc PC_MLX5=info all
```

Boot `build/amd64/mlx5-info/efi/EFI/BOOT/BOOTX64.EFI` on AMD64 or `build/mlx5-info/efi/EFI/BOOT/BOOTAA64.EFI` on ARM64. Assign a dedicated physical function. This image still takes ownership of the device and uses DMA to initialize firmware, read its registers and shut it down. It skips other network controllers, opens no Ethernet queues and leaves the IP stack detached. Look for `ConnectX inspection complete, no packet queues`. A reported `25000 Mbit/s` is the negotiated rate. Application throughput requires a separate test with a peer.

For ordinary Ethernet, build the UEFI application with `PC_MLX5=on`.

```sh
make ARCH=amd64 PLATFORM=pc PC_MLX5=on all
```

The AMD64 output is `build/amd64/mlx5/efi/EFI/BOOT/BOOTX64.EFI`. ARM64 uses `build/mlx5/efi/EFI/BOOT/BOOTAA64.EFI`. The driver attaches the host stack, requests an address and accepts the host and configured guest addresses. Use `net` to see firmware, link state, operational speed when available and frame counters. Capybara still selects a single Ethernet controller. A VirtIO controller can take precedence.

**Use a physically disconnected, dedicated function for the diagnostic image.** Keep the cable out for the whole run. The check sends traffic, changes the receive filters of the assigned function and needs exclusive access. Never give it the port carrying the management connection. With PCI passthrough, use an isolated IOMMU group, a function with its own reset and a disposable guest. Assign only the test function. Keep host disks out of the guest.

```sh
make ARCH=amd64 PLATFORM=pc PC_MLX5=check CPUS=4 MEMORY=4096 all
```

Boot the application from `build/amd64/mlx5-check/efi`. Provide four virtual CPUs for all tests. The driver refuses loopback if either the physical uplink or virtual port is up, if either state is unknown or if firmware blocks loopback. It repeats the checks before sending each test group. The diagnostic separates the transmit and receive transport domains for local delivery, and runs [the diagnostic](../kernel/mlx5_check.go) instead of connecting the adapter to the shell. Look for `ConnectX loopback passed` after shutdown of the device. Reaching a prompt alone does not establish success. Power down and return the device to its owner. Keep diagnostic images separate from ordinary boot media.

## What the implementation does

The [command queue](../internal/mlx5/command.go) uses command interface revision 5 with ISSI 1. The driver checks the layout, completion owner, token, delivery status and firmware result. It tracks individual 4 KiB [firmware pages](../internal/mlx5/pages.go) and restricts each queue's memory key to packet buffers. A timed-out command leaves memory pinned. Normal shutdown removes routing rules, queues and other firmware objects in reverse dependency order, reclaims pages and disables PCI bus mastering before releasing memory.

Each [queue](../internal/mlx5/packet.go) has 256 receive and transmit slots. Sending copies the inline part of a frame and its remaining data into separate device-visible areas. A single completion covers the frames up to the last descriptor of a batch. The driver checks the expected final index and completion phase before reusing those slots. Receive buffers are reposted in bounded batches. At idle it publishes the remaining returns. Descriptor access uses acquire and release ordering on coherent memory, with full barriers around the MMIO doorbell.

An eligible TCP send gathers a header and up to two parts of a circular transmit buffer. It can ask the adapter for both IPv4 and TCP checksums on resolved unicast traffic with a single host. Unresolved neighbors, other hosts on the switch and failed submissions take the ordinary software path. The receive path still validates the IPv4 header. It can trust a TCP checksum only for a plain, matching frame with a valid hardware indication. Frames exchanged between guests retain software checking.

Ordinary operation uses one queue pair and polling. Four independent pairs are available in the disconnected test. The driver has no RDMA, virtual functions, jumbo frames, segmentation offload or interrupt-driven receive path. Inspection on a connected AMD64 system reported a 25 Gbit/s uplink. External switching, sustained traffic on a connected cable and physical ARM64 hardware remain unverified.

## How to read the diagnostic

The [ring test](../internal/mlx5/check.go) compares the contents of 66,048 frames per burst setting. It crosses both the completion phase and 16-bit producer wraps. A full-size frame test checks both ends of each DMA transfer. A checksum test validates hardware insertion in software, then flips a payload bit and requires the adapter to withhold a good receive status.

The TCP test creates independent IPv4 stacks with their own MAC addresses. Even ARP and the last acknowledgments go through the adapter. It checks every byte, including block sequence numbers. Each one-way stream sends 4 GiB plus 16 MiB, crossing a TCP sequence wrap. A duplex pair sends 512 MiB each way. Counters check that each source's transmitted frames arrived at the intended receiver.

Throughput counts verified application bytes in decimal Gbit/s. Duplex totals include both directions. The one-way measurement includes setup, delivery and verification. These are internal adapter rates. They can exceed the external port rate because the cable and physical transceiver are outside the path. To measure a connected port, boot the ordinary image and use [netbench](network-performance.md) with a separate host.

## Hardware references

The packet path and firmware lifecycle were written for Capybara's memory allocator, polling model and network stack. The Linux source tree at `ec4bfec84a86f7dc056c3d44d7bf27e394e2c2d7` supplied hardware field names, offsets, bit assignments and ordering conventions. These are the [firmware layouts](https://github.com/torvalds/linux/blob/ec4bfec84a86f7dc056c3d44d7bf27e394e2c2d7/include/linux/mlx5/mlx5_ifc.h), [completion format](https://github.com/torvalds/linux/blob/ec4bfec84a86f7dc056c3d44d7bf27e394e2c2d7/include/linux/mlx5/device.h) and [transmit fields](https://github.com/torvalds/linux/blob/ec4bfec84a86f7dc056c3d44d7bf27e394e2c2d7/include/linux/mlx5/qp.h). See also the [NVIDIA firmware documentation](https://docs.nvidia.com/nvidia-connectx-6-lx-adapter-cards-firmware-release-notes-v26-35-3502-lts.pdf#page=17).

The [PTYS register](https://network.nvidia.com/sites/default/files/doc-2020/ethernet-adapters-programming-manual.pdf#page=163) identifies Ethernet port capabilities and operational state. The [link query](../internal/mlx5/port.go) uses the [operational data rate in 100 Mbit/s units](https://lkml.iu.edu/2506.1/03073.html). A zero field leaves the speed unknown, even when the adapter advertises faster protocols.
