#!/bin/sh
# Assemble a private Capybara disk. Only the VMM build uses Docker.
set -eu
umask 077
output=$1
iso=$2
drivers=${3:-}
storage=${4:-nvme}
source=${5:-}
base=$(dirname "$0")
disk=build/disk
vmm=build/vm/vmm

fail() { echo "$*" >&2; exit 1; }
if [ -e "$output" ] || [ -L "$output" ]; then
    fail "Refusing to replace $output. Choose a new disk path."
fi
if [ -n "$source" ]; then
    [ -r "$source" ] && [ -f "$source" ] || fail "Cannot read $source"
    command -v lsof >/dev/null || fail "Install lsof to check for an active VM."
    if lsof -t -- "$source" >/dev/null; then
        fail "Shut Windows and Capybara down before copying $source."
    fi
elif [ ! -f "$iso" ] || [ ! -r "$iso" ]; then
    fail "Set WINDOWS_ISO to a readable Windows 11 ARM64 ISO."
fi
if [ -n "$drivers" ] && { [ ! -f "$drivers" ] || [ ! -r "$drivers" ]; }; then
    fail "VIRTIO_ISO must be a readable VirtIO driver ISO."
fi

mkdir -p "$(dirname "$output")"
tmp=$(mktemp -d "$(dirname "$output")/.windows.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
img=$tmp/disk
cfg=$tmp/devices.cfg
cp "$base/devices.cfg" "$cfg"
"$disk" check-image "$vmm/qemu" arm64 "$vmm/root/lib/ld-musl-aarch64.so.1"
program=qemu
root=firmware
network=$drivers
if [ -n "$source" ]; then
    # Preserve the installed disk, firmware, UEFI variables and TPM state.
    # Write changes only to the unpublished clone.
    case $(uname) in
        Darwin) cp -c "$source" "$img" ;;
        *) cp --reflink=auto --sparse=always "$source" "$img" ;;
    esac
    "$disk" check "$img"
    "$disk" cat "$img" windows.vm > "$tmp/old.vm"
    old=$(sed -n 's/.* files=\([A-Za-z0-9_-]*\) .*/\1/p' "$tmp/old.vm")
    [ -n "$old" ] || fail "Missing the Windows firmware volume."
    "$disk" export "$img" "$old" "$tmp/firmware"
    "$disk" --native cat "$tmp/firmware" devices.cfg > "$tmp/old.cfg"
    if grep -q 'driver = "nvme"' "$tmp/old.cfg"; then
        storage=nvme
    elif grep -q 'driver = "virtio-blk-pci"' "$tmp/old.cfg"; then
        storage=virtio
    else
        fail "Unknown Windows storage controller."
    fi
    if grep -q 'disk=drivers' "$tmp/old.vm"; then
        network=existing
        drivers=
    fi
    "$disk" volumes "$img" > "$tmp/volumes"
    index=1
    while grep -Eq " (qemu|firmware)$index " "$tmp/volumes"; do index=$((index + 1)); done
    program=qemu$index
    root=firmware$index
else
    "$disk" create "$img" 81920
    "$disk" import "$img" vars "$vmm/vars.fd"
    "$disk" create-volume "$img" windows 65536
    "$disk" import "$img" setup "$iso"
    cat "$base/setup.cfg" >> "$cfg"
fi

sed "s/image=qemu files=firmware/image=$program files=$root/" "$base/windows.vm" > "$tmp/windows.vm"
if [ -z "$source" ]; then
    echo 'disk=setup' >> "$tmp/windows.vm"
fi
case $storage in
    nvme) ;;
    virtio) [ -n "$network" ] || fail "VirtIO storage requires VIRTIO_ISO." ;;
    *) fail "WINDOWS_STORAGE must be nvme or virtio." ;;
esac
cat "$base/$storage.cfg" >> "$cfg"
if [ -n "$network" ]; then
    cat "$base/net.cfg" "$base/drivers.cfg" >> "$cfg"
    echo 'disk=drivers arg=-netdev arg=user,id=lan,net=10.0.3.0/24,ipv6=off' >> "$tmp/windows.vm"
    if [ -n "$drivers" ]; then
        "$disk" import "$img" drivers "$drivers"
    fi
else
    echo 'arg=-nic arg=none' >> "$tmp/windows.vm"
fi

if [ -n "$source" ]; then
    for lib in "$vmm"/root/lib/*; do
        "$disk" --native put "$tmp/firmware" "$lib" "lib/$(basename "$lib")"
    done
    "$disk" --native put "$tmp/firmware" "$cfg" devices.cfg
    "$disk" --native check "$tmp/firmware"
else
    cp -R "$vmm/root" "$tmp/root"
    cp "$cfg" "$tmp/root/devices.cfg"
    "$disk" --native create "$tmp/firmware" 128 "$tmp/root"
fi
"$disk" import-image "$img" "$program" "$vmm/qemu"
"$disk" import "$img" "$root" "$tmp/firmware"
"$disk" put "$img" "$tmp/windows.vm" windows.vm
"$disk" check "$img"
"$disk" volumes "$img"
# Publish the completed image without clobbering a concurrent build.
ln "$img" "$output"
echo "Created $output ($storage)"
