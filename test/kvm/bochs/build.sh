#!/bin/sh
# Build only a private, headless emulator for the Intel VMX integration test.
set -eu
mkdir -p "$(dirname "$1")"
work=$(mktemp -d "$(dirname "$1")/src.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
curl --fail --silent --show-error --location --retry 2 \
    https://downloads.sourceforge.net/project/bochs/bochs/3.1/bochs-3.1.tar.gz \
    -o "$work/bochs.tar.gz"
(
    cd "$work"
    python3 - <<'PY'
import hashlib
from pathlib import Path

digest = hashlib.sha256(Path("bochs.tar.gz").read_bytes()).hexdigest()
if digest != "14aaf78dbe1337987923fffc4e7a962ae56abcf9a87474ace39e593f9f84ee84":
    raise SystemExit("Bochs 3.1 archive checksum mismatch")
PY
    tar -xzf bochs.tar.gz --strip-components=1
    # The RAM loader places the kernel above 1 GiB before the reset ROM runs.
    # A20 masking during that load would alias parts of the image.
    CFLAGS=-O2 CXXFLAGS=-O2 ./configure --enable-x86-64 --enable-vmx=2 \
        --enable-cpu-level=6 --enable-avx --enable-smp --enable-x86-debugger \
        --with-nogui --disable-docbook --disable-a20-pin
    make -j8 bochs
)
mv "$work/bochs" "$1"
