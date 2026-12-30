#!/bin/sh
# Run from the repository root with a Linux checkout or an arm64 Image.
# All mounts happen inside QEMU. The only block device is a temporary file.
set -eu
kernel=${1:?usage: sh test/media/check-linux.sh linux-tree | arm64-Image [arm64-busybox]}
out=$(mktemp -d "${TMPDIR:-/tmp}/capybara-linux.XXXXXXXX")
trap 'rm -r "$out"' EXIT
trap 'exit 1' HUP INT TERM
mkdir -p "$out/root/bin" "$out/root/dev" "$out/root/mnt"
if test -d "$kernel"; then
    sh test/media/build-linux.sh "$kernel" "$out"
    kernel="$out/Image"
else
    test -f "$kernel" || { echo "Missing kernel $kernel" >&2; exit 1; }
    cp "${2:-build/busybox-native}" "$out/root/bin/busybox"
fi
ln -s busybox "$out/root/bin/sh"
cat > "$out/root/init" <<'EOF'
#!/bin/sh
export PATH=/bin
/bin/busybox --install -s /bin
trap 'poweroff -f' EXIT
set -eu
mount -t devtmpfs none /dev
mount -t "$1" /dev/vda /mnt
case "$2" in
    seed)
        printf 'native input' > /mnt/incoming
        printf 'guard data' > /mnt/untouched
        ;;
    check)
        printf 'native input modified' | cmp - /mnt/incoming
        printf ready | cmp - /mnt/hello.txt
        mv /mnt/hello.txt /mnt/accepted
        printf ' by Linux' >> /mnt/accepted
        umount /mnt
        mount -r -t "$1" /dev/vda /mnt
        printf 'ready by Linux' | cmp - /mnt/accepted
        test ! -e /mnt/hello.txt
        ;;
    random)
        echo "$3  /mnt/.capybara-disk-test" | sha256sum -c -
        ;;
    *) exit 1 ;;
esac
printf 'guard data' | cmp - /mnt/untouched
umount /mnt
echo 'Linux check passed'
EOF
chmod 755 "$out/root/init" "$out/root/bin/busybox"
(cd "$out/root" && find . -print | cpio -o -H newc) > "$out/initrd"

boot_linux() {
    echo "Linux $driver $sector-byte sectors $1"
    if ! timeout 60 qemu-system-aarch64 -machine virt,gic-version=3 -cpu cortex-a76 \
        -m 256 -nodefaults -nographic -nic none -serial stdio -monitor none -no-reboot \
        -kernel "$kernel" -initrd "$out/initrd" -append "console=ttyAMA0 panic=-1 -- $driver $1 ${3:-}" \
        -drive "if=none,format=raw,id=image,file=$images/$2" \
        -device "virtio-blk-device,drive=image,logical_block_size=$sector,physical_block_size=$sector" \
        > "$out/log" 2>&1 || ! grep -q '^Linux check passed' "$out/log"; then
        cat "$out/log" >&2
        exit 1
    fi
}

tools=$(docker build -q test/media)
for pair in exfat:512 exfat:4096 ntfs:512 ntfs:4096 ext4:512 ext4:4096; do
    fs=${pair%:*}
    sector=${pair#*:}
    images="$out/$fs-$sector"
    mkdir "$images"
    driver=$fs
    if test "$fs" = ntfs; then driver=ntfs3; fi
    # Start incoming as a plain NTFS file. New files created by ntfs3
    # can carry extended attributes, as exercised by TestNTFSExtendedAttributes.
    docker run --rm --read-only --network none --tmpfs /tmp:size=128m "$tools" sh -ec '
        truncate -s 64M disk
        case "$1" in
            exfat) mkfs.exfat -q -L STICK -s "$2" -c 4096 disk >&2 ;;
            ntfs) mkntfs -F -Q -L STICK -s "$2" -c 4096 disk >&2
                  printf "native input" > seed
                  ntfscp -f disk seed /incoming >&2 ;;
            ext4) mkfs.ext4 -F -q -L STICK -b 4096 disk >&2 ;;
        esac
        cat disk' sh "$fs" "$sector" > "$images/$fs.img"
    boot_linux seed "$fs.img"
    if test "$pair" = ntfs:512 && test -n "${MEDIA_NTFS3_OUT:-}"; then
        go run internal/media/testdata/pack.go "$images/$fs.img" "$MEDIA_NTFS3_OUT"
    fi
    MEDIA_IMAGES="$images" go test -count=1 -run "^(TestImages|TestMediaThroughput)$/^(?i:$fs)$" ./internal/media
    for image in "$fs.out" "$fs-random.out" "$fs-cleaned.out"; do
        echo "Checking $image before Linux mounts it"
        docker run -i --rm --read-only --network none --tmpfs /tmp:size=128m \
            "$tools" sh /check.sh verify "$fs" < "$images/$image"
    done
    boot_linux check "$fs.out"
    if command -v sha256sum >/dev/null; then
        digest=$(sha256sum "$images/$fs-random.expected")
    else
        digest=$(shasum -a 256 "$images/$fs-random.expected")
    fi
    boot_linux random "$fs-random.out" "${digest%% *}"
    rm -r "$images"
done
echo 'All Linux driver round trips passed'
