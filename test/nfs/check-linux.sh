#!/bin/sh
# The runner never mounts NFS or gives a container access to a device.
# Boot Linux's own client with just its kernel, modules and userland.
set -eu
test "$NETWORK" = on || { echo 'test-nfs needs NETWORK=on' >&2; exit 1; }
tmp=$(mktemp -d "${TMPDIR:-/tmp}/capybara-nfs.XXXXXXXX")
trap 'rm -r "$tmp"' EXIT
arch=$(go env GOHOSTARCH)
docker build --platform "linux/$arch" -q --iidfile "$tmp/image" test/nfs
image=$(cat "$tmp/image")
docker run --rm --network none --read-only "$image" cat /boot/vmlinuz-virt > "$tmp/kernel"
docker run --rm --network none --read-only --tmpfs /tmp "$image" sh -ec '
    cd /
    (find init bin sbin lib usr etc var run root tmp -xdev -print
     echo dev; echo proc; echo sys) | cpio -o -H newc' > "$tmp/initrd"
TEST_NFS_LINUX="$tmp" TEST_TIMEOUT=5m go test -count=1 -timeout=12m -v -tags=integration -run '^Test(NFS|BoardNFS)' ./test
if test -f "$tmp/exfat.img"; then
    docker build -q --iidfile "$tmp/checker" test/media
    for fs in exfat ntfs ext4; do
        echo "Checking $fs after NFS writes"
        docker run --rm --network none --read-only --tmpfs /tmp -i "$(cat "$tmp/checker")" \
            sh /check.sh verify "$fs" < "$tmp/$fs.img"
    done
    if test -x /sbin/fsck_apfs; then
        echo 'Checking APFS after NFS writes'
        /sbin/fsck_apfs -n "$tmp/apfs.img" > "$tmp/apfs.log" 2>&1 || { cat "$tmp/apfs.log"; exit 1; }
        grep 'The container .* appears to be OK' "$tmp/apfs.log"
        if grep -vi 'not a valid disk name/path' "$tmp/apfs.log" | grep -Ei 'warning:|error:|corrupt|invalid'; then exit 1; fi
    fi
fi
