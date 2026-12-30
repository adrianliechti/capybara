#!/bin/sh
# Build the reference kernel for check-linux.sh. Feed a snapshot over stdin
# so neither the Linux checkout nor any host disks are writable by the build.
set -eu
rev=$(git -C "$1" rev-parse HEAD)
echo "Building Linux $rev for arm64"
builder=$(docker build --platform linux/arm64 -q - <<'EOF'
FROM alpine:3.23
RUN apk add --no-cache build-base bash coreutils file findutils diffutils flex bison \
    perl bc elfutils-dev openssl-dev linux-headers python3 tar xz gzip busybox-static
WORKDIR /tmp
USER 1000:1000
EOF
)
docker run --platform linux/arm64 --rm --network none --read-only "$builder" \
    cat /bin/busybox.static > "$2/root/bin/busybox"
git -C "$1" archive "$rev" | docker run --platform linux/arm64 --rm -i \
    --network none --read-only --tmpfs /tmp:size=5g,exec "$builder" sh -ec '
    tar xf -
    export ARCH=arm64 KBUILD_BUILD_USER=media
    make -s tinyconfig >&2
    scripts/config -e 64BIT -e PRINTK -e BUG -e MULTIUSER -e BINFMT_ELF -e BINFMT_SCRIPT \
        -e BLK_DEV_INITRD -e BLOCK -e BLK_DEV -e VIRTIO_MENU -e VIRTIO_MMIO -e VIRTIO_BLK \
        -e PROC_FS -e SYSFS -e SHMEM -e TMPFS -e DEVTMPFS -e TTY -e SERIAL_AMBA_PL011 \
        -e SERIAL_AMBA_PL011_CONSOLE -e ARM_AMBA -e ARM_GIC_V3 -e ARM_PSCI_FW \
        -e FUTEX -e POSIX_TIMERS -e FILE_LOCKING -e NLS -e NLS_UTF8 -e NLS_ISO8859_1 \
        -e EXFAT_FS -e NTFS3_FS -e EXT4_FS -e EXT4_FS_POSIX_ACL -d MODULES
    make -s olddefconfig >&2
    for name in VIRTIO_BLK EXFAT_FS NTFS3_FS EXT4_FS DEVTMPFS SERIAL_AMBA_PL011_CONSOLE; do
        grep -x "CONFIG_$name=y" .config >&2
    done
    make -s -j4 Image >&2
    cat arch/arm64/boot/Image' > "$2/Image"
