# Filesystem throughput

See [sequential rewrites on Capybara and Linux](parallel-performance.md#sequential-rewrites) for changed data, application sync intervals, and the optional write buffer on private native volumes.

These measurements use Capybara’s [file benchmark](../internal/media/speed.go) on a Mac with an Apple M4, macOS 27.3 and Go 1.27.5. Rates are decimal MB/s. They measure one request at a time, including the metadata work and synchronous flushes for that request. A flush on a memory device completes immediately. The host was shared with other builds, so absolute rates varied. Each comparison uses its own matched runs. The group benchmark explicitly measures multiple outstanding requests.

## Host RAM

Each pass grows a fresh 4 MiB file in 64 KiB writes, reads it back, overwrites 256 distinct 4 KiB pages in a shuffled order and reads those pages in a second order. The harness verifies the whole file and reads it again after a fresh mount. The [measurement instructions](external-disks.md#measure-throughput) describe the timing boundaries.

The table gives medians over 50 passes per filesystem. Ten pairs of five-pass runs alternated which build ran first. Within a run, the starting filesystem rotated after each pass. The last two columns show the portable build on the same machine.

| Filesystem | Seq. read | Seq. write | Random read | Random write | Portable seq. write | Portable random write |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| exFAT | 7,184 | 3,751 | 1,739 | 1,022 | 3,800 | 1,045 |
| NTFS | 6,647 | 3,202 | 1,203 | 601 | 3,209 | 595 |
| ext4 | 7,112 | 2,847 | 1,571 | 888 | 2,426 | 747 |
| APFS | 7,847 | 1,758 | 1,660 | 137 | 1,513 | 117 |
| WFS2 | 9,331 | 4,416 | 3,883 | 661 | 1,157 | 365 |

WFS2 saw the largest SIMD write speedup. WFS2 and ext4 use CRCs. APFS uses a Fletcher checksum, and each individual write still publishes a copy-on-write checkpoint. The exFAT and NTFS results changed little on these small files. Their vectorized bitmap scans matter more when searching long allocated runs or reporting free space on a large disk.

To repeat the comparison with Go 1.27, run each command several times, alternating the order.

```sh
make SIMD=on bench-media-ram MEDIA_RUNS=5
make SIMD=off bench-media-ram MEDIA_RUNS=5
```

## WFS2 write cost

The old positioned-write path rebuilt the whole file. For a 4 MiB file, 256 separate 4 KiB overwrites could copy 1 GiB of file data. The [replacement path](../internal/fs/replace.go) keeps unaffected blocks and updates the checksum using only changed bytes. The [I/O budget test](../internal/fs/replace_test.go) measured 1,048,576 bytes read, 1,760,768 bytes written including metadata, and 512 flushes for those 256 writes. The file format and the two durability barriers remain the same.

In a separate nine-pair comparison with the original WFS2 implementation, the median sequential write rate rose from 269 to 4,575 MB/s. Random writes rose from 0.264 to 1,158 MB/s. CPU scheduling and cache state affect the absolute rates, especially for operations this short. Compare numbers within the same series.

```sh
go test -count=1 -v -run '^TestPositionedTraffic$' ./internal/fs
```

## APFS write cost

A separate comparison used 60 passes per build, alternating the order every five passes. Both builds used SIMD. The earlier writer already shared unchanged leaves. The current writer packs extent records directly into their destination, reuses a checked allocation map while all its source pages are unchanged, and submits full pages in two ordered phases. Median 64 KiB sequential writes rose from 1,652 to 2,055 MB/s. Median 4 KiB random writes rose from 116 to 162 MB/s.

The [group benchmark](../internal/media/apfs_group_test.go) repeatedly overwrites the same 256 shuffled pages of an existing 4 MiB file. Each sample remounts the device and verifies the complete file. Six pairs alternated the run order with a 450 ms benchmark target and a single Go execution thread. Both cases had zero heap allocations per measured operation.

| Pages per checkpoint | Random write MB/s | Device writes per page | Flushes per page |
| ---: | ---: | ---: | ---: |
| 1 | 151 | 6.99 | 2.00 |
| 8 | 665 | 1.80 | 0.25 |

Every checkpoint still waits for two flushes. The [SFTP service](../internal/sshd/checkpoint.go) can share a checkpoint across concurrent writes on the same handle. The number of requests available together depends on the client and scheduling. The table measures the driver in RAM and excludes the network and SSH. The tests also interrupt an eight-page update at each sector and flush, checking that a fresh mount returns the whole old group or the whole new group.

```sh
GOEXPERIMENT=simd go test -run '^$' -bench '^BenchmarkAPFSWriteGroup$/^(1|8)$' -cpu=1 -benchtime=450ms -count=6 ./internal/media
```

## Emulated machines

These are medians across five boots per board with QEMU 11.2.0 and software CPU emulation. The RAM test runs in the booted kernel. The USB test on the same boot adds the xHCI controller, USB mass storage, image file and host I/O. The shell reports MiB/s, converted here to decimal MB/s. Physical USB drives and controllers can behave differently.

| Board | Device | Filesystem | 64 KiB read | 64 KiB write | 4 KiB random read | 4 KiB random write |
| --- | --- | --- | ---: | ---: | ---: | ---: |
| PC | RAM | exFAT | 308.45 | 49.10 | 78.25 | 39.96 |
| PC | USB | exFAT | 218.80 | 17.09 | 21.25 | 2.70 |
| PC | RAM | NTFS | 336.23 | 126.66 | 77.10 | 23.07 |
| PC | USB | NTFS | 251.35 | 18.60 | 30.24 | 1.81 |
| PC | RAM | ext4 | 645.73 | 238.78 | 105.49 | 56.65 |
| PC | USB | ext4 | 261.60 | 43.80 | 36.10 | 4.12 |
| PC | RAM | APFS | 761.25 | 136.83 | 104.79 | 9.29 |
| PC | USB | APFS | 327.18 | 24.37 | 34.95 | 2.32 |
| PC | RAM | WFS2 | 813.58 | 237.31 | 343.85 | 17.95 |
| Pi 4 | RAM | exFAT | 500.82 | 41.71 | 77.71 | 46.87 |
| Pi 4 | USB | exFAT | 191.66 | 17.00 | 23.75 | 3.54 |
| Pi 4 | RAM | NTFS | 356.93 | 192.88 | 70.40 | 29.35 |
| Pi 4 | USB | NTFS | 284.32 | 25.72 | 22.40 | 1.65 |
| Pi 4 | RAM | ext4 | 543.87 | 205.39 | 92.36 | 52.89 |
| Pi 4 | USB | ext4 | 238.03 | 33.04 | 14.48 | 2.79 |
| Pi 4 | RAM | APFS | 570.35 | 113.33 | 73.57 | 5.93 |
| Pi 4 | USB | APFS | 250.35 | 22.16 | 27.78 | 2.08 |
| Pi 4 | RAM | WFS2 | 1,267.92 | 306.74 | 407.21 | 31.46 |

For the 256 random overwrites on PC USB, the kernel measured the following block calls. The device percentage includes the time spent flushing. Both percentages use the entire random-write phase as their denominator.

| Filesystem | Reads | Writes | Flushes | Device time | Flush time |
| --- | ---: | ---: | ---: | ---: | ---: |
| exFAT | 5 | 1,024 | 1,024 | 92% | 47% |
| NTFS | 8 | 1,792 | 1,280 | 89% | 42% |
| ext4 | 8 | 1,025 | 1,024 | 90% | 50% |
| APFS | 17 | 1,789 | 512 | 74% | 27% |

The external filesystems keep their ordering barriers when tested on USB. The benchmark never disables flushes. WFS2 uses its own private RAM device, so there is no WFS2 result on the mixed-format USB image.

```sh
make PLATFORM=pc bench-media-pc MEDIA_RUNS=5
make bench-media-pi4 MEDIA_RUNS=5
```
