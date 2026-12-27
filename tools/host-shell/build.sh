#!/usr/bin/env bash
# Build the optional Pi 5 shell in the project's build tree. The git
# checkouts are only read with git archive, even if their trees are dirty.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
here="$root/tools/host-shell"
out="$root/build/host-tools"
cache=${HOST_TOOLS_CACHE:-$out/downloads}
scratch=${HOST_TOOLS_SCRATCH:-$root/../scratch}
export CARGO_HOME=${CARGO_HOME:-$out/cargo-home}
export CARGO_TARGET_DIR="$out/target"
target=aarch64-unknown-linux-musl
fetch=${HOST_TOOLS_FETCH:-0}
mkdir -p "$out/bin" "$out/licenses" "$cache"
work=$(mktemp -d "$out/work.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin" "$work/licenses" "$work/sysroot" "$work/zsh-root"

while read -r file hash url; do
    [[ $file != file ]] || continue
    dst="$cache/$file"
    if [[ ! -f $dst && $fetch == 1 ]]; then
        mkdir -p "$(dirname "$dst")"
        curl --proto '=https' --proto-redir '=https' -fsSL --retry 3 --max-time 180 "$url" -o "$work/download"
        echo "$hash  $work/download" | shasum -a 256 -c -
        mv "$work/download" "$dst"
    fi
    if [[ ! -f $dst ]]; then
        echo "Missing $dst. Set HOST_TOOLS_FETCH=1 to download the pinned inputs." >&2
        exit 1
    fi
    echo "$hash  $dst" | shasum -a 256 -c -
done < "$here/inputs.tsv"

source_at() {
    local project=$1 rev=$2 repo="$scratch/$1"
    if ! git -C "$repo" cat-file -e "$rev^{commit}" 2>/dev/null; then
        repo="$out/$project.git"
        if ! git -C "$repo" cat-file -e "$rev^{commit}" 2>/dev/null; then
            if [[ $fetch != 1 ]]; then
                echo "Need $project at $rev in $scratch or set HOST_TOOLS_FETCH=1." >&2
                exit 1
            fi
            git init --bare -q "$repo"
            git -C "$repo" fetch --depth=1 "https://github.com/uutils/$project.git" "$rev"
        fi
    fi
    mkdir "$work/$project"
    git -C "$repo" archive "$rev" | tar -xf - -C "$work/$project"
}
source_at coreutils afb6231711eb1334762110f61b47fd02df62b963
source_at grep 6596ffc651d390a08cd84718d58cb2496096aef0
for tool in awk sed tar; do
    mkdir "$work/$tool"
    tar -xf "$cache/$tool-src.tar.gz" -C "$work/$tool" --strip-components 1
done
for tool in find xargs; do
    tar -xOf "$cache/findutils.tar.xz" "findutils-$target/$tool" > "$work/bin/$tool"
done
tar -xOf "$cache/findutils.tar.xz" "findutils-$target/LICENSE" > "$work/licenses/findutils.txt"
for tool in coreutils grep sed tar; do
    cp "$work/$tool/LICENSE" "$work/licenses/$tool.txt"
done
for file in LICENSE-MIT LICENSE-APACHE THIRD-PARTY-NOTICES.txt; do
    cp "$work/awk/$file" "$work/licenses/awk-$file"
done

compiler=$(rustup which --toolchain "${RUST_TOOLCHAIN:-stable}" rustc)
export PATH="$(dirname "$compiler"):${LLVM_PREFIX:-/opt/homebrew/opt/llvm}/bin:$PATH"
version=$(rustc --version)
[[ $version == 'rustc 1.100.0 '* ]] || { echo "Need rustc 1.100.0, found $version" >&2; exit 1; }
host=$(rustc -vV | awk '/^host: / {print $2}')
sys=$(rustc --print sysroot)
export DYLD_FALLBACK_LIBRARY_PATH="$sys/lib${DYLD_FALLBACK_LIBRARY_PATH:+:$DYLD_FALLBACK_LIBRARY_PATH}"
export CARGO_TARGET_AARCH64_UNKNOWN_LINUX_MUSL_LINKER="$sys/lib/rustlib/$host/bin/rust-lld"
tar -xf "$cache/rust-std.tar.xz" -C "$work/sysroot" --strip-components 2 "rust-std-1.100.0-$target/rust-std-$target"
export CARGO_TARGET_AARCH64_UNKNOWN_LINUX_MUSL_RUSTFLAGS="--sysroot $work/sysroot"
if [[ $fetch == 1 ]]; then
    for tool in coreutils grep sed awk tar; do
        (cd "$work/$tool" && cargo fetch --locked --target "$target")
    done
fi
applets=$(go run ./cmd/piimage applets)
(cd "$work/coreutils" && cargo build --locked --offline --target "$target" --profile release-small \
    -p coreutils -p uucore --bin coreutils --no-default-features --features "blake3/pure $applets")
cp "$out/target/$target/release-small/coreutils" "$work/bin/"
tar -xf "$cache/musl-dev.apk" -C "$work/sysroot" usr/include
export CC_aarch64_unknown_linux_musl=clang AR_aarch64_unknown_linux_musl=llvm-ar
export CFLAGS_aarch64_unknown_linux_musl="--target=$target --sysroot=$work/sysroot"
export CARGO_PROFILE_RELEASE_STRIP=true CARGO_PROFILE_RELEASE_OPT_LEVEL=z CARGO_PROFILE_RELEASE_LTO=fat
export CARGO_PROFILE_RELEASE_CODEGEN_UNITS=1 CARGO_PROFILE_RELEASE_PANIC=abort CARGO_PROFILE_RELEASE_DEBUG=0
for tool in grep sed awk tar; do
    bin=$tool
    [[ $tool != tar ]] || bin=tarapp
    (cd "$work/$tool" && cargo build --locked --offline --release --target "$target" --bin "$bin")
    cp "$out/target/$target/release/$bin" "$work/bin/$tool"
done

for pkg in musl-dev zsh-build/ncurses-dev zsh-build/ncurses-static zsh-build/linux-headers; do
    tar -xf "$cache/$pkg.apk" -C "$work/zsh-root" usr
done
mkdir "$work/zsh"
tar -xf "$cache/zsh-build/zsh-5.9.3.tar.xz" -C "$work/zsh" --strip-components 1
cp "$work/zsh/LICENCE" "$work/licenses/zsh.txt"
ln -s "$CARGO_TARGET_AARCH64_UNKNOWN_LINUX_MUSL_LINKER" "$work/ld.lld"
(
    cd "$work/zsh"
    export HOST_BUILD="$work" CC="$here/cc" AR=llvm-ar RANLIB=llvm-ranlib STRIP=llvm-strip
    export CFLAGS="-Os -fdata-sections -ffunction-sections"
    ./configure --prefix=/usr --bindir=/bin --build="$(./config.guess)" --host=aarch64-linux-musl \
        --disable-dynamic --disable-gdbm --disable-pcre --disable-cap --enable-libc-musl \
        --enable-multibyte --with-term-lib=ncursesw
    make -C Src -j"${JOBS:-6}"
    llvm-strip --strip-all -o "$work/bin/zsh" Src/zsh
)
chmod 755 "$work/bin/"*
for file in "$work/bin/"*; do
    "${DISK_TOOL:-$root/build/disk}" check-image "$file" arm64
done
mv "$work/bin/"* "$out/bin/"
mv "$work/licenses/"* "$out/licenses/"
for file in "$out/licenses/"*; do
    printf '\n--- %s ---\n\n' "$(basename "$file")"
    cat "$file"
done > "$out/bin/NOTICE.txt"
(cd "$out" && shasum -a 256 bin/* | tee SHA256SUMS)
