#!/bin/sh
set -eu
. /env
make -s tinyconfig
scripts/config -e 64BIT -e PRINTK -e BUG -e KALLSYMS -e MULTIUSER \
    -e BINFMT_ELF -e BINFMT_SCRIPT -e BLK_DEV_INITRD -e RD_LZ4 \
    -d RD_GZIP -d RD_BZIP2 -d RD_LZMA -d RD_XZ -d RD_LZO -d RD_ZSTD \
    -e TTY -e UNIX98_PTYS -d SERIAL_8250 \
    -e PROC_FS -e SYSFS -e SHMEM -e TMPFS -e DEVTMPFS -e DEVTMPFS_MOUNT \
    -e FUTEX -e POSIX_TIMERS -e HIGH_RES_TIMERS \
    -d HZ_PERIODIC -e NO_HZ_IDLE \
    -e VIRTIO_MENU -e VIRTIO_MMIO -e VIRTIO_CONSOLE \
    -d VT -d INPUT -d SERIO -d SERIO_I8042 -d PERF_EVENTS \
    -e EXPERT -d RANDOMIZE_BASE -d DEBUG_INFO -d MODULES \
    --set-str LOCALVERSION "-capybara"
case "$ARCH" in
    arm64)
        # The architectural timer can wake an idle CPU directly.
        scripts/config -d HZ_100 -e HZ_250 -e ARCH_VIRT -e ARM_GIC_V3 -e ARM_PSCI_FW
        target=Image
        image=arch/arm64/boot/Image ;;
    x86_64)
        # Each legacy PIT tick needs a trip through the userspace PIC.
        scripts/config -d HZ_250 -e HZ_100 -d SMP -e VIRTIO_MMIO_CMDLINE_DEVICES
        scripts/config -d KERNEL_GZIP -e KERNEL_LZ4 -d KERNEL_XZ -d KERNEL_LZMA -d KERNEL_ZSTD
        target=bzImage
        image=arch/x86/boot/bzImage ;;
esac
make -s olddefconfig
for setting in 64BIT BINFMT_ELF RD_LZ4 BLK_DEV_INITRD VIRTIO_MMIO VIRTIO_CONSOLE NO_HZ_IDLE; do
    grep -x "CONFIG_$setting=y" .config
done
make -s -j8 "$target"
cp "$image" /out/kernel
cp .config /out/config
make -s kernelrelease > /out/release
