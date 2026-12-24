#!/bin/sh
# Prepare a dedicated Capybara disk. Replacing the engine must leave the
# player's private files (including saved games) intact.
set -eu
umask 077
disk=$1
engine=$2
wad=$3
out=$4
vm=${5:-guest/doom/doom.vm}
base=${6:-}
name=$(basename "$wad" | tr '[:upper:]' '[:lower:]')
case "$name" in
    doom1.wad|doom.wad|doomu.wad|doom2.wad|tnt.wad|plutonia.wad) ;;
    *) echo "Use a Doom IWAD with its original name, such as doom1.wad or doom2.wad" >&2; exit 1 ;;
esac
if [ ! -f "$wad" ] || [ "$(head -c 4 "$wad")" != IWAD ]; then
    echo "Set IWAD to a local game data file, for example IWAD=/path/to/doom1.wad" >&2
    exit 1
fi

mkdir -p "$(dirname "$out")"
tmp=$(mktemp -d "$out.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
cksum "$engine" "$wad" "$vm" > "$tmp/inputs"
if [ -n "$base" ]; then
    cksum "$base" >> "$tmp/inputs"
fi
if [ -f "$out" ]; then
    if [ ! -f "$out.inputs" ]; then
        echo "Refusing to replace an existing disk without $out.inputs" >&2
        exit 1
    fi
    if (command -v lsof >/dev/null && lsof -t -- "$out" >/dev/null 2>&1) ||
       (command -v fuser >/dev/null && fuser "$out" 2>/dev/null | grep -q '[0-9]'); then
        echo "Stop the game using $out before starting it again" >&2
        exit 1
    fi
    if cmp -s "$tmp/inputs" "$out.inputs"; then
        exit 0
    fi
    "$disk" export "$out" game "$tmp/game.img"
else
    "$disk" create "$tmp/game.img" 64
fi
"$disk" put "$tmp/game.img" "$wad" "$name"
if [ -n "$base" ]; then
    # Start with the firmware and boot partitions for both Raspberry Pis.
    cp "$base" "$tmp/boot.img"
    "$disk" grow "$tmp/boot.img" 512
else
    "$disk" create "$tmp/boot.img" 128
fi
chmod 600 "$tmp/boot.img"
"$disk" import-image "$tmp/boot.img" engine "$engine"
"$disk" import "$tmp/boot.img" game "$tmp/game.img"
"$disk" put "$tmp/boot.img" "$vm" doom.vm
mv "$tmp/boot.img" "$out"
mv "$tmp/inputs" "$out.inputs"
