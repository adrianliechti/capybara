# Filesystem fixtures

These are small, freshly formatted scratch images for host tests and QEMU. The kernel never links them. `pack.go` stores the size and nonzero 4 KiB pages, applies a reversible 16-bit XOR delta within each page and gzips the stream. `images.go` checks the bounds, page ordering and gzip stream while unpacking. The large APFS test reads only the stored pages.

## Recreate the fixtures

Use a new temporary directory with empty **regular files**, never a device or a personal disk. The examples assume `repo` is the absolute path to the Capybara checkout. Formatters choose new serials, UUIDs and timestamps on each run. The tests read them from the image.

```sh
repo=$PWD
work=$(mktemp -d)
cd "$work"
```

For Linux use the tools in [test/media/Dockerfile](../../../test/media/Dockerfile). To run the independent format and readback matrix without regenerating these files, use `make test-media` from the checkout.

```sh
truncate -s 64M exfat.img exfat-4k.img ntfs.img ext4.img
mkfs.exfat -L STICK exfat.img
mkfs.exfat -s 4096 -L STICK exfat-4k.img
mkntfs -F -Q -L STICK ntfs.img
mkfs.ext4 -F -b 1024 -L STICK ext4.img

mkdir -p tree/many
for i in $(seq 1 750)
do
    printf '%s' "$i" > "tree/many/key-$i"
done
truncate -s 96M ext4-indexed.img
mkfs.ext4 -F -b 1024 -O metadata_csum -d tree ext4-indexed.img
e2fsck -fyD ext4-indexed.img
```

The last command can exit with status 1 after indexing. Use a recent e2fsprogs with metadata checksums and the orphan file enabled for `ext4.img`.

For `ntfs3.gz`, the [Linux round trip](../../../test/media/check-linux.sh) seeds a plain file named `incoming` with NTFS-3G, then writes it and creates `untouched` with the kernel NTFS3 driver. The second file has `$EA_INFORMATION` and `$EA` records. To recreate the packed image, run these commands with a Linux checkout. The original used Linux `ec4bfec84a86`.

```sh
(cd "$repo" && MEDIA_NTFS3_OUT="$work/ntfs3.gz" sh test/media/check-linux.sh ../scratch/linux)
cp "$work/ntfs3.gz" "$repo/internal/media/testdata/ntfs3.gz"
(cd "$repo" && go test -count=1 -run '^TestNTFSExtendedAttributes$' ./internal/media)
```

For the Mac fixtures, use `hdiutil` on macOS. Create the input files from scratch. Finder metadata, extra attributes and unrelated files can change APFS write eligibility.

```sh
mkdir -p seed/docs
printf 'from the Mac' > seed/docs/hello.txt
printf 'APFS file' > 'seed/File With Spaces.txt'
hdiutil create -size 128m -fs APFS -volname STICK -srcfolder seed -layout NONE -format UDRW apfs.dmg
mkdir seed/many
python3 - <<'PY'
from pathlib import Path
d = Path("seed/many")
for i in range(720):
    (d / f"f{i:04d}").write_bytes(f"payload-{i:04d}".encode())
with (d / "sparse").open("wb") as f:
    f.write(b"begin")
    f.seek((4 << 20) + 3)
    f.write(b"end")
PY
hdiutil create -size 128m -fs APFS -volname STICK -srcfolder seed -layout NONE -format UDRW apfs-wide.dmg
hdiutil create -size 128m -fs ExFAT -volname STICK -srcfolder seed -layout NONE -format UDRW exfat-wide.dmg
hdiutil create -size 64g -fs APFS -volname STICK -layout NONE -type SPARSEBUNDLE apfs-64g
python3 - <<'PY'
import plistlib
from pathlib import Path
d = Path("apfs-64g.sparsebundle")
info = plistlib.loads((d / "Info.plist").read_bytes())
with open("apfs-64g.dmg", "wb") as f:
    f.truncate(info["size"])
    for band in (d / "bands").iterdir():
        f.seek(int(band.name, 16) * info["band-size"])
        f.write(band.read_bytes())
PY
```

Pack just the raw filesystem bytes. Some versions of `hdiutil` add a trailer to a UDRW image. In that case extract the initial 128 MiB to a new regular file before packing. One example for each extension follows.

```sh
cd "$repo"
go run internal/media/testdata/pack.go "$work/ext4.img" internal/media/testdata/ext4.gz
go run internal/media/testdata/pack.go "$work/apfs-wide.dmg" internal/media/testdata/apfs-wide.gz
go test -count=1 ./internal/media
make test-media-apfs
```

Use `make test-media-apfs` on macOS. It checks the modified raw files with `fsck_apfs -n` in a temporary directory. The large outputs are sparse files.

`make test-media-apfs-native` also mounts temporary images, formats fresh case-sensitive and case-insensitive volumes and exchanges edits with macOS. The [portable provenance tests](../apfs_provenance_test.go) synthesize distinct inline values for each inode. No provenance bytes from the host need to be checked in.
