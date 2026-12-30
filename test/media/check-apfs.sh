#!/bin/sh
# Check temporary raw images with Apple's checker. Only --native attaches
# images, always under a private directory and after the offline checks.
set -eu
if ! test -x /sbin/fsck_apfs; then
    echo 'test-media-apfs needs macOS with /sbin/fsck_apfs' >&2
    exit 1
fi
case "$*" in
    '') native=no ;;
    --native) native=yes ;;
    *) echo "usage: sh $0 [--native]" >&2; exit 1 ;;
esac
tmp=$(mktemp -d "${TMPDIR:-/tmp}/capybara-apfs.XXXXXXXX")
out="$tmp/images"
mnt="$tmp/mount"
mkdir "$out"
cleanup() {
    # Never recursively remove the mount point, even on a failed detach.
    if test -d "$mnt" && test "$(stat -f %d "$mnt")" != "$(stat -f %d "$tmp")"; then
        diskutil eject "$mnt" || return 1
    fi
    rm -r "$out"
    if test -d "$mnt"; then rmdir "$mnt"; fi
    rmdir "$tmp"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
unset MEDIA_APFS MEDIA_APFS_EDIT MEDIA_APFS_REJECT MEDIA_APFS_RETURN MEDIA_RAM_RUNS
export MEDIA_APFS_OUT="$out"

check() {
    echo "Checking $1"
    /sbin/fsck_apfs -n "$out/$1" > "$out/log" 2>&1 || { cat "$out/log"; exit 1; }
    cat "$out/log"
    # A raw file always produces a disk-name warning. Only the deliberately
    # torn descriptor can also report a rejected container superblock.
    grep -q 'The container .* appears to be OK' "$out/log"
    grep -vi 'not a valid disk name/path' "$out/log" > "$out/check"
    if test "$1" = APFS-torn.out; then
        sed -E '/^error: object \(oid 0x1\): o_cksum \(0x[0-9a-f]+\) is invalid for object$/d;
                /^warning: checkpoint [0-9]+ fsck_obj_phys failed$/d' "$out/check" > "$out/recovery"
        mv "$out/recovery" "$out/check"
    fi
    if grep -Ei 'warning:|error:|corrupt|invalid' "$out/check"; then exit 1; fi
}

go test -count=1 -v -run '^TestAPFS' -skip '^TestAPFSMac' ./internal/media
go test -count=1 -v -run '^Test(MediaThroughput|MediaFullAndReuse|FilesystemModel|EveryCommitBoundary|WritebackLoss)$/^APFS$' ./internal/media
variants='APFS APFS-wide APFS-large APFS-reused APFS-freed APFS-random APFS-fragmented APFS-grouped APFS-cleaned
          APFS-full APFS-reclaimed APFS-unpublished APFS-torn APFS-published APFS-retried'
for variant in $variants; do check "$variant.out"; done
if test "$native" = no; then exit 0; fi

# The .dmg name lets macOS recognize raw files without copying sparse images.
driver=hdiutil
if diskutil image attach --help >/dev/null 2>&1; then driver=diskutil; fi
attach() {
    echo "Mounting $1 ($2)"
    ln "$out/$1" "$out/active.dmg"
    mode=$2
    if test "$driver" = diskutil; then
        set -- --nobrowse --mountOptions noexec,nodev,nosuid --mountPoint "$mnt"
        if test "$mode" = ro; then set -- --readOnly "$@"; fi
        diskutil image attach "$@" "$out/active.dmg"
    else
        set -- -nobrowse -noautoopen -noautofsck -mountpoint "$mnt"
        if test "$mode" = ro; then set -- -readonly "$@"; fi
        hdiutil attach "$@" \
            -imagekey diskimage-class=CRawDiskImage "$out/active.dmg"
    fi
    test -d "$mnt" && test "$(stat -f %d "$mnt")" != "$(stat -f %d "$tmp")" || exit 1
    if test "$mode" = ro; then test ! -w "$mnt"; else test -w "$mnt"; fi
}
detach() {
    diskutil eject "$mnt"
    rm "$out/active.dmg"
}
check_edits() {
    printf 'from the Mac and Capybara' | cmp - "$mnt/docs/hello.txt"
    printf 'APFS file' | cmp - "$mnt/File With Spaces.txt"
    cmp "$out/$1.expected" "$mnt/new/stream"
    test "$(stat -f '%Lp %m' "$mnt/new/stream")" = '600 1750000000'
    test -f "$mnt/new/empty" && test ! -s "$mnt/new/empty" || exit 1
    test ! -e "$mnt/new/swap"
    test ! -e "$mnt/docs/moved"
}
for variant in $variants; do
    attach "$variant.out" ro
    case "$variant" in
        APFS|APFS-wide) check_edits "$variant" ;;
        APFS-large|APFS-reused) cmp "$out/$variant.expected" "$mnt/large" ;;
        APFS-full|APFS-reclaimed) cmp "$out/$variant.expected" "$mnt/fill" ;;
        APFS-freed) test ! -e "$mnt/big" ;;
        APFS-random) cmp "$out/$variant.expected" "$mnt/.capybara-disk-test" ;;
        APFS-fragmented|APFS-grouped) cmp "$out/$variant.expected" "$mnt/fragmented" ;;
        APFS-cleaned) test ! -e "$mnt/.capybara-disk-test" ;;
        APFS-unpublished|APFS-torn)
            printf 'from the Mac' | cmp - "$mnt/docs/hello.txt"
            printf 'APFS file' | cmp - "$mnt/File With Spaces.txt" ;;
        APFS-published|APFS-retried)
            test ! -e "$mnt/docs/hello.txt"
            printf 'from the Mac' | cmp - "$mnt/File With Spaces.txt" ;;
    esac
    detach
done

# Compare the actual metadata exposed by macOS before and after each edit.
# Some Macs assign com.apple.provenance on copy, others on first write.
attributes() {
    xattr -lx "$mnt" "$mnt/docs" "$mnt/docs/hello.txt" "$mnt/File With Spaces.txt"
    if test "$#" = 1; then
        xattr -lx "$mnt/new/reply"
        xattr -lx "$mnt/$1"
    fi
}

mkdir -p "$out/seed/docs"
printf 'from the Mac' > "$out/seed/docs/hello.txt"
printf 'APFS file' > "$out/seed/File With Spaces.txt"
for fs in APFS 'Case-sensitive APFS'; do
    echo "Apple formatter and driver round trip ($fs)"
    hdiutil create -size 128m -fs "$fs" -volname STICK -srcfolder "$out/seed" \
        -layout NONE -format UDRW "$out/fresh.dmg"
    # Discard any disk-image trailer and keep the raw container.
    head -c 134217728 "$out/fresh.dmg" > "$out/seed.out"
    rm "$out/fresh.dmg"
    check seed.out
    attach seed.out ro
    attributes > "$out/before"
    detach

    MEDIA_APFS_EDIT="$out/seed.out" go test -count=1 -run '^TestAPFSEdit$/^APFS$' ./internal/media
    check APFS.out
    attach APFS.out ro
    check_edits APFS
    if test "$fs" = APFS; then
        printf 'from the Mac and Capybara' | cmp - "$mnt/DOCS/HELLO.TXT"
    else
        test ! -e "$mnt/DOCS/HELLO.TXT"
    fi
    attributes > "$out/after"
    cmp "$out/before" "$out/after"
    detach

    mv "$out/APFS.out" "$out/APFS-mac.dmg"
    attach APFS-mac.dmg rw
    printf ' and back' >> "$mnt/docs/hello.txt"
    mv "$mnt/new/stream" "$mnt/docs/moved"
    chmod 640 "$mnt/docs/moved"
    printf Mac > "$mnt/new/reply"
    detach
    check APFS-mac.dmg
    attach APFS-mac.dmg ro
    attributes docs/moved > "$out/before"
    detach

    MEDIA_APFS_RETURN="$out" go test -count=1 -run '^TestAPFSMacReturn$' ./internal/media
    check APFS-return.out
    attach APFS-return.out ro
    cmp "$out/APFS-return.expected" "$mnt/new/received"
    test "$(stat -f %Lp "$mnt/new/received")" = 640
    test ! -e "$mnt/docs/moved"
    printf 'Mac acknowledged' | cmp - "$mnt/new/reply"
    printf 'from the Mac and Capybara and back' | cmp - "$mnt/docs/hello.txt"
    printf 'APFS file' | cmp - "$mnt/File With Spaces.txt"
    attributes new/received > "$out/after"
    cmp "$out/before" "$out/after"
    detach
done

# Start with the same eligible seed each time. Check refusal without
# writing to any of these images from Capybara.
for feature in attribute finder-info resource-fork clone hard-link symlink non-ASCII; do
    echo "Checking read-only fallback ($feature)"
    cp "$out/seed.out" "$out/$feature.dmg"
    attach "$feature.dmg" rw
    target="$mnt/docs/hello.txt"
    case "$feature" in
        attribute) xattr -w org.capybara.test 'keep me' "$target" ;;
        finder-info) xattr -wx com.apple.FinderInfo '5445585400000000000000000000000000000000000000000000000000000000' "$target" ;;
        resource-fork) printf 'fork data' > "$target/..namedfork/rsrc" ;;
        clone) cp -c "$target" "$mnt/clone" ;;
        hard-link) ln "$target" "$mnt/linked" ;;
        symlink) ln -s docs/hello.txt "$mnt/link" ;;
        non-ASCII) printf 'data' > "$mnt/Grüezi" ;;
    esac
    detach
    check "$feature.dmg"
    MEDIA_APFS_REJECT="$out/$feature.dmg" go test -count=1 -run '^TestAPFSMacReadOnly$' ./internal/media
    rm "$out/$feature.dmg"
done
echo 'All native APFS checks passed'
