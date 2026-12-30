# External disks

Capybara automatically mounts eligible exFAT, NTFS, ext4 and APFS USB volumes read-write. It checks each volume independently. A volume outside the [supported layouts](#what-can-be-changed) stays read-only if the driver can read it safely. The drivers are implemented in [Go](../internal/media) inside the kernel. No guest, filesystem package or conversion to WFS2 is required.

**Keep a backup before trying writes.** The drivers have been exercised with disk images and emulated USB controllers. Physical drives, enclosures and their power-loss behavior still need testing. Mounting only reads the medium.

## Find and use a disk

Plug in the disk. In [Zsh](host-shell.md), locally or over SSH, use `system disk` to find its mount path. Replace `SHARE` with the name shown for your filesystem.

```sh
system disk
ls -la /mnt
df -hT
cd /mnt/SHARE
ls -la
```

You can use ordinary commands such as `cat`, `find`, `cp`, `mv` and `mkdir` here. Quote paths containing spaces. On writable media, `>` replaces a file's contents and `>>` appends to it. For a read-only disk, copy files to a writable mount to edit them.

In the Go console (`ssh -t root@HOST console`), use `disk` and the built-in file commands. The following example creates a small file on a writable disk.

```text
disk
ls /mnt
ls /mnt/by-uuid
cd /mnt/SHARE
ls
mkdir inbox
write "inbox/hello world.txt" hello
append "inbox/hello world.txt"  again
cat "inbox/hello world.txt"
mv "inbox/hello world.txt" inbox/message.txt
df
cd /
```

The extra space after the second quote in the `append` command becomes part of the text. The Go console's `cat` shows the first 64 KiB. Zsh's `cat` streams the full file. To transfer files to another computer, use [SFTP](machines.md#work-with-files) as the administrator.

For a [network mount](nfs.md), run `system nfs on` and `system nfs add photos /mnt/PHOTOS 192.168.1.20` in Zsh. This shares the mounted filesystem at `HOST:/photos` with one IPv4 client. Read-only disks stay read-only. Remove and re-add a named export after remounting its disk.

```text
cd /mnt/SHARE/inbox
get message.txt
put local.bin upload.part
rename upload.part upload.bin
```

A file upload can span many writes. Wait for success before renaming it on the same filesystem. Across filesystems, Zsh's `mv` can copy and remove the source. SFTP and the Go console require a same-filesystem rename. Close transfers before unplugging. Run `disk unmount usb` in the Go console or `ssh root@HOST 'disk unmount usb'` from your computer to release **all** external filesystems on that device. Use the slot printed for your device. A handle opened before an unmount or unplug cannot write to a new mount, even if it has the same name and UUID.

| Command | Effect |
| --- | --- |
| `disk` | Show devices, port paths, mount points, IDs and read-only state |
| `disk --json` | Include a `filesystems` list for a drive with mounted external filesystems. `first_sector` counts 512-byte sectors |
| `disk unmount usb` | Release the filesystems on the first USB disk |
| `disk mount usb ro` | Mount all readable external filesystems on the disk read-only |
| `disk mount usb` | Request write access for each eligible filesystem, just as on discovery |
| `disk test ram / 4` | Test a fresh 4 MiB file on a temporary WFS2 disk in RAM |
| `disk test ram /mnt/SHARE 4` | Run the 4 MiB test in memory, leaving the source unchanged |
| `disk test /mnt/SHARE 4` | Write, read, verify and remove a 4 MiB test file on the disk |

To switch to read-only mode, run `disk unmount usb`, `disk mount usb ro` and `disk` in that order. This setting lasts for the current mount. Reconnecting a USB disk requests write access again. A write request cannot override write protection, a dirty filesystem or an unsupported layout.

`usb` through `usb4` are temporary slots. Use the device path shown by `disk` to select a USB port. A secondary SATA disk can be scanned explicitly with `disk mount sata`. The main disk, WFS2 volumes and disks in use by guests have separate lifetimes.

## Paths and limits

- A usable label supplies the mount name. Otherwise look for `disk-` followed by part of the filesystem ID or a device and volume number. A usable label has 1–32 ASCII letters, digits, dots, underscores or dashes, subject to the [WFS2 label rules](machines.md#choose-a-stable-disk-path).
- `/mnt/by-uuid/ID` accepts the exFAT or NTFS serial number or an ext4 or APFS UUID. Use the spelling printed by `disk`. Ambiguous names and IDs are unavailable. `disk --json` reports `mount_conflict` and `duplicate_uuid` independently.
- Zsh and SFTP read large external directories in batches. Finish listing a directory before renaming or removing entries in it. Changes between batches can cause a client to skip a name or see it twice.
- The driver recognizes unpartitioned filesystems, primary and logical MBR partitions and GPT. The GPT header and table checksums, backup table, partition bounds and overlaps are checked. A GPT read-only partition stays read-only. Up to eight filesystems can be mounted per device, including separate volumes in an APFS container.
- USB mass storage uses Bulk-Only Transport with 512, 1024, 2048 or 4096-byte logical sectors. UAS-only devices are unsupported. A 4 KiB drive uses read-modify-write for smaller changes.
- File components may use up to 255 UTF-8 bytes, subject to the on-disk format, command length and path limits. The drivers reject control characters, invalid encoding, traversal through links and unrepresentable names. Windows media also restrict new names such as `CON`. Use the exact spelling of non-ASCII APFS names.
- WFS2 remains the host for guest volumes, bind mounts and saved configurations. To pass a disk through to a guest instead, unmount all its external filesystems first. End the guest before mounting again. Whole-disk passthrough presents 512-byte sectors.
- **Never use `disk format` to mount an existing filesystem.** The erase option destroys data. Capybara blocks formatting while any external filesystem on the device is mounted.

## What can be changed

The common operations include directory listing, create, offset read and write, append, truncate, rename, replace, remove and modification time. POSIX mode changes are available on supported ext4 and APFS files. A read-write volume may still have individual protected or unsupported files.

| Format | Write support and safeguards |
| --- | --- |
| exFAT | Contiguous and FAT-chained files, allocation bitmap, directory growth and long UTF-16 names. Checks both boot regions, entry sets, name hashes, the uppercase table and allocation chains. Dual-FAT layouts and dirty volumes stay read-only. |
| NTFS | Clean NTFS 3.1 volumes with supported MFT records, resident and nonresident data and directory indexes. Checks update sequences, the MFT mirror, allocation runs and the log restart pages. A hibernation file prevents writable mounting. Files with extended attributes such as those created by Linux NTFS3 can be read-only on an otherwise writable volume. Compressed or encrypted streams, reparse points and complex attribute layouts are outside the writer. |
| ext4 | Extent-based files with 1, 2 or 4 KiB blocks, including sparse files, unwritten extents, 64-bit descriptors, metadata checksums and supported hash-indexed directories. Checks journal and orphan state, inode and allocation metadata and protected block ranges. No journal replay, bigalloc or external journal support. |
| APFS | Writing requires a clean, unencrypted single-volume container, 4 KiB blocks, supported space-manager and tree layouts, ordinary files and directories and ASCII names. Both case modes are supported. The writer preserves the observed 11-byte inline `com.apple.provenance` attribute. Other extended attributes, resource forks, snapshots, clones, hard links, symlinks, volume groups and Fusion remain outside the writer. |

The fixed working space per mount bounds directory indexes, extent fragmentation and the size of one edit. The APFS writer holds up to 4,096 catalog records in 232 KiB and 2,048 data ranges, with further limits on tree depth, object maps and pending frees. Use small transfers for large files. A request that exceeds a bound can fail even with free space. Unsupported layouts may remain read-only or fail to mount.

For exFAT, NTFS and ext4 the driver plans each change in memory, marks the filesystem dirty, flushes ordered writes, then clears the marker and flushes again. **An interrupted edit can leave partial data.** After an I/O failure or detected corruption the mount stops accepting writes. Use the filesystem's native checking and repair tools before trying again. A USB bridge that ignores flushes can lose data even after a successful transfer.

On a writable APFS mount, the driver checks the entire catalog and physical reference tree, verifies the space manager and reconstructs the allocation maps. After a successful commit it can reuse that state while the exact same metadata and bitmap pages remain in cache. Evicting or reloading a required page forces a fresh check of the affected structures. An aborted edit cannot supply cached state to the next transaction. A small overwrite can keep unchanged tree leaves. The driver flushes new data, trees and allocation metadata before publishing a new checkpoint, then flushes the checkpoint. Retired blocks stay reserved while an older generation may still need them. Large deletes and low-space shrinks advance the free queues after the new file tree is durable.

SFTP can combine concurrent positioned writes on the same open APFS file. Adjacent requests can share a write of up to 256 KiB. Disjoint aligned 4 KiB overwrites within the existing file can share a checkpoint. The service never holds a completed write for a later close. All callers wait for both flushes, and a device error is reported to the whole group. Overlapping writes and append handles use individual requests.

## Measure throughput

Compare the same file operations in three environments. All three use a single request at a time. See the [measured results](disk-performance.md) for a comparison with and without SIMD and with emulated USB storage.

| Environment | Command | What it measures |
| --- | --- | --- |
| Host RAM | `make bench-media-ram MEDIA_RUNS=5` | The Go drivers on the development machine, using memory-backed images of exFAT, NTFS, ext4, APFS and WFS2 |
| Kernel RAM | `disk test ram / 4` | Test a fresh 4 MiB file on a temporary WFS2 disk in RAM |
| Kernel RAM | `disk test ram /mnt/SHARE 4` | The booted kernel on a private copy of the pages needed from this filesystem |
| Mounted disk | `disk test /mnt/SHARE 4` | The booted kernel and the complete path to the device, including write barriers |

1. Grow a 4 MiB file with 64 sequential writes of 64 KiB, then read it sequentially.
2. Overwrite 256 distinct 4 KiB pages in a deterministic shuffled order, then read the same pages in a different order.
3. Verify every byte, including untouched pages, and remove the file.

Timings include lookup, transfer, metadata work and synchronous writes. They exclude creating the empty file, generating the pattern, comparing returned data, final verification and removal. The external drivers drop their page cache between phases. Device, emulator and host OS caches may still affect the results. Both shell commands use `.capybara-disk-test` at the root. An existing file is left alone. The default size is 4 MiB. With a different size the number of sequential requests scales with the file and the random phases still use 256 pages.

**On the host**, the comparison starts each run on a fresh image, rotates the starting filesystem and reports medians in decimal MB/s (1,000,000 bytes per second). Individual results include MiB/s (1,048,576 bytes per second) and IOPS. A fresh mount checks the live file before deletion. WFS2 uses the same positioned operations and verifies its stored file checksum after remounting. A [positioned write](../internal/fs/replace.go) copies only the affected 4 KiB blocks in the normal case. Memory-backed flushes cost very little, so these rates do not predict USB flash performance.

**In kernel RAM**, specify 1–4 MiB. The `/` target formats a private memory device and never opens the main disk. For an external mount, a dry run reads the original pages into private memory. The timed run starts from those saved originals and cannot access the device. Neither run writes to the original disk. A read-only source works if the private copy qualifies for writes. Either test temporarily takes 18 MiB of kernel memory. The external test tracks up to 2,040 distinct 4 KiB pages. A very fragmented image can exceed that limit.

**On the mounted disk**, specify 1–64 MiB, up to 4 MiB on APFS. Leave room for metadata and copy-on-write updates. After an interruption, check for the named file before retrying. Each phase reports block read, write and flush counts. Device time includes flush time, and both percentages use total phase time as the denominator. The original `disk test` without a mount path measures a temporary WFS2 block volume.

**SIMD** is automatic for the kernel and the Makefile RAM benchmark with Go 1.27. These builds set `GOEXPERIMENT=simd` locally for Go’s experimental [SIMD intrinsics](https://go.dev/doc/go1.27#archsimd). They use the [portable implementation](../internal/checksum/crc.go) on older toolchains or when a required CPU feature is missing. Use `make SIMD=off bench-media-ram MEDIA_RUNS=5` to compare. Ordinary `go test` uses the portable implementation unless you supply the experiment flag.

For longer runs on an existing 4 MiB file, use the following command with Go 1.27. It times repeated overwrites and reads on all five filesystems, then remounts and verifies the contents outside the timed loop. Omit the environment variable to measure the portable code.

```sh
GOEXPERIMENT=simd go test -run '^$' -bench '^BenchmarkMediaIO$' -benchtime=1s -count=3 ./internal/media
```

To measure shared APFS checkpoints separately, use the command below. Each group contains 1, 2, 4, 8, 16 or 32 scattered pages. The benchmark reports payload MB/s and the number of device writes and flushes per page. The other comparison tables use one request at a time.

```sh
GOEXPERIMENT=simd go test -run '^$' -bench '^BenchmarkAPFSWriteGroup$' -cpu=1 -benchtime=1s -count=3 ./internal/media
```

## Deciding when to allow writes

Evaluate each filesystem, layout and device path separately. Use `disk --json` to check `read_only` and `damaged` under `filesystems` for the actual mount. Individual files can have additional restrictions. A successful RAM test leaves the USB write and flush path untested.

| Check | Required result before widening write support |
| --- | --- |
| Discovery and refusal | Mounting issues no writes. Explicit read-only mode, write protection, a dirty volume or an unsupported edit cannot change the medium. A protected file stays intact when another file is edited. |
| Successful edits | After a fresh mount, every acknowledged operation matches the expected names, lengths and bytes. Gaps read as zero. Unrelated files and neighboring partitions stay unchanged. Independent readers agree and checkers require no repairs. |
| Interrupted edits | A write or flush error reaches the caller and stops further writes on that mount. A partial edit must never reopen writable. An interrupted in-place edit may need native repair. APFS must recover a complete checkpoint. |
| Real devices | Repeat on disposable media with the target USB controllers, bridges and sector sizes. Verify the result on the original OS, including Windows for NTFS and exFAT. Record the device, filesystem features, test sequence and any failure. |

For the hardware check, start with a known image and keep its file hashes elsewhere. Create, append, overwrite across a block boundary, shrink, extend, rename over another file and delete. Unmount, power-cycle and verify the surviving tree and free space from the other OS. Repeat near capacity. On a separate scratch copy, interrupt a transfer and check the next mount's mode and previously committed files before any repair. **One silent mismatch, unintended write, or writable partial state blocks rollout for that configuration.**

## Run the checks

| Command | Coverage |
| --- | --- |
| `go test ./internal/fs ./internal/checksum` | CRC reference comparisons, partial overwrites, I/O budgets, torn sectors, full tables and remounts |
| `GOEXPERIMENT=simd go test ./internal/checksum ./internal/fs ./internal/media ./internal/netstack` | Check accelerated operations on Go 1.27, including split and unaligned data |
| `go test ./internal/media ./internal/usb` | [Formatter images](../internal/media/testdata/README.md), model-based edits, partition fences, malformed metadata, power cuts, full disks, reads and writes |
| `make test-media` | Fresh images checked independently with exfatprogs, Sleuth Kit, e2fsprogs and NTFS-3G in an isolated Docker container, including byte comparisons on all three formats |
| `sh test/media/check-linux.sh ../scratch/linux` | [Linux driver round trip](../test/media/check-linux.sh) in QEMU with exFAT, NTFS3 and ext4 |
| `make test-media-apfs` | Apple’s `fsck_apfs -n` on temporary images, including a sparse 64 GiB container, grouped overwrites, a full volume and interrupted replacements. No mounts. |
| `make test-media-apfs-native` | [macOS round trips](#apfs-on-macos) including all offline checks, native mounts, metadata comparisons and unsupported features |
| `make PLATFORM=pc test` | QEMU USB with mixed partitions and 4 KiB logical-sector exFAT and APFS devices |
| `make PLATFORM=pc test-ssh` | Pipelined SFTP uploads, random writes, cold readback, metadata changes, rename, hot unplug and replacement with a cloned disk |
| `make PLATFORM=pc test-nfs` | Linux NFSv4.2 writes to exFAT, NTFS, ext4 and APFS, cold readback, large directories and stale handles |
| [Pi 5 host shell tests](host-shell.md#test) | Zsh and SFTP on mixed USB filesystems, UUID shortcuts, large directory listings and stale handles |
| `make bench-media-ram MEDIA_RUNS=5` | Host RAM comparison with five passes per filesystem |
| `make PLATFORM=pc bench-media-pc` | Compare all five filesystems in kernel RAM and the four external formats on emulated PC USB |
| `make bench-media-pi4` | Repeat the comparison on an emulated Raspberry Pi 4 |
| `make bench-media` | Host RAM followed by the PC comparison |

For a quick check of write safety, run the following against the in-memory fixtures.

```sh
go test -count=1 -v -run '^Test(WritebackLoss|EveryCommitBoundary|ValidDataLength|NTFSExtendedAttributes|UncleanMounts|MediaFullAndReuse|PartitionFences)$' ./internal/media
```

[TestWritebackLoss](../internal/media/writeback_test.go) drops every write since the last successful flush. It interrupts each flush of an append, truncate, cross-directory replacement and unlink. [TestEveryCommitBoundary](../internal/media/failure_test.go) separately interrupts individual sectors and flushes during a file replacement. [TestValidDataLength](../internal/media/valid_data_test.go) leaves nonzero disk bytes beyond the initialized prefix of a file and checks partial writes on both sides of the boundary.

### APFS on macOS

Use `make test-media-apfs-native` on a Mac that can attach disk images. The [script](../test/media/check-apfs.sh) creates its own scratch files, checks them offline and mounts them at a private path. It never takes a device argument. The Mac reads Capybara's output on both case-sensitive and case-insensitive volumes, changes files, ejects the image and hands it back for a second edit. The final Mac mount checks contents, names, permissions and extended attributes. A Mac can add `com.apple.provenance` during ordinary file operations. The writer keeps the record with its inode through writes and renames. It neither creates that attribute nor interprets its payload.

Separate Mac images exercise refusal for an unknown attribute, Finder metadata, a resource fork, a clone, a hard link, a symlink and a non-ASCII name. Each must remain readable and reject edits without writing or flushing.

[Interrupted replacements](../internal/media/apfs_edit_test.go) must recover both original files or the complete replacement. A deliberate tear can cause `fsck_apfs` to report a bad checksum for the unpublished descriptor. Only that test accepts the specific diagnostic, and the checker must still accept the container. Both readers must select the original files, and a retry must pass a clean check. [Reordered-write tests](../internal/media/apfs_provenance_test.go) also exercise partial persistence before each flush after the checkpoint ring wraps.

Before relying on a physical device, run the [hardware checks](#deciding-when-to-allow-writes) on disposable media. For each USB bridge, verify acknowledged data on macOS after a power cycle. Interrupt an unacknowledged replacement, check recovery before any repair, then repeat the edit and verify the next cold mount. Record the macOS version and both the filesystem block size and USB sector size.

### Linux driver round trip

The Linux check needs Docker, `qemu-system-aarch64`, `cpio`, `timeout` and a Linux Git checkout. It [builds an arm64 kernel](../test/media/build-linux.sh) from the checkout's committed `HEAD` in a temporary container. To reuse a kernel with the drivers built in, run `sh test/media/check-linux.sh /path/to/Image /path/to/static-arm64-busybox`. All mounts happen inside QEMU.

For each format the script tests both 512-byte and 4 KiB logical sectors. Linux seeds the scratch image, then Capybara edits it. Independent tools check the edited, random-write and cleaned images before Linux can modify them. Fresh Linux boots verify the changed and untouched files, rename and append again, and check a separate 4 MiB file by SHA-256.

The reference run used Linux `ec4bfec84a86`. The test design draws on its writeback cache and `dm-log-writes` documentation and the partial-write cases in `748ad4ba13cd` and `4d25a9e1d30f`.

### Fuzzing

For longer, randomized recovery tests run these commands individually. Each uses a private memory device.

```sh
go test -run '^$' -fuzz '^FuzzPositionedRecovery$' -fuzztime=1m ./internal/fs
go test -run '^$' -fuzz '^FuzzMountAndList$' -fuzztime=1m ./internal/media
go test -run '^$' -fuzz '^FuzzPlannedEdits$' -fuzztime=1m ./internal/media
```

The implementation uses the [exFAT specification](https://learn.microsoft.com/en-us/windows/win32/fileio/exfat-specification), [Apple File System Reference](https://developer.apple.com/support/downloads/Apple-File-System-Reference.pdf) and Linux documentation for [exFAT](https://www.kernel.org/doc/html/next/filesystems/exfat.html), [NTFS3](https://docs.kernel.org/filesystems/ntfs3.html) and [ext4](https://docs.kernel.org/filesystems/ext4/index.html). The review used Linux revision `a79543c10b20`, including `fs/exfat`, `fs/ntfs3`, `fs/ext4` and `fs/jbd2`. The [Linux APFS driver](https://github.com/linux-apfs/linux-apfs-rw/tree/9b5630a00531b96db73a3fee9dcae1011ed24ff6) was a reference for extent replacement, tree updates and checkpoint ordering. Capybara uses its own Go implementation and commits each successful write synchronously.
