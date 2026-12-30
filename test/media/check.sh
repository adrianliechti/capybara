#!/bin/sh
# The only host file in this container is the read-only Go test executable.
set -eu
export MEDIA_IMAGES=/tmp
export LC_ALL=C
printf 'native input' > seed

exercise() {
    /media.test -test.run "^(TestImages|TestDirectoryGrowth|TestMediaThroughput)$/^$1$"
}

ntfs_check() {
    ntfsfix -n "$1" > result 2>&1 || { cat result; exit 1; }
    if grep -Ei 'failed|error|corrupt' result || ! grep -q 'processed successfully' result; then
        cat result
        exit 1
    fi
    ntfsresize -in "$1" > result 2>&1 || { cat result; exit 1; }
}

# Check a private copy of a round-trip image before another writer mounts it.
if test "${1:-}" = verify; then
    cat > disk
    case "$2" in
        exfat) fsck.exfat -n disk ;;
        ntfs) ntfs_check disk ;;
        ext4) e2fsck -fn disk ;;
        *) exit 1 ;;
    esac
    exit 0
fi

for pair in 512:512 512:1024 512:2048 512:4096 512:8192 512:16384 512:32768 512:65536 4096:4096; do
    echo "NTFS sector and cluster $pair"
    truncate -s 0 ntfs.img
    truncate -s 96M ntfs.img
    mkntfs -F -Q -L STICK -s "${pair%:*}" -c "${pair#*:}" ntfs.img > result 2>&1 || { cat result; exit 1; }
    ntfscp -f ntfs.img seed /incoming
    exercise NTFS
    ntfs_check ntfs.out
    ntfs_check ntfs-random.out
    ntfs_check ntfs-cleaned.out
    ntfscat ntfs-random.out /.capybara-disk-test > ntfs-random.data
    cmp ntfs-random.expected ntfs-random.data
    rm ntfs-random.out ntfs-cleaned.out ntfs-random.data ntfs-random.expected
    ntfs_check ntfs.growth
    /media.test -test.run '^TestNTFSMasterGrowth$'
    ntfs_check ntfs.mft
    test "$(ntfsls -p /d11 ntfs.mft | grep -c '^file-')" = 60
    rm ntfs.mft
    test "$(ntfscat ntfs.out /hello.txt)" = ready
    test "$(ntfscat ntfs.out /incoming)" = 'native input modified'
    test "$(ntfsls -p /many ntfs.growth | grep -c '^chunk-')" = 120
done
rm ntfs.img ntfs.out ntfs.growth

for pair in 512:512 512:1024 512:4096 512:65536 512:131072 4096:4096; do
    echo "exFAT sector and cluster $pair"
    truncate -s 0 exfat.img
    truncate -s 96M exfat.img
    mkfs.exfat -q -L STICK -s "${pair%:*}" -c "${pair#*:}" exfat.img
    exercise exFAT
    fsck.exfat -n exfat.out
    fsck.exfat -n exfat-random.out
    fsck.exfat -n exfat-cleaned.out
    # fsck checks the allocation structures. Read the actual files through
    # a second implementation, without mounting an image on the host.
    fcat -f exfat -b "${pair%:*}" /hello.txt exfat.out > exfat.data
    printf ready | cmp - exfat.data
    fcat -f exfat -b "${pair%:*}" /.capybara-disk-test exfat-random.out > exfat.data
    cmp exfat-random.expected exfat.data
    rm exfat-random.out exfat-cleaned.out exfat-random.expected exfat.data
    fsck.exfat -n exfat.growth
done
rm exfat.img exfat.out exfat.growth

for size in 1024 2048 4096; do
    for options in 64bit,metadata_csum,metadata_csum_seed ^64bit,^metadata_csum,^metadata_csum_seed; do
        echo "ext4 block size $size with $options"
        truncate -s 0 ext4.img
        truncate -s 96M ext4.img
        mkfs.ext4 -q -F -b "$size" -O "$options" -L STICK ext4.img
        debugfs -w -R 'write seed /incoming' ext4.img
        exercise ext4
        e2fsck -fn ext4.out
        e2fsck -fn ext4-random.out
        e2fsck -fn ext4-cleaned.out
        debugfs -R 'dump /.capybara-disk-test ext4-random.data' ext4-random.out
        cmp ext4-random.expected ext4-random.data
        rm ext4-random.out ext4-cleaned.out ext4-random.data ext4-random.expected
        e2fsck -fn ext4.growth
        test "$(debugfs -R 'cat /hello.txt' ext4.out)" = ready
        test "$(debugfs -R 'cat /incoming' ext4.out)" = 'native input modified'
    done
done

# Unwritten extents must not reveal data from earlier users of a block.
touch empty
for size in 1024 2048 4096; do
    truncate -s 0 prealloc.img
    truncate -s 64M prealloc.img
    mkfs.ext4 -q -F -b "$size" prealloc.img
    debugfs -w -R 'write empty /prealloc' prealloc.img
    debugfs -w -R 'fallocate /prealloc 0 95' prealloc.img
    debugfs -w -R "set_inode_field /prealloc size $((size * 96))" prealloc.img
    /media.test -test.run '^TestExt4Preallocation$'
    e2fsck -fn prealloc.out
    debugfs -R 'dump /prealloc prealloc.data' prealloc.out
    cmp prealloc.expected prealloc.data
    rm prealloc.out prealloc.data
done

# Force an actual hash-indexed directory, with a checksum on every leaf.
mkdir -p tree/many
for i in $(seq 1 750); do
    printf '%s' "$i" > "tree/many/key-$i"
done
truncate -s 96M indexed.img
mkfs.ext4 -q -F -b 1024 -O metadata_csum -d tree indexed.img
e2fsck -fyD indexed.img || test "$?" -eq 1
/media.test -test.run '^TestIndexedDirectory$'
e2fsck -fn indexed.out
test "$(debugfs -R 'cat /many/key-749' indexed.out)" = 'changed'
test "$(debugfs -R 'cat /many/renamed' indexed.out)" = 1
echo "All media passed independent checks"
