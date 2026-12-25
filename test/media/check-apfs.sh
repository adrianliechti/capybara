#!/bin/sh
# Use Apple's checker on disposable, never-mounted raw file images.
set -eu
if ! test -x /sbin/fsck_apfs; then
    echo 'test-media-apfs needs macOS with /sbin/fsck_apfs' >&2
    exit 1
fi
out=$(mktemp -d "${TMPDIR:-/tmp}/capybara-apfs.XXXXXXXX")
trap 'rm -r "$out"' EXIT
trap 'exit 1' HUP INT TERM
export MEDIA_APFS_OUT="$out"
go test -count=1 -v -run '^TestAPFS(Edit|Large|Release|FragmentedOverwrites|WriteGroup)$' ./internal/media
go test -count=1 -v -run '^TestMediaThroughput$/^APFS$' ./internal/media
for variant in APFS APFS-wide APFS-large APFS-reused APFS-freed APFS-random APFS-fragmented APFS-grouped APFS-cleaned; do
    /sbin/fsck_apfs -n "$out/$variant.out" > "$out/log" 2>&1 || { cat "$out/log"; exit 1; }
    cat "$out/log"
    # Checking a regular file produces a disk-name warning. All other
    # warnings or errors must fail, even on a zero exit status.
    if grep -vi 'not a valid disk name/path' "$out/log" | grep -Ei 'warning:|error:|corrupt|invalid'; then
        exit 1
    fi
    grep -q 'The container .* appears to be OK' "$out/log"
done
